package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"

	"github.com/metruzanca/nanoflux/internal/store/sqlcgen"
	"github.com/metruzanca/nanoflux/internal/tagnorm"
)

type Feed struct {
	ID               int64
	UserID           int64
	AuthorID         int64
	Title            string
	FeedURL          string
	HomeURL          string
	Description      string
	ETag             string
	LastModified     string
	LastPolledAt     string
	LastError        string
	NextPageURL      string
	PollIntervalSec  int
	PollIntervalAuto bool   // derive poll_interval_sec from the posting cadence
	LastItemAt       string // newest item time (published or fetched); "" when none
	NextPollAt       string // "do not poll before" deadline after a rate limit; "" when unset
	// NextPollScheduled marks NextPollAt as a scheduled, clock-aligned fetch
	// (derived from when the author usually posts) rather than a rate-limit
	// backoff, so the UI can distinguish a planned poll from a retry.
	NextPollScheduled bool
	PluginName        string // plugin that owns this feed, "" for the generic parser
	DisabledReason    string // why the feed is disabled (e.g. its plugin is missing); "" when enabled or user-paused
	Enabled           bool
	IsSystem          bool // hidden feed holding saved pages; never listed or polled
	// Rank is the user's manual lever for the magic sort: -1 lowered, 0 neutral,
	// +1 raised. It dominates the favorite-count tier.
	Rank int
	// CacheImages opts this feed into host-side image caching: its item images
	// are downloaded into object storage at poll time and rendered from there,
	// for sites whose image URLs are short-lived. Forced on (and not user-
	// disableable) when the feed's plugin claims CapImageCache.
	CacheImages bool
	CreatedAt   string
}

// FeedWithFavorites joins a feed with its author name and its owner-feed
// favorite count (the magic sort's taste signal).
type FeedWithFavorites struct {
	Feed
	AuthorName    string
	FavoriteCount int
}

// FeedWithUnread joins a feed with its author's name and unread item count.
type FeedWithUnread struct {
	Feed
	AuthorName string
	Unread     int
}

type FeedStore struct {
	q  *sqlcgen.Queries
	db *sql.DB // for the transactional re-home on delete
	// policy is the host's per-URL site rules (from the plugin layer). It is
	// always non-nil; the zero identityPolicy leaves URLs untouched.
	policy URLPolicy
}

func (s *FeedStore) Create(userID, authorID int64, title, feedURL, homeURL, description string, pollIntervalSec int) (Feed, error) {
	return s.CreateWithPlugin(userID, authorID, title, feedURL, homeURL, description, "", pollIntervalSec)
}

// CreateWithPlugin is Create with the owning plugin name recorded. An empty
// pluginName means the generic feed parser owns it.
func (s *FeedStore) CreateWithPlugin(userID, authorID int64, title, feedURL, homeURL, description, pluginName string, pollIntervalSec int) (Feed, error) {
	feedURL = s.policy.CanonicalizeFeedURL(feedURL)
	f, err := s.q.CreateFeed(context.Background(), sqlcgen.CreateFeedParams{
		UserID:          userID,
		Title:           tagnorm.Label(title),
		FeedUrl:         feedURL,
		HomeUrl:         ns(homeURL),
		Description:     ns(description),
		PollIntervalSec: int64(pollIntervalSec),
		PluginName:      pluginName,
	})
	if err != nil {
		return Feed{}, fmt.Errorf("create feed: %w", err)
	}
	feed := toFeed(f)
	if authorID != 0 {
		if err := s.AddAuthor(userID, feed.ID, authorID); err != nil {
			return Feed{}, err
		}
		feed.AuthorID = authorID
	}
	return feed, nil
}

// FindByURL returns the user's non-system feed with a canonical URL, so callers
// can attach authors to an existing library feed instead of creating a
// duplicate subscription.
func (s *FeedStore) FindByURL(userID int64, feedURL string) (Feed, bool) {
	feedURL = s.policy.CanonicalizeFeedURL(feedURL)
	f, err := s.q.FindFeedByURL(context.Background(), sqlcgen.FindFeedByURLParams{
		UserID:  userID,
		FeedUrl: feedURL,
	})
	if err != nil {
		return Feed{}, false
	}
	feed := toFeed(f)
	if primary, err := s.primaryAuthorIDs(userID); err == nil {
		feed.AuthorID = primary[feed.ID]
	}
	return feed, true
}

// SetAuthorFeeds replaces the feeds an author selects. The author record is the
// source of truth for the author page; feeds not in the list are removed from
// this author only.
func (s *FeedStore) SetAuthorFeeds(userID, authorID int64, feedIDs []int64) error {
	if _, err := s.db.ExecContext(context.Background(), `
		DELETE FROM author_feeds WHERE author_id = ? AND EXISTS (
			SELECT 1 FROM authors a WHERE a.id = ? AND a.user_id = ? AND a.is_system = 0)`,
		authorID, authorID, userID); err != nil {
		return err
	}
	seen := make(map[int64]bool, len(feedIDs))
	for _, feedID := range feedIDs {
		if feedID == 0 || seen[feedID] {
			continue
		}
		seen[feedID] = true
		var exists int
		if err := s.db.QueryRowContext(context.Background(),
			`SELECT COUNT(*) FROM feeds WHERE id = ? AND user_id = ? AND is_system = 0`,
			feedID, userID).Scan(&exists); err != nil {
			return err
		}
		if exists == 0 {
			return ErrNotFound
		}
		if _, err := s.db.ExecContext(context.Background(),
			`INSERT INTO author_feeds (author_id, feed_id) VALUES (?, ?) ON CONFLICT DO NOTHING`,
			authorID, feedID); err != nil {
			return err
		}
	}
	return nil
}

// IsAuthorOfFeed reports whether the author currently selects the feed.
func (s *FeedStore) IsAuthorOfFeed(userID, feedID, authorID int64) bool {
	var n int
	if err := s.db.QueryRowContext(context.Background(), `
		SELECT COUNT(*) FROM author_feeds af
		JOIN feeds f ON f.id = af.feed_id
		WHERE af.author_id = ? AND af.feed_id = ? AND f.user_id = ?`,
		authorID, feedID, userID).Scan(&n); err != nil {
		return false
	}
	return n > 0
}

// ByID returns a user's feed by id. The hidden system feed that holds saved
// pages is excluded (ErrNotFound): it has no feed page, is never polled and is
// reached only through EnsureSystemFeed.
func (s *FeedStore) ByID(userID, id int64) (Feed, error) {
	f, err := s.q.GetFeed(context.Background(), sqlcgen.GetFeedParams{ID: id, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, ErrNotFound
	}
	if err != nil {
		return Feed{}, err
	}
	if f.IsSystem != 0 {
		return Feed{}, ErrNotFound
	}
	feed := toFeed(f)
	if ids, err := s.primaryAuthorIDs(userID); err == nil {
		feed.AuthorID = ids[feed.ID]
	}
	return feed, nil
}

// ByIDAny returns a feed by id regardless of user. Used by the poller and CLI.
func (s *FeedStore) ByIDAny(id int64) (Feed, error) {
	f, err := s.q.GetFeedAny(context.Background(), id)
	if errors.Is(err, sql.ErrNoRows) {
		return Feed{}, ErrNotFound
	}
	if err != nil {
		return Feed{}, err
	}
	return toFeed(f), nil
}

func (s *FeedStore) List(userID int64) ([]Feed, error) {
	rows, err := s.q.ListFeeds(context.Background(), userID)
	if err != nil {
		return nil, err
	}
	primary, _ := s.primaryAuthorIDs(userID)
	out := make([]Feed, 0, len(rows))
	for _, f := range rows {
		feed := toFeed(f)
		feed.AuthorID = primary[feed.ID]
		out = append(out, feed)
	}
	return out, nil
}

func (s *FeedStore) ListByAuthor(userID, authorID int64) ([]Feed, error) {
	// 0 is the unassigned sentinel, not an author: no author page lists those.
	if authorID == 0 {
		return nil, nil
	}
	rows, err := s.q.ListFeedsByAuthor(context.Background(), sqlcgen.ListFeedsByAuthorParams{
		UserID:   userID,
		AuthorID: authorID,
	})
	if err != nil {
		return nil, err
	}
	out := make([]Feed, 0, len(rows))
	for _, f := range rows {
		feed := toFeed(f)
		feed.AuthorID = authorID
		out = append(out, feed)
	}
	return out, nil
}

// primaryAuthorIDs maps each feed to its earliest member author, for the
// display-only Feed.AuthorID field on library listings.
func (s *FeedStore) primaryAuthorIDs(userID int64) (map[int64]int64, error) {
	rows, err := s.db.QueryContext(context.Background(), `
		SELECT af.feed_id, af.author_id
		FROM author_feeds af JOIN feeds f ON f.id = af.feed_id
		WHERE f.user_id = ?
		ORDER BY af.created_at, af.author_id`, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[int64]int64)
	for rows.Next() {
		var feedID, authorID int64
		if err := rows.Scan(&feedID, &authorID); err != nil {
			return nil, err
		}
		if _, ok := out[feedID]; !ok {
			out[feedID] = authorID
		}
	}
	return out, rows.Err()
}

// ListWithUnread returns a user's feeds with author name and unread counts in
// one query, avoiding a count query per feed.
func (s *FeedStore) ListWithUnread(userID int64) ([]FeedWithUnread, error) {
	rows, err := s.q.ListFeedsWithUnread(context.Background(), userID)
	if err != nil {
		return nil, err
	}
	out := make([]FeedWithUnread, 0, len(rows))
	for _, f := range rows {
		out = append(out, toFeedWithUnread(f))
	}
	return out, nil
}

// ListByAuthorWithUnread is ListWithUnread scoped to one author.
func (s *FeedStore) ListByAuthorWithUnread(userID, authorID int64) ([]FeedWithUnread, error) {
	if authorID == 0 {
		return nil, nil
	}
	rows, err := s.q.ListFeedsByAuthorWithUnread(context.Background(), sqlcgen.ListFeedsByAuthorWithUnreadParams{
		UserID:   userID,
		AuthorID: authorID,
	})
	if err != nil {
		return nil, err
	}
	out := make([]FeedWithUnread, 0, len(rows))
	for _, f := range rows {
		out = append(out, toFeedByAuthorWithUnread(f))
	}
	return out, nil
}

// ListWithFavorites returns a user's feeds with their owner-feed favorite
// counts, most favorited first, for the magic-sort algorithm editor.
func (s *FeedStore) ListWithFavorites(userID int64) ([]FeedWithFavorites, error) {
	rows, err := s.q.ListFeedsWithFavoriteCounts(context.Background(), userID)
	if err != nil {
		return nil, err
	}
	out := make([]FeedWithFavorites, 0, len(rows))
	for _, f := range rows {
		out = append(out, toFeedWithFavorites(f))
	}
	return out, nil
}

// SetRank sets a feed's manual magic-sort lever (-1 lowered, 0 neutral,
// +1 raised), verifying the feed belongs to the user.
func (s *FeedStore) SetRank(userID, id int64, rank int) error {
	if rank < -1 {
		rank = -1
	} else if rank > 1 {
		rank = 1
	}
	res, err := s.q.SetFeedRank(context.Background(), sqlcgen.SetFeedRankParams{
		Rank:   int64(rank),
		ID:     id,
		UserID: userID,
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// OrphanedByAuthor returns the feeds whose only member author is authorID.
// Deleting that author should delete these feeds, not leave them as library
// rows; a feed shared with another author is not returned.
func (s *FeedStore) OrphanedByAuthor(userID, authorID int64) ([]Feed, error) {
	rows, err := s.db.QueryContext(context.Background(), `
		SELECT f.id, f.user_id, f.title, f.feed_url, f.home_url, f.description,
		       f.etag, f.last_modified, f.last_polled_at, f.last_error, f.next_page_url,
		       f.poll_interval_sec, f.poll_interval_auto, f.last_item_at, f.next_poll_at,
		       f.next_poll_scheduled, f.plugin_name, f.disabled_reason, f.enabled,
		       f.is_system, f.rank, f.cache_images, f.created_at
		FROM feeds f
		JOIN author_feeds af ON af.feed_id = f.id
		WHERE af.author_id = ? AND f.user_id = ? AND f.is_system = 0
		  AND NOT EXISTS (
		    SELECT 1 FROM author_feeds af2
		    WHERE af2.feed_id = f.id AND af2.author_id <> ?)
		ORDER BY f.title`, authorID, userID, authorID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Feed
	for rows.Next() {
		var f sqlcgen.Feed
		if err := rows.Scan(&f.ID, &f.UserID, &f.Title, &f.FeedUrl, &f.HomeUrl, &f.Description,
			&f.Etag, &f.LastModified, &f.LastPolledAt, &f.LastError, &f.NextPageUrl,
			&f.PollIntervalSec, &f.PollIntervalAuto, &f.LastItemAt, &f.NextPollAt,
			&f.NextPollScheduled, &f.PluginName, &f.DisabledReason, &f.Enabled,
			&f.IsSystem, &f.Rank, &f.CacheImages, &f.CreatedAt); err != nil {
			return nil, err
		}
		feed := toFeed(f)
		feed.AuthorID = authorID
		out = append(out, feed)
	}
	return out, rows.Err()
}

// SetAuthor replaces a feed's author memberships with a single author. Kept as
// the compatibility form of SetAuthors for callers that still move one feed to
// one author; author id 0 leaves the feed in the library unassigned.
func (s *FeedStore) SetAuthor(userID, id, authorID int64) error {
	return s.SetAuthors(userID, id, []int64{authorID})
}

// SetAuthors replaces a feed's author memberships. It validates that the feed
// and every author belong to the user, then writes the membership set in one
// transaction. System authors and feeds are rejected.
func (s *FeedStore) SetAuthors(userID, id int64, authorIDs []int64) error {
	f, err := s.q.GetFeed(context.Background(), sqlcgen.GetFeedParams{ID: id, UserID: userID})
	if err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return ErrNotFound
		}
		return err
	}
	if f.IsSystem != 0 {
		return ErrNotFound
	}
	tx, err := s.db.Begin()
	if err != nil {
		return fmt.Errorf("begin set feed authors: %w", err)
	}
	defer tx.Rollback()
	ctx := context.Background()
	if _, err := tx.ExecContext(ctx, `DELETE FROM author_feeds WHERE feed_id = ?`, id); err != nil {
		return fmt.Errorf("clear feed authors: %w", err)
	}
	seen := make(map[int64]bool, len(authorIDs))
	for _, authorID := range authorIDs {
		if authorID == 0 || seen[authorID] {
			continue
		}
		seen[authorID] = true
		var exists int
		if err := tx.QueryRowContext(ctx,
			`SELECT COUNT(*) FROM authors WHERE id = ? AND user_id = ? AND is_system = 0`,
			authorID, userID).Scan(&exists); err != nil {
			return fmt.Errorf("check author: %w", err)
		}
		if exists == 0 {
			return ErrNotFound
		}
		if _, err := tx.ExecContext(ctx,
			`INSERT INTO author_feeds (author_id, feed_id) VALUES (?, ?)`, authorID, id); err != nil {
			return fmt.Errorf("add feed author: %w", err)
		}
	}
	return tx.Commit()
}

// AuthorRef is an author id and display name, used by membership pickers.
type AuthorRef struct {
	ID   int64
	Name string
}

// AddAuthor adds one author to a feed without touching its other members.
func (s *FeedStore) AddAuthor(userID, feedID, authorID int64) error {
	if authorID == 0 {
		return nil
	}
	var exists int
	if err := s.db.QueryRowContext(context.Background(),
		`SELECT COUNT(*) FROM authors WHERE id = ? AND user_id = ? AND is_system = 0`,
		authorID, userID).Scan(&exists); err != nil {
		return err
	}
	if exists == 0 {
		return ErrNotFound
	}
	_, err := s.db.ExecContext(context.Background(),
		`INSERT INTO author_feeds (author_id, feed_id) VALUES (?, ?) ON CONFLICT DO NOTHING`,
		authorID, feedID)
	if err != nil {
		return fmt.Errorf("add feed author: %w", err)
	}
	return nil
}

// RemoveAuthor removes one author from a feed's membership set.
func (s *FeedStore) RemoveAuthor(userID, feedID, authorID int64) error {
	res, err := s.db.ExecContext(context.Background(),
		`DELETE FROM author_feeds WHERE author_id = ? AND feed_id = ? AND EXISTS (
			SELECT 1 FROM feeds f WHERE f.id = ? AND f.user_id = ? AND f.is_system = 0)`,
		authorID, feedID, feedID, userID)
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// AuthorsForFeed returns the authors currently selecting a feed, in add order.
func (s *FeedStore) AuthorsForFeed(userID, feedID int64) ([]AuthorRef, error) {
	rows, err := s.db.QueryContext(context.Background(), `
		SELECT a.id, a.name FROM author_feeds af
		JOIN authors a ON a.id = af.author_id
		JOIN feeds f ON f.id = af.feed_id
		WHERE af.feed_id = ? AND f.user_id = ?
		ORDER BY af.created_at, af.author_id`, feedID, userID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []AuthorRef
	for rows.Next() {
		var r AuthorRef
		if err := rows.Scan(&r.ID, &r.Name); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	return out, rows.Err()
}

func (s *FeedStore) Update(userID, id int64, title, feedURL, homeURL, description string, pollIntervalSec int, pollIntervalAuto bool, enabled, cacheImages bool) error {
	feedURL = s.policy.CanonicalizeFeedURL(feedURL)
	res, err := s.q.UpdateFeed(context.Background(), sqlcgen.UpdateFeedParams{
		Title:            tagnorm.Label(title),
		FeedURL:          feedURL,
		HomeURL:          ns(homeURL),
		Description:      ns(description),
		PollIntervalSec:  int64(pollIntervalSec),
		PollIntervalAuto: boolInt(pollIntervalAuto),
		Enabled:          enabled,
		CacheImages:      boolInt(cacheImages),
		ID:               id,
		UserID:           userID,
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetCacheImages turns a feed's host-side image caching on or off. Used at
// create time to force it on for a feed whose plugin claims CapImageCache, and
// available to any caller that needs to set the flag without a full update.
func (s *FeedStore) SetCacheImages(userID, id int64, on bool) error {
	res, err := s.q.SetFeedCacheImages(context.Background(), sqlcgen.SetFeedCacheImagesParams{
		CacheImages: boolInt(on),
		ID:          id,
		UserID:      userID,
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// Delete removes a feed. Items the feed owns that are also members of another
// feed are re-homed to that feed first (so deleting one feed does not delete a
// post still reachable through another); items whose only
// membership is this feed are removed with it. Both the feed's membership rows
// and its remaining items cascade. It returns the object-storage keys of the
// cached media it removed, so the caller can purge those blobs.
func (s *FeedStore) Delete(userID, id int64) ([]string, error) {
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin delete feed: %w", err)
	}
	defer tx.Rollback()
	ctx := context.Background()
	q := s.q.WithTx(tx)

	f, err := q.GetFeed(ctx, sqlcgen.GetFeedParams{ID: id, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, fmt.Errorf("delete feed: %w", err)
	}

	// Collect the cached media of the items this delete removes before the
	// cascade drops their rows (re-homed items keep theirs).
	cacheRows, err := q.ListFeedCacheKeys(ctx, f.ID)
	if err != nil {
		return nil, fmt.Errorf("list feed cache keys: %w", err)
	}
	cacheKeys := nonEmptyStrings(cacheRows)

	// Re-home owned items that have another membership to one of those feeds,
	// before the feed's cascade removes them. A target feed can already have a
	// row with the same (feed_id, dedup_key), so a blind UPDATE would violate the
	// unique index; those items are merged into the existing row instead.
	if err := rehomeFeedItems(ctx, tx, userID, f.ID); err != nil {
		return nil, fmt.Errorf("re-home feed items: %w", err)
	}

	// Drop this feed from every author's stored feed-filter rules, and any rule
	// left with no values. Rules live outside the feed cascade, so a stale id
	// would otherwise keep showing in the author's settings.
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM author_filter_values
		WHERE value = CAST(? AS TEXT)
		  AND rule_id IN (SELECT id FROM author_filter_rules WHERE kind = 'feed')`,
		f.ID); err != nil {
		return nil, fmt.Errorf("remove feed from author filters: %w", err)
	}
	if _, err := tx.ExecContext(ctx, `
		DELETE FROM author_filter_rules
		WHERE kind = 'feed'
		  AND NOT EXISTS (SELECT 1 FROM author_filter_values v WHERE v.rule_id = author_filter_rules.id)`); err != nil {
		return nil, fmt.Errorf("delete empty author filters: %w", err)
	}

	if _, err := q.DeleteFeed(ctx, sqlcgen.DeleteFeedParams{ID: id, UserID: userID}); err != nil {
		return nil, fmt.Errorf("delete feed: %w", err)
	}
	return cacheKeys, tx.Commit()
}

// rehomeFeedItems moves items owned by feedID to another feed they already
// belong to. When the candidate feed already has a row with the same dedup_key,
// the item is merged into that row (state, memberships, categories, lists,
// shares) rather than moved, which would violate items(feed_id, dedup_key).
func rehomeFeedItems(ctx context.Context, tx *sql.Tx, userID, feedID int64) error {
	rows, err := tx.QueryContext(ctx, `
		SELECT i.id, mf.feed_id,
		       (SELECT t.id FROM items t
		         WHERE t.feed_id = mf.feed_id AND t.dedup_key = i.dedup_key
		         LIMIT 1) AS collision
		FROM items i
		JOIN item_feeds mf ON mf.item_id = i.id AND mf.feed_id <> ?
		JOIN feeds cf ON cf.id = mf.feed_id AND cf.user_id = ?
		WHERE i.feed_id = ?
		ORDER BY i.id, mf.feed_id`, feedID, userID, feedID)
	if err != nil {
		return err
	}
	type candidate struct {
		feedID    int64
		collision sql.NullInt64
	}
	byItem := map[int64][]candidate{}
	order := []int64{}
	for rows.Next() {
		var itemID int64
		var c candidate
		if err := rows.Scan(&itemID, &c.feedID, &c.collision); err != nil {
			rows.Close()
			return err
		}
		if _, ok := byItem[itemID]; !ok {
			order = append(order, itemID)
		}
		byItem[itemID] = append(byItem[itemID], c)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, itemID := range order {
		moved := false
		var survivor int64
		for _, c := range byItem[itemID] {
			if !c.collision.Valid {
				if _, err := tx.ExecContext(ctx,
					`UPDATE items SET feed_id = ? WHERE id = ?`, c.feedID, itemID); err != nil {
					return err
				}
				moved = true
				break
			}
			if survivor == 0 {
				survivor = c.collision.Int64
			}
		}
		if moved {
			continue
		}
		if survivor == 0 {
			continue
		}
		if err := mergeItemInto(ctx, tx, survivor, itemID); err != nil {
			return err
		}
	}
	return nil
}

// SetPollMeta records the result of a fetch: entity tags for conditional GET
// and the time of the poll. Not user-scoped because the poller owns it.
// SetPollMeta records etag/last_modified/last_polled_at and the last poll
// outcome. lastError is "" on success and the (truncated) failure text
// otherwise.
func (s *FeedStore) SetPollMeta(id int64, etag, lastModified, lastPolledAt, lastError string) error {
	return s.q.SetFeedPollMeta(context.Background(), sqlcgen.SetFeedPollMetaParams{
		Etag:         ns(etag),
		LastModified: ns(lastModified),
		LastPolledAt: ns(lastPolledAt),
		LastError:    ns(lastError),
		ID:           id,
	})
}

// SetNextPageURL records the feed's next pagination page, or "" when the feed
// is not paginated / its history is exhausted. The "load older items" feature
// reads it to fetch older entries on demand. Not user-scoped: the poller owns
// writing it, the poller and the feed page read it.
func (s *FeedStore) SetNextPageURL(id int64, url string) error {
	return s.q.SetFeedNextPageURL(context.Background(), sqlcgen.SetFeedNextPageURLParams{
		NextPageUrl: url,
		ID:          id,
	})
}

// SetEnabled pauses or resumes polling for a feed. Disabled feeds keep their
// items but are skipped by the poller. Enabling clears an automatic
// disabled_reason so a user override always wins.
func (s *FeedStore) SetEnabled(userID, id int64, enabled bool) error {
	if err := s.q.SetFeedEnabled(context.Background(), sqlcgen.SetFeedEnabledParams{
		Enabled: enabled,
		ID:      id,
		UserID:  userID,
	}); err != nil {
		return err
	}
	return nil
}

// ClearError removes a feed's stored last poll error, so a paused feed stops
// showing a failure it can no longer retry. It verifies ownership.
func (s *FeedStore) ClearError(userID, id int64) error {
	return s.q.ClearFeedError(context.Background(), sqlcgen.ClearFeedErrorParams{
		ID:     id,
		UserID: userID,
	})
}

// Pause stops polling a feed permanently (a deleted profile, a banned
// community). It records the user-facing reason, clears any transient error and
// poll deadline, and records the poll attempt. The poller owns this write, so it
// is not user-scoped.
func (s *FeedStore) Pause(id int64, reason, polledAt string) error {
	return s.q.PauseFeed(context.Background(), sqlcgen.PauseFeedParams{
		Reason:   ns(reason),
		PolledAt: ns(polledAt),
		ID:       id,
	})
}

// SetPollInterval records a feed's poll_interval_sec. Not user-scoped: the
// poller owns it (adaptive + stale backoff).
func (s *FeedStore) SetPollInterval(id int64, sec int) error {
	return s.q.SetFeedPollInterval(context.Background(), sqlcgen.SetFeedPollIntervalParams{
		PollIntervalSec: int64(sec),
		ID:              id,
	})
}

// SetLastItemAt records a feed's newest item time. The caller guarantees the
// value is newer than what is stored, so last_item_at only ever moves forward.
func (s *FeedStore) SetLastItemAt(id int64, t string) error {
	return s.q.SetFeedLastItemAt(context.Background(), sqlcgen.SetFeedLastItemAtParams{
		LastItemAt: ns(t),
		ID:         id,
	})
}

// CanonicalizeFeedURLs rewrites stored feed URLs to their canonical form via the
// installed URL policy (the plugin layer's per-URL site rules). It is idempotent
// and runs once at startup so feeds added
// before canonicalization start working.
func (s *FeedStore) CanonicalizeFeedURLs() (int, error) {
	feeds, err := s.ListAll()
	if err != nil {
		return 0, err
	}
	changed := 0
	for _, f := range feeds {
		canonical := s.policy.CanonicalizeFeedURL(f.FeedURL)
		if canonical == f.FeedURL {
			continue
		}
		if err := s.q.SetFeedFeedURL(context.Background(), sqlcgen.SetFeedFeedURLParams{
			FeedUrl: canonical,
			ID:      f.ID,
		}); err != nil {
			return changed, err
		}
		changed++
	}
	return changed, nil
}

// SetNextPollAt sets a "do not poll before" deadline on a feed, used to back off
// when a host rate-limits it. An empty t clears the deadline (poll normally).
func (s *FeedStore) SetNextPollAt(id int64, t string) error {
	return s.q.SetFeedNextPollAt(context.Background(), sqlcgen.SetFeedNextPollAtParams{
		NextPollAt: ns(t),
		ID:         id,
	})
}

// SetNextPollScheduled marks a feed's next_poll_at as a scheduled fetch (true)
// rather than a rate-limit backoff (false).
func (s *FeedStore) SetNextPollScheduled(id int64, scheduled bool) error {
	return s.q.SetFeedNextPollScheduled(context.Background(), sqlcgen.SetFeedNextPollScheduledParams{
		NextPollScheduled: boolInt(scheduled),
		ID:                id,
	})
}

// EarliestNextPollAt returns the soonest future next_poll_at among due-eligible
// feeds, formatted as stored, or "" when none. The poller folds it into its next
// wake so a scheduled fetch is hit close to its target time.
func (s *FeedStore) EarliestNextPollAt(now string) (string, error) {
	t, err := s.q.EarliestNextPollAt(context.Background(), now)
	if errors.Is(err, sql.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if !t.Valid {
		return "", nil
	}
	return t.String, nil
}

// SetPluginName records which plugin owns a feed ("" = the generic parser).
func (s *FeedStore) SetPluginName(id int64, name string) error {
	return s.q.SetFeedPluginName(context.Background(), sqlcgen.SetFeedPluginNameParams{
		PluginName: name,
		ID:         id,
	})
}

// pluginMissingReasonPrefix tags a feed an older build disabled because its
// plugin was not loaded at startup. Ownership is now re-derived on every boot,
// so such feeds are un-parked by the reconciler; the prefix lets that cleanup
// distinguish them from a user pause (no reason).
const pluginMissingReasonPrefix = "plugin not loaded:"

// IsPluginMissingReason reports whether reason is the legacy automatic "plugin
// not loaded: <name>" reason (as opposed to a user pause, which has no reason).
func IsPluginMissingReason(reason string) bool {
	return strings.HasPrefix(reason, pluginMissingReasonPrefix)
}

// ReenableAutoDisabled re-enables one feed that a previous build auto-disabled
// because its plugin was missing, clearing the reason. It returns how many rows
// changed (0 when the feed was not auto-disabled). A user-paused feed is never
// touched.
func (s *FeedStore) ReenableAutoDisabled(id int64) (int, error) {
	n, err := s.q.ReenableAutoDisabledFeed(context.Background(), id)
	return int(n), err
}

// ListDue returns enabled feeds that have not been polled within their own
// poll_interval_sec of now.
func (s *FeedStore) ListDue(now string) ([]Feed, error) {
	rows, err := s.q.ListFeedsDue(context.Background(), now)
	if err != nil {
		return nil, err
	}
	out := make([]Feed, 0, len(rows))
	for _, f := range rows {
		out = append(out, toFeed(f))
	}
	return out, nil
}

// FeedWithOwner is a feed joined with its owner's username for admin views.
type FeedWithOwner struct {
	Feed
	Owner string
}

// ListAll returns every feed across all users, ordered by owner then title.
// Used by the admin CLI's `feed list`; item summaries and content are
// deliberately excluded so nothing potentially NSFW is rendered.
func (s *FeedStore) ListAll() ([]FeedWithOwner, error) {
	rows, err := s.q.ListAllFeeds(context.Background())
	if err != nil {
		return nil, err
	}
	out := make([]FeedWithOwner, 0, len(rows))
	for _, f := range rows {
		out = append(out, FeedWithOwner{
			Feed:  toFeed(feedFromUnreadRow(f.ID, f.UserID, f.Title, f.FeedUrl, f.HomeUrl, f.Description, f.Etag, f.LastModified, f.LastPolledAt, f.LastError, f.NextPageUrl, f.PollIntervalSec, f.PollIntervalAuto, f.LastItemAt, f.NextPollAt, f.NextPollScheduled, f.PluginName, f.DisabledReason, f.Enabled, f.IsSystem, f.Rank, f.CacheImages, f.CreatedAt)),
			Owner: f.Owner,
		})
	}
	return out, nil
}

// Count returns the total number of feeds across all users.
func (s *FeedStore) Count() (int, error) {
	n, err := s.q.CountAllFeeds(context.Background())
	return int(n), err
}
