package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/metruzanca/nanoflux/internal/db"
	"github.com/metruzanca/nanoflux/internal/sanitize"
	"github.com/metruzanca/nanoflux/internal/store/sqlcgen"
	"github.com/metruzanca/nanoflux/internal/tagnorm"
)

type Item struct {
	ID     int64
	FeedID int64 // owner/display feed; memberships live in item_feeds
	UserID int64 // denormalized owner, for user-scoped lookups and the cross index
	GUID   string
	// Identity is the stable per-feed dedup key (a plugin's Item.Identity).
	// Empty means "use GUID". Stored as items.dedup_key.
	Identity string
	// SharedKey is the cross-feed identity a plugin's SharedKeyer supplied for the
	// item (e.g. "site:type_<id>"). It is the input Upsert turns into the stored
	// items.cross_key; on a read it is empty (CrossKey carries the stored value).
	SharedKey string
	// CrossKey is the per-user cross-feed identity ("site:type_<id>"); empty when
	// the item cannot be shared between feeds. Stored
	// as items.cross_key and unique per user. Populated on read; Upsert derives
	// it from SharedKey.
	CrossKey string
	Title    string
	Link     string
	Summary  string
	// Content is a plugin-enriched body (full text, translation, transcript),
	// separate from Summary so a re-poll's snapshot refresh does not clobber it.
	// Empty means "no enrichment; render Summary".
	Content    string
	Categories []string
	ImageURL   string
	// ImageCacheKey is the object-storage key of the item's cached primary
	// image, set by the image cache at poll time. Empty means "not cached;
	// render ImageURL". It survives a snapshot refresh, which only rewrites
	// ImageURL.
	ImageCacheKey string
	// DurationSec is a media item's runtime in seconds. 0 means unknown.
	DurationSec int
	PublishedAt string
	FetchedAt   string
	Read        bool
	ReadAt      string
	Favorite    bool
	// Bookmark is membership of the special bookmarks list (save-for-later),
	// native like Favorite but a distinct signal: favorites feed the magic sort.
	Bookmark bool
}

// joinCategories encodes an item's categories for the denormalized
// items.categories column: newline-joined, so a category containing a comma or
// space stays intact. Values are canonicalized through tagnorm (NFC, trimmed,
// no leading slash, collapsed whitespace, lowercase) and deduplicated, which
// keeps the column and item_categories in one spelling.
func joinCategories(cats []string) string {
	return strings.Join(tagnorm.NormalizeAll(cats), "\n")
}

// splitCategories decodes the items.categories column back into a slice. It
// normalizes on read too, so a row stored before canonicalization (or copied
// from another row) can never surface an uppercase tag.
func splitCategories(s string) []string {
	if s == "" {
		return nil
	}
	return tagnorm.NormalizeAll(strings.Split(s, "\n"))
}

// dedupKey is the value items are deduplicated on: the item's Identity when
// set, else its GUID. Both are trimmed so a whitespace-only difference cannot
// split one entry into two rows.
func dedupKey(it Item) string {
	if k := strings.TrimSpace(it.Identity); k != "" {
		return k
	}
	return strings.TrimSpace(it.GUID)
}

// crossFeedKey normalizes an item's plugin-supplied SharedKey into the stored
// items.cross_key, or "" when the item is not cross-deduplicated. The plugin
// owns what a shared key looks like (e.g. "site:type_<id>"); the store only
// trims it and treats an empty value as "not shared".
func crossFeedKey(sharedKey string) string {
	return strings.TrimSpace(sharedKey)
}

// CrossFeedKey is the exported crossFeedKey, for callers that resolve an item
// without going through Upsert (e.g. enclosure attachment in the poller).
func CrossFeedKey(sharedKey string) string { return crossFeedKey(sharedKey) }

// DisplayTitle returns the title to render for an item, falling back to its
// external id when the feed supplied none (image-only posts and some RSS
// bridges). The stored title is feed HTML, so it is reduced to plain text
// first; a title that is only markup (an <img>, say) strips to empty and takes
// the same fallback. Every list, modal and API response renders this so a row is
// never blank. Dedup and content classification keep using the raw Title.
func (i Item) DisplayTitle() string {
	if t := strings.TrimSpace(sanitize.Text(i.Title)); t != "" {
		return t
	}
	if id := strings.TrimSpace(i.GUID); id != "" {
		return id
	}
	if id := strings.TrimSpace(i.Identity); id != "" {
		return id
	}
	return "item " + strconv.FormatInt(i.ID, 10)
}

// ItemWithFeed joins an item with its feed and author for display.
type ItemWithFeed struct {
	Item
	FeedTitle    string
	FeedURL      string
	FeedHomeURL  string // the feed's home page, for source-icon lookups
	FeedIsSystem bool   // true for a saved page (hidden per-user system feed)
	AuthorID     int64
	AuthorName   string
	Sources      []ItemSource // additional feeds this item appears in (view-time dedup)
	// ViewSources are the saved views that put this item in the collection it
	// was loaded from when the item's own feeds are not collection members.
	ViewSources []ItemViewSource
	// CollectionID is the collection context this row was rendered in (0
	// elsewhere). It lets a row toggle preserve its view-source links.
	CollectionID int64
	// Kind is the item's view-time display classification (from the plugin's
	// decorator). KindText is the default.
	Kind ItemKind
	// Attribution is the item's resolved source line ("r/cats by u/sam") from
	// the plugin's decorator, or nil to keep the author/feed source.
	Attribution []AttributionPart
	// ThumbURL is a decorator-supplied row thumbnail override ("" keeps the
	// stored ImageURL).
	ThumbURL string
	// DedupeKey is the plugin decorator's view-time content identity, consumed by
	// httpapi.dedupItems to collapse the same content (a link post crossposted to
	// several places under different titles) into one row. Empty falls back to
	// the legacy title-based collapse.
	DedupeKey string
	Timezone  string // user's IANA timezone, for relative timestamps in templates
}

// ItemSource is one alternate feed an item is a member of, besides the owner
// feed whose title/author the row displays. Populated from item_feeds (and, for
// the legacy title-based view-time collapse, by httpapi's dedupItems).
type ItemSource struct {
	FeedID     int64
	FeedTitle  string
	AuthorID   int64  // the source feed's author, for the source line's internal link
	AuthorName string // "" when the source feed has no author
	Link       string
}

// ItemViewSource is one saved view that brings an item into a collection when
// none of the collection's member feeds do. A collection groups authors, so the
// view's author is the source the UI shows; the view's own title stays out of
// the item's source line.
type ItemViewSource struct {
	ID         int64
	AuthorID   int64
	AuthorName string
}

// TagGroup is one tag predicate from a filter row: its tags are combined with
// AND (All) or OR (!All), and Exclude hides items that satisfy the predicate.
type TagGroup struct {
	Tags    []string
	All     bool
	Exclude bool
}

// FeedGroup is one feed predicate from a filter row, shaped like TagGroup.
type FeedGroup struct {
	FeedIDs []int64
	All     bool
	Exclude bool
}

// AuthorGroup is one author predicate from a filter row. It matches an item seen
// through any feed owned by one of AuthorIDs (membership, like FeedGroup). It has
// no all mode: its values always combine with OR, because an item is never a
// member of an author in more than one way.
type AuthorGroup struct {
	AuthorIDs []int64
	Exclude   bool
}

// TimeGroup is one time-window predicate from a filter row. After and Before
// are inclusive bounds in the canonical UTC TimeFormat ("" = open); Exclude
// negates the whole window, so a hide row removes items inside it.
type TimeGroup struct {
	After   string
	Before  string
	Exclude bool
}

// ViewFilter is one saved view as an item predicate. It carries the view's tag,
// feed and author groups and time windows; a view always matches all feeds.
type ViewFilter struct {
	// AuthorID is the author the view is assigned to. A view follows that
	// author's always-on rules, not the rules of the author who owns the feed
	// its items come from. 0 means the view is unassigned and unfiltered.
	AuthorID     int64
	TagGroups    []TagGroup
	FeedGroups   []FeedGroup
	AuthorGroups []AuthorGroup
	TimeGroups   []TimeGroup
}

type ItemFilter struct {
	UnreadOnly    bool
	ReadOnly      bool
	FavoritesOnly bool
	BookmarksOnly bool
	FeedID        int64 // 0 = all
	AuthorID      int64 // 0 = all (matches any membership of the author's feeds)
	OwnerAuthorID int64 // 0 = all (matches items owned by the author's feeds)
	CollectionID  int64 // 0 = all
	BeforeID      int64 // keyset cursor (descending): only items ordered before this id
	AfterID       int64 // keyset cursor (ascending): only items ordered after this id
	Ascending     bool  // oldest first (default false = newest first)
	// Magic sorts by feed taste instead of time: raised feeds first, then
	// neutral, then lowered; within a tier, feeds with more favorites first,
	// then by item time. It uses Offset rather than the keyset cursors.
	Magic bool
	// Momentum groups items into author blocks, fewest items first: authors are
	// ordered by how many items they have in the filtered set, then by name and
	// id (unassigned last), and inside a block newest first. Intended for the
	// unread tab so a reader can clear the small authors and work up. Like
	// Magic it pages by Offset.
	Momentum bool
	Offset   int // Magic/Momentum page offset (ignored by the time sorts)
	// Tags filters the list to items carrying every listed category (AND). An
	// item matches when its tag set is a superset of Tags. Empty means no tag
	// filter. Matching is exact and case-sensitive (tags are stored verbatim).
	Tags []string
	// ExcludeTags hides items carrying any listed category (OR exclusion).
	ExcludeTags []string
	// ExcludeFeedID hides items seen through that feed. 0 means no exclusion.
	ExcludeFeedID int64
	// TagGroups/FeedGroups/AuthorGroups are per-row predicates with their own
	// any/all and include/exclude semantics. The flat Tags/ExcludeTags fields
	// remain for callers that only need the simple forms.
	TagGroups    []TagGroup
	FeedGroups   []FeedGroup
	AuthorGroups []AuthorGroup
	// TimeGroups are per-row time-window predicates over
	// COALESCE(published_at, fetched_at), in UTC TimeFormat strings.
	TimeGroups []TimeGroup
	// UnclaimedOnly applies an aggregator author's display rule: hide items
	// claimed by another author. It only means something with AuthorID set.
	UnclaimedOnly bool
	// Library reads raw items instead of the author-union visible_items view.
	// The feed library's own page uses it so /feeds/{id} shows every item in
	// the feed, regardless of which authors filter it out.
	Library bool
	// InboxOnly reads the author-inbox scope: member-feed slices plus claiming
	// authors' items, without feeds no author selected. The topbar and /unread
	// use it; favorites, lists and /feeds stay on the library scope.
	InboxOnly bool
	// Views extend the scope with OR branches. With AuthorID set they are added
	// to the author's own feeds; without AuthorID they are the whole scope.
	Views []ViewFilter
	// CollectionViews extend a collection's scope with OR branches (the
	// collection's member feeds OR any matching view).
	CollectionViews []ViewFilter
	Limit           int
}

type ItemStore struct {
	q  *sqlcgen.Queries
	db *sql.DB // raw handle for hand-written queries sqlc cannot generate
	// policy is the host's per-URL site rules (from the plugin layer), used to
	// resolve an item's tokens to the user's subscribed feeds.
	policy URLPolicy
	// decorator supplies view-time item decoration (from the plugin layer).
	decorator ItemDecorator
	// views compiles saved-view recipes for background work (auto-read and
	// claims) with the same parser the author page uses.
	views *SavedViewStore
}

// Upsert stores an item for feedID, deduplicating within the feed on
// (feed_id, dedup_key) — the item's stable Identity, or its GUID when none is
// set. An item whose SharedKey is set (a plugin's SharedKeyer supplied it)
// additionally carries a per-user cross_key, so the same post arriving through
// two subscriptions resolves to one row with two memberships rather than two
// rows: read/favorite/list/share state is then shared automatically.
//
// It reports whether the item is new to feedID (a new row or a new membership),
// which the poller uses to detect an exhausted history. When the item already
// exists its content snapshot (summary, categories, thumbnail, duration) is
// refreshed without touching identity, published_at or read state.
func (s *ItemStore) Upsert(feedID int64, it Item) (inserted bool, err error) {
	res, err := s.UpsertMany(feedID, []Item{it})
	if err != nil {
		return false, err
	}
	return res[0].Inserted, nil
}

// UpsertResult is one item's outcome from UpsertMany.
type UpsertResult struct {
	ItemID   int64
	Inserted bool
}

// UpsertMany stores a feed's freshly parsed items in one transaction and returns
// each item's stored id and whether it is new to the feed (a new row or a new
// membership). Batching turns a page's many small write transactions into one,
// which matters on a single-writer SQLite host, and the returned ids save the
// caller a lookup per item.
func (s *ItemStore) UpsertMany(feedID int64, items []Item) ([]UpsertResult, error) {
	out := make([]UpsertResult, len(items))
	if len(items) == 0 {
		return out, nil
	}
	ctx := context.Background()
	tx, err := s.db.Begin()
	if err != nil {
		return nil, fmt.Errorf("begin upsert: %w", err)
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)

	userID, err := q.FeedUserID(ctx, feedID)
	if err != nil {
		return nil, fmt.Errorf("upsert item feed owner: %w", err)
	}
	for i, it := range items {
		itemID, inserted, err := upsertTx(ctx, tx, q, feedID, userID, it)
		if err != nil {
			return nil, err
		}
		out[i] = UpsertResult{ItemID: itemID, Inserted: inserted}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit upsert: %w", err)
	}
	return out, nil
}

// upsertTx is the per-item upsert, run inside a caller-provided transaction. It
// reports the stored row id and whether the item is new to feedID.
func upsertTx(ctx context.Context, tx *sql.Tx, q *sqlcgen.Queries, feedID, userID int64, it Item) (itemID int64, inserted bool, err error) {
	it.Summary = sanitize.HTML(it.Summary)
	it.GUID = strings.TrimSpace(it.GUID)
	it.Identity = strings.TrimSpace(it.Identity)
	key := dedupKey(it)
	crossKey := crossFeedKey(it.SharedKey)

	if crossKey != "" {
		itemID, err = q.GetItemByUserCrossKey(ctx, sqlcgen.GetItemByUserCrossKeyParams{
			UserID:   userID,
			CrossKey: crossKey,
		})
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, false, fmt.Errorf("upsert item cross lookup: %w", err)
		}
		if errors.Is(err, sql.ErrNoRows) {
			itemID = 0
		}
	}

	// The row this feed already stored for the same identity. A pre-cross-key
	// row can coexist with the cross-key row that now owns the post; it must be
	// folded into the owner rather than having the key assigned to it, which
	// would violate the per-user cross-key unique index and fail the whole
	// batch (leaving the feed unable to ingest anything).
	if itemID != 0 {
		localID, lookupErr := q.GetItemByDedupKey(ctx, sqlcgen.GetItemByDedupKeyParams{
			FeedID:   feedID,
			DedupKey: key,
		})
		if lookupErr != nil && !errors.Is(lookupErr, sql.ErrNoRows) {
			return 0, false, fmt.Errorf("upsert item local lookup: %w", lookupErr)
		}
		if lookupErr == nil && localID != 0 && localID != itemID {
			if err := mergeItemInto(ctx, tx, itemID, localID); err != nil {
				return 0, false, fmt.Errorf("merge item cross duplicate: %w", err)
			}
		}
	}

	newRow := false
	if itemID == 0 {
		res, err := q.UpsertItem(ctx, sqlcgen.UpsertItemParams{
			FeedID:      feedID,
			UserID:      userID,
			Guid:        it.GUID,
			DedupKey:    key,
			CrossKey:    crossKey,
			Title:       it.Title,
			Link:        it.Link,
			Summary:     it.Summary,
			Categories:  joinCategories(it.Categories),
			ImageUrl:    ns(it.ImageURL),
			DurationSec: ni(int64(it.DurationSec)),
			PublishedAt: ns(it.PublishedAt),
			FetchedAt:   it.FetchedAt,
			Read:        it.Read,
			ReadAt:      ns(it.ReadAt),
		})
		if err != nil {
			return 0, false, fmt.Errorf("upsert item: %w", err)
		}
		n, err := res.RowsAffected()
		if err != nil {
			return 0, false, fmt.Errorf("upsert item rows affected: %w", err)
		}
		newRow = n > 0
		// Resolve the id whether we inserted or collided on (feed_id, dedup_key).
		itemID, err = q.GetItemByDedupKey(ctx, sqlcgen.GetItemByDedupKeyParams{
			FeedID:   feedID,
			DedupKey: key,
		})
		if err != nil {
			return 0, false, fmt.Errorf("upsert item resolve id: %w", err)
		}
	}

	// A row that predates the cross-key backfill (or was stored by a feed that
	// did not derive one) adopts it now, so subsequent polls resolve to it.
	// Scoped to the resolved row: assigning by (feed_id, dedup_key) could also
	// hit a stray duplicate that is already merged above or that belongs to
	// another feed.
	if crossKey != "" && !newRow {
		if err := q.SetItemCrossKeyByID(ctx, sqlcgen.SetItemCrossKeyByIDParams{
			CrossKey: crossKey,
			ID:       itemID,
		}); err != nil {
			return 0, false, fmt.Errorf("set item cross key: %w", err)
		}
	}

	// Refresh the content snapshot of an already-stored row (including one owned
	// by another feed), so a cross-feed member tracks the live feed too. Read
	// the stored snapshot first: a poll that changed nothing skips both the
	// update and the category delete/insert.
	categories := joinCategories(it.Categories)
	if !newRow {
		snap, err := q.GetItemSnapshotByID(ctx, itemID)
		if err != nil {
			return 0, false, fmt.Errorf("read item snapshot: %w", err)
		}
		if snap.Summary != it.Summary || snap.Categories != categories ||
			snap.ImageUrl != ns(it.ImageURL) || snap.DurationSec != ni(int64(it.DurationSec)) {
			if err := q.UpdateItemSnapshotByID(ctx, sqlcgen.UpdateItemSnapshotByIDParams{
				Summary:     it.Summary,
				Categories:  categories,
				ImageUrl:    ns(it.ImageURL),
				DurationSec: ni(int64(it.DurationSec)),
				ID:          itemID,
			}); err != nil {
				return 0, false, fmt.Errorf("refresh item snapshot: %w", err)
			}
		}
		if snap.Categories != categories {
			if err := syncItemCategories(ctx, q, itemID, it.Categories); err != nil {
				return 0, false, fmt.Errorf("sync item categories: %w", err)
			}
		}
	} else if err := insertItemCategories(ctx, q, itemID, it.Categories); err != nil {
		return 0, false, fmt.Errorf("insert item categories: %w", err)
	}

	// Membership makes the item visible in this feed's streams. A new membership
	// (or a new row) counts as new for this feed.
	mres, err := q.AddItemFeed(ctx, sqlcgen.AddItemFeedParams{ItemID: itemID, FeedID: feedID})
	if err != nil {
		return 0, false, fmt.Errorf("add item feed: %w", err)
	}
	mn, err := mres.RowsAffected()
	if err != nil {
		return 0, false, fmt.Errorf("add item feed rows affected: %w", err)
	}
	return itemID, newRow || mn > 0, nil
}

func (s *ItemStore) List(userID int64, f ItemFilter) ([]ItemWithFeed, error) {
	items, _, err := s.ListPage(userID, f)
	return items, err
}

// ListPage returns up to f.Limit items plus whether more exist beyond them,
// so callers can render a "load more" button. Items are ordered newest first
// (oldest first when f.Ascending); pass the last returned id as f.BeforeID (desc)
// or f.AfterID (asc) to page further. One extra row is fetched to detect the
// next page. When f.Magic is set, items instead sort by feed taste (see
// ListItemsMagic), and when f.Momentum is set they group by author backlog; both
// page by f.Offset.
func (s *ItemStore) ListPage(userID int64, f ItemFilter) ([]ItemWithFeed, bool, error) {
	limit := f.Limit
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	// Tag exclusion and feed exclusion are variable-shape predicates the
	// generated queries (fixed placeholders) cannot express, so any active tag
	// filter or negative filter uses the hand-written dynamic query. An author
	// scope also uses it: the author's own rules must apply to items reached
	// through feed membership, which visible_items (keyed on the owner feed's
	// author) cannot express. The momentum sort needs a window count over that
	// same filtered set, so it always uses the dynamic query too. sqlc owns the
	// rest of the list paths.
	if f.InboxOnly || f.Library || f.AuthorID != 0 || f.UnclaimedOnly || f.Momentum || len(f.Tags) > 0 || len(f.ExcludeTags) > 0 || f.ExcludeFeedID != 0 ||
		len(f.TagGroups) > 0 || len(f.FeedGroups) > 0 || len(f.AuthorGroups) > 0 || len(f.TimeGroups) > 0 ||
		len(f.Views) > 0 || len(f.CollectionViews) > 0 {
		return s.listPageTagged(userID, f, limit)
	}
	if f.Magic {
		rows, err := s.q.ListItemsMagic(context.Background(), sqlcgen.ListItemsMagicParams{
			UserID:       userID,
			FeedID:       f.FeedID,
			AuthorID:     f.AuthorID,
			CollectionID: f.CollectionID,
			Unread:       boolInt(f.UnreadOnly),
			Read:         boolInt(f.ReadOnly),
			Favorites:    boolInt(f.FavoritesOnly),
			Bookmarks:    boolInt(f.BookmarksOnly),
			Limit:        int64(limit) + 1,
			Offset:       int64(f.Offset),
		})
		if err != nil {
			return nil, false, err
		}
		hasMore := len(rows) > limit
		if hasMore {
			rows = rows[:limit]
		}
		out := make([]ItemWithFeed, 0, len(rows))
		for _, r := range rows {
			out = append(out, toItemWithFeed(r.ID, r.FeedID, r.Guid, r.Title, r.Link, r.Summary, r.Categories,
				r.ImageUrl, r.ImageCacheKey, r.DurationSec, r.PublishedAt, r.FetchedAt, r.Read, r.Favorite, r.Bookmark, r.ReadAt,
				r.FeedTitle, r.FeedUrl, r.FeedHomeUrl, r.FeedIsSystem, r.AuthorID, r.AuthorName))
		}
		if err := s.attachSources(userID, out); err != nil {
			return nil, false, err
		}
		return out, hasMore, nil
	}
	if f.Ascending {
		rows, err := s.q.ListItemsAsc(context.Background(), sqlcgen.ListItemsAscParams{
			UserID:       userID,
			FeedID:       f.FeedID,
			AuthorID:     f.AuthorID,
			CollectionID: f.CollectionID,
			Unread:       boolInt(f.UnreadOnly),
			Read:         boolInt(f.ReadOnly),
			Favorites:    boolInt(f.FavoritesOnly),
			Bookmarks:    boolInt(f.BookmarksOnly),
			AfterID:      f.AfterID,
			Limit:        int64(limit) + 1,
		})
		if err != nil {
			return nil, false, err
		}
		hasMore := len(rows) > limit
		if hasMore {
			rows = rows[:limit]
		}
		out := make([]ItemWithFeed, 0, len(rows))
		for _, r := range rows {
			out = append(out, toItemWithFeed(r.ID, r.FeedID, r.Guid, r.Title, r.Link, r.Summary, r.Categories,
				r.ImageUrl, r.ImageCacheKey, r.DurationSec, r.PublishedAt, r.FetchedAt, r.Read, r.Favorite, r.Bookmark, r.ReadAt,
				r.FeedTitle, r.FeedUrl, r.FeedHomeUrl, r.FeedIsSystem, r.AuthorID, r.AuthorName))
		}
		if err := s.attachSources(userID, out); err != nil {
			return nil, false, err
		}
		return out, hasMore, nil
	}
	rows, err := s.q.ListItems(context.Background(), sqlcgen.ListItemsParams{
		UserID:       userID,
		FeedID:       f.FeedID,
		AuthorID:     f.AuthorID,
		CollectionID: f.CollectionID,
		Unread:       boolInt(f.UnreadOnly),
		Read:         boolInt(f.ReadOnly),
		Favorites:    boolInt(f.FavoritesOnly),
		Bookmarks:    boolInt(f.BookmarksOnly),
		BeforeID:     f.BeforeID,
		Limit:        int64(limit) + 1,
	})
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	out := make([]ItemWithFeed, 0, len(rows))
	for _, r := range rows {
		out = append(out, toItemWithFeed(r.ID, r.FeedID, r.Guid, r.Title, r.Link, r.Summary, r.Categories,
			r.ImageUrl, r.ImageCacheKey, r.DurationSec, r.PublishedAt, r.FetchedAt, r.Read, r.Favorite, r.Bookmark, r.ReadAt,
			r.FeedTitle, r.FeedUrl, r.FeedHomeUrl, r.FeedIsSystem, r.AuthorID, r.AuthorName))
	}
	if err := s.attachSources(userID, out); err != nil {
		return nil, false, err
	}
	return out, hasMore, nil
}

func (s *ItemStore) ByID(userID, id int64) (Item, error) {
	it, err := s.q.GetItem(context.Background(), sqlcgen.GetItemParams{ID: id, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return Item{}, ErrNotFound
	}
	if err != nil {
		return Item{}, err
	}
	return toItem(it), nil
}

// ByFeedIdentity returns the id of the item stored for (feedID, identity), or 0
// when it does not exist. identity is the item's stable dedup key: its
// Identity when set, else its GUID.
func (s *ItemStore) ByFeedIdentity(feedID int64, identity string) (int64, error) {
	id, err := s.q.GetItemByDedupKey(context.Background(), sqlcgen.GetItemByDedupKeyParams{
		FeedID:   feedID,
		DedupKey: strings.TrimSpace(identity),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

// ByUserCrossKey returns the id of the item stored for an identity shared
// across a user's feeds (crossKey), or 0 when it does not exist.
func (s *ItemStore) ByUserCrossKey(userID int64, crossKey string) (int64, error) {
	id, err := s.q.GetItemByUserCrossKey(context.Background(), sqlcgen.GetItemByUserCrossKeyParams{
		UserID:   userID,
		CrossKey: strings.TrimSpace(crossKey),
	})
	if errors.Is(err, sql.ErrNoRows) {
		return 0, nil
	}
	if err != nil {
		return 0, err
	}
	return id, nil
}

// IngestItemID resolves the stored row for a just-ingested entry: its stable
// per-feed identity first, then the user's cross-feed identity. Used to attach
// enclosures to the row however it was first stored.
func (s *ItemStore) IngestItemID(userID, feedID int64, identity, crossKey string) (int64, error) {
	id, err := s.ByFeedIdentity(feedID, identity)
	if err != nil || id != 0 {
		return id, err
	}
	if crossKey == "" {
		return 0, nil
	}
	return s.ByUserCrossKey(userID, crossKey)
}

// ListReadHistory returns a page of the user's read items, most recently read
// first (read_at desc, id desc), for the history page. Offset-paged, since
// read_at is not unique.
func (s *ItemStore) ListReadHistory(userID int64, offset, limit int) ([]ItemWithFeed, bool, error) {
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	rows, err := s.q.ListItemsReadHistory(context.Background(), sqlcgen.ListItemsReadHistoryParams{
		UserID: userID,
		Limit:  int64(limit) + 1,
		Offset: int64(offset),
	})
	if err != nil {
		return nil, false, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	out := make([]ItemWithFeed, 0, len(rows))
	for _, r := range rows {
		out = append(out, toItemWithFeed(r.ID, r.FeedID, r.Guid, r.Title, r.Link, r.Summary, r.Categories,
			r.ImageUrl, r.ImageCacheKey, r.DurationSec, r.PublishedAt, r.FetchedAt, r.Read, r.Favorite, r.Bookmark, r.ReadAt,
			r.FeedTitle, r.FeedUrl, r.FeedHomeUrl, r.FeedIsSystem, r.AuthorID, r.AuthorName))
	}
	if err := s.attachSources(userID, out); err != nil {
		return nil, false, err
	}
	return out, hasMore, nil
}

// ListReadHistoryFiltered is ListReadHistory with tag/feed/time predicates
// applied. It keeps the history order (most recently read first) and offset
// paging. With no predicates it delegates to the generated query.
func (s *ItemStore) ListReadHistoryFiltered(userID int64, offset, limit int, f ItemFilter) ([]ItemWithFeed, bool, error) {
	if len(f.TagGroups) == 0 && len(f.FeedGroups) == 0 && len(f.AuthorGroups) == 0 && len(f.TimeGroups) == 0 {
		return s.ListReadHistory(userID, offset, limit)
	}
	if limit <= 0 || limit > 500 {
		limit = 100
	}
	f.ReadOnly = true
	f.UnreadOnly = false
	f.FavoritesOnly = false
	f.BookmarksOnly = false
	f.BeforeID, f.AfterID, f.Offset = 0, 0, 0
	var b strings.Builder
	b.WriteString(itemListColumns("visible_items"))
	b.WriteString(" WHERE i.user_id = ?")
	args := []any{userID}
	appendItemFilterPredicates(&b, &args, f)
	b.WriteString(" ORDER BY i.read_at DESC, i.id DESC LIMIT ? OFFSET ?")
	args = append(args, limit+1, offset)
	rows, err := s.db.QueryContext(context.Background(), b.String(), args...)
	if err != nil {
		return nil, false, err
	}
	out, hasMore, err := scanItemList(rows, limit)
	if err != nil {
		return nil, false, err
	}
	if err := s.attachSources(userID, out); err != nil {
		return nil, false, err
	}
	return out, hasMore, nil
}

// itemListColumns is the shared SELECT list for the item list queries (the
// generated ListItems* and the hand-written tagged variant), so both scan the
// same sqlcgen.ListItemsRow shape. from is "visible_items" for normal reads and
// "items" only for the author-filter preview, which must evaluate draft rules
// without the saved ones.
func itemListColumns(from string) string {
	return itemListColumnsExtra(from, "")
}

// itemListColumnsExtra is itemListColumns with an extra trailing SELECT column,
// used by the momentum sort to carry the per-author count out of the inner
// query.
func itemListColumnsExtra(from, extra string) string {
	return `SELECT i.id, i.feed_id, i.guid, i.title, i.link, i.summary, i.categories, i.image_url, i.image_cache_key, i.duration_sec,
       i.published_at, i.fetched_at, i.read, i.favorite, i.bookmark, i.read_at,
       f.title AS feed_title, f.feed_url AS feed_url, f.home_url AS feed_home_url,
       f.is_system AS feed_is_system,
       a.id AS author_id, a.name AS author_name` + extra + `
FROM ` + from + ` i
JOIN feeds f ON f.id = i.feed_id
LEFT JOIN authors a ON a.id = (
	SELECT af.author_id FROM author_feeds af WHERE af.feed_id = f.id
	ORDER BY af.created_at, af.author_id LIMIT 1
)`
}

// itemListColumnNames is the bare column list matching itemListColumns, used by
// the momentum sort to re-project a wrapped query back to the row shape
// scanItemList expects.
const itemListColumnNames = `id, feed_id, guid, title, link, summary, categories, image_url, image_cache_key, duration_sec,
       published_at, fetched_at, read, favorite, bookmark, read_at,
       feed_title, feed_url, feed_home_url, feed_is_system, author_id, author_name`

// scanItemList reads rows selected with itemListColumns into ItemWithFeed values.
func scanItemList(rows *sql.Rows, limit int) ([]ItemWithFeed, bool, error) {
	defer rows.Close()
	out := make([]ItemWithFeed, 0, limit)
	for rows.Next() {
		var r sqlcgen.ListItemsRow
		if err := rows.Scan(&r.ID, &r.FeedID, &r.Guid, &r.Title, &r.Link, &r.Summary, &r.Categories,
			&r.ImageUrl, &r.ImageCacheKey, &r.DurationSec, &r.PublishedAt, &r.FetchedAt, &r.Read, &r.Favorite, &r.Bookmark, &r.ReadAt,
			&r.FeedTitle, &r.FeedUrl, &r.FeedHomeUrl, &r.FeedIsSystem, &r.AuthorID, &r.AuthorName); err != nil {
			return nil, false, err
		}
		out = append(out, toItemWithFeed(r.ID, r.FeedID, r.Guid, r.Title, r.Link, r.Summary, r.Categories,
			r.ImageUrl, r.ImageCacheKey, r.DurationSec, r.PublishedAt, r.FetchedAt, r.Read, r.Favorite, r.Bookmark, r.ReadAt,
			r.FeedTitle, r.FeedUrl, r.FeedHomeUrl, r.FeedIsSystem, r.AuthorID, r.AuthorName))
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	hasMore := len(out) > limit
	if hasMore {
		out = out[:limit]
	}
	return out, hasMore, nil
}

// listPageTagged is ListPage with a variable-shape tag/feed predicate. It builds
// the query dynamically because the group set is variable and the generated
// queries have a fixed placeholder shape. It mirrors ListItems' scope,
// read/favorite/bookmark, saved-page and cursor semantics, and supports all
// three sorts. limit is the caller's already-clamped page size.
func (s *ItemStore) listPageTagged(userID int64, f ItemFilter, limit int) ([]ItemWithFeed, bool, error) {
	return s.listPageTaggedFrom(userID, f, limit, f.itemSource())
}

// itemSource is the table a scoped read starts from. An author scope and a
// saved-view scope read raw items: an author page applies the scoped author's
// rules to items reached through the author's feeds (a cross-feed item can be
// owned by another author), and a view follows its assigned author. Every other
// read uses the author-filtered visible_items view.
func (f ItemFilter) itemSource() string {
	if f.InboxOnly {
		return "inbox_items"
	}
	if f.Library || f.AuthorID != 0 || f.UnclaimedOnly || len(f.Views) > 0 || len(f.CollectionViews) > 0 {
		return "items"
	}
	return "visible_items"
}

func (s *ItemStore) listPageTaggedFrom(userID int64, f ItemFilter, limit int, from string) ([]ItemWithFeed, bool, error) {
	var b strings.Builder
	var args []any
	// Momentum wraps the filtered list in a subselect that carries each author's
	// item count, then orders by it. The count is over the rows the same
	// predicates selected, so active filters, views and author rules all shape
	// the backlog exactly as they shape the list.
	if f.Momentum {
		b.WriteString("SELECT ")
		b.WriteString(itemListColumnNames)
		b.WriteString(" FROM (")
	}
	extra := ""
	if f.Momentum {
		extra = `,
       COUNT(*) OVER (PARTITION BY f.id) AS feed_backlog`
	}
	b.WriteString(itemListColumnsExtra(from, extra))
	if f.Magic {
		b.WriteString(` LEFT JOIN (
			SELECT feed_id, COUNT(*) AS fav_count FROM items
			WHERE user_id = ? AND favorite = 1 GROUP BY feed_id
		) fc ON fc.feed_id = i.feed_id`)
		args = append(args, userID)
	}
	b.WriteString(" WHERE i.user_id = ?")
	args = append(args, userID)
	appendItemFilterPredicates(&b, &args, f)
	switch {
	case f.Momentum:
		b.WriteString(") ORDER BY feed_backlog ASC, COALESCE(feed_title, '') ASC, feed_id ASC, COALESCE(published_at, fetched_at) DESC, id DESC LIMIT ? OFFSET ?")
		args = append(args, limit+1, f.Offset)
	case f.Magic:
		b.WriteString(" ORDER BY CASE WHEN f.rank > 0 THEN 0 WHEN f.rank < 0 THEN 2 ELSE 1 END ASC, COALESCE(fc.fav_count, 0) DESC, COALESCE(i.published_at, i.fetched_at) DESC, i.id DESC LIMIT ? OFFSET ?")
		args = append(args, limit+1, f.Offset)
	case f.Ascending:
		if f.AfterID != 0 {
			b.WriteString(" AND (COALESCE(i.published_at, i.fetched_at), i.id) > (SELECT COALESCE(published_at, fetched_at), id FROM items WHERE id = ?)")
			args = append(args, f.AfterID)
		}
		b.WriteString(" ORDER BY COALESCE(i.published_at, i.fetched_at) ASC, i.id ASC LIMIT ?")
		args = append(args, limit+1)
	default:
		if f.BeforeID != 0 {
			b.WriteString(" AND (COALESCE(i.published_at, i.fetched_at), i.id) < (SELECT COALESCE(published_at, fetched_at), id FROM items WHERE id = ?)")
			args = append(args, f.BeforeID)
		}
		b.WriteString(" ORDER BY COALESCE(i.published_at, i.fetched_at) DESC, i.id DESC LIMIT ?")
		args = append(args, limit+1)
	}

	rows, err := s.db.QueryContext(context.Background(), b.String(), args...)
	if err != nil {
		return nil, false, err
	}
	out, hasMore, err := scanItemList(rows, limit)
	if err != nil {
		return nil, false, err
	}
	if err := s.attachSources(userID, out); err != nil {
		return nil, false, err
	}
	return out, hasMore, nil
}

// appendItemFilterPredicates adds the scope, view state, saved-page and
// tag/feed predicates shared by the dynamic item list and its count. The query
// must join feeds as f and items as i. rawBase reports that the caller selected
// from raw items rather than visible_items, so the author/collection feed
// branches have to carry their own visibility check.
func appendItemFilterPredicates(b *strings.Builder, args *[]any, f ItemFilter) {
	if f.FeedID != 0 {
		b.WriteString(" AND EXISTS (SELECT 1 FROM item_feeds mf WHERE mf.item_id = i.id AND mf.feed_id = ?)")
		*args = append(*args, f.FeedID)
	}
	if f.AuthorID != 0 || f.UnclaimedOnly || len(f.Views) > 0 {
		clause, scopeArgs := authorScopeClauseWith("i.id", "COALESCE(i.published_at, i.fetched_at)", f.AuthorID, f.Views, f.UnclaimedOnly)
		if clause != "" {
			b.WriteString(" AND ")
			b.WriteString(clause)
			*args = append(*args, scopeArgs...)
		}
	}
	if f.OwnerAuthorID != 0 {
		b.WriteString(" AND EXISTS (SELECT 1 FROM item_feeds oamf JOIN author_feeds oaaf ON oaaf.feed_id = oamf.feed_id WHERE oamf.item_id = i.id AND oaaf.author_id = ?)")
		*args = append(*args, f.OwnerAuthorID)
	}
	if f.CollectionID != 0 || len(f.CollectionViews) > 0 {
		clause, scopeArgs := collectionScopeClause("i.id", "COALESCE(i.published_at, i.fetched_at)", f.CollectionID, f.CollectionViews)
		if clause != "" {
			b.WriteString(" AND ")
			b.WriteString(clause)
			*args = append(*args, scopeArgs...)
		}
	}
	if f.UnreadOnly {
		b.WriteString(" AND i.read = 0")
	}
	if f.ReadOnly {
		b.WriteString(" AND i.read = 1")
	}
	if f.FavoritesOnly {
		b.WriteString(" AND i.favorite = 1")
	}
	if f.BookmarksOnly {
		b.WriteString(" AND i.bookmark = 1")
	}
	// Saved pages (system feed items) surface only in favorites and bookmarks;
	// keep them out of the unread/read/feed/author/collection streams.
	if !f.FavoritesOnly && !f.BookmarksOnly {
		b.WriteString(" AND f.is_system = 0")
	}
	for _, tag := range f.Tags {
		b.WriteString(" AND EXISTS (SELECT 1 FROM item_categories ic WHERE ic.item_id = i.id AND ic.category = ?)")
		*args = append(*args, tagnorm.Normalize(tag))
	}
	for _, tag := range f.ExcludeTags {
		b.WriteString(" AND NOT EXISTS (SELECT 1 FROM item_categories ic WHERE ic.item_id = i.id AND ic.category = ?)")
		*args = append(*args, tagnorm.Normalize(tag))
	}
	if f.ExcludeFeedID != 0 {
		b.WriteString(" AND NOT EXISTS (SELECT 1 FROM item_feeds mfx WHERE mfx.item_id = i.id AND mfx.feed_id = ?)")
		*args = append(*args, f.ExcludeFeedID)
	}
	appendFilterGroups(b, args, "i.id", f.TagGroups, f.FeedGroups, f.AuthorGroups)
	appendTimeGroups(b, args, "COALESCE(i.published_at, i.fetched_at)", f.TimeGroups)
}

// authorScopeClause builds the OR of an author's owned feeds and any saved views
// assigned to that author. itemID is the item-id expression of the caller's
// query; timeExpr is its item-time expression. The owned-feed branch applies the
// scoped author's rules to items reached through feed membership, not the rules
// of the author who owns the item's feed: a cross-feed post can be owned by
// another author while still being part of this author's feed. A view branch
// applies the rules of the author the view is assigned to (see viewFilterClause).
func authorScopeClause(itemID, timeExpr string, authorID int64, views []ViewFilter) (string, []any) {
	return authorScopeClauseWith(itemID, timeExpr, authorID, views, false)
}

// authorScopeClauseWith is authorScopeClause with the aggregator display rule:
// an aggregator hides every item claimed by another author. The claim
// subtraction is page-local; global and collection reads do not pass it.
func authorScopeClauseWith(itemID, timeExpr string, authorID int64, views []ViewFilter, unclaimedOnly bool) (string, []any) {
	var branches []string
	var args []any
	if authorID != 0 {
		branch := "EXISTS (SELECT 1 FROM item_feeds mf JOIN author_feeds af ON af.feed_id = mf.feed_id WHERE mf.item_id = " + itemID + " AND af.author_id = ? AND (" + authorRulesVisibleSQL(itemID, "af.author_id") + "))"
		branches = append(branches, branch)
		args = append(args, authorID)
	}
	for _, v := range views {
		clause, viewArgs := viewFilterClause(itemID, timeExpr, v)
		if clause == "" {
			clause = "1=1"
		}
		branches = append(branches, "("+clause+")")
		args = append(args, viewArgs...)
	}
	if len(branches) == 0 {
		return "", nil
	}
	clause := "(" + strings.Join(branches, " OR ") + ")"
	if unclaimedOnly {
		self := authorID
		if self == 0 {
			for _, v := range views {
				if v.AuthorID != 0 {
					self = v.AuthorID
					break
				}
			}
		}
		if self != 0 {
			clause += " AND NOT EXISTS (SELECT 1 FROM item_claims ic WHERE ic.item_id = " + itemID + " AND ic.author_id <> ?)"
			args = append(args, self)
		}
	}
	return clause, args
}

// collectionScopeClause builds the OR of a collection's member authors' member
// feeds and the views those authors carry. Each member-feed branch applies that
// member author's rules, so an item appears when any member author's slice
// includes it. itemID is the item-id expression of the caller's query; timeExpr
// is its item-time expression.
func collectionScopeClause(itemID, timeExpr string, collectionID int64, views []ViewFilter) (string, []any) {
	var branches []string
	var args []any
	if collectionID != 0 {
		branch := "EXISTS (SELECT 1 FROM item_feeds mf JOIN author_feeds af ON af.feed_id = mf.feed_id JOIN collection_authors ca ON ca.author_id = af.author_id WHERE mf.item_id = " + itemID + " AND ca.collection_id = ? AND (" + authorRulesVisibleSQL(itemID, "af.author_id") + "))"
		branches = append(branches, branch)
		args = append(args, collectionID)
	}
	for _, v := range views {
		clause, viewArgs := viewFilterClause(itemID, timeExpr, v)
		if clause == "" {
			clause = "1=1"
		}
		branches = append(branches, "("+clause+")")
		args = append(args, viewArgs...)
	}
	if len(branches) == 0 {
		return "", nil
	}
	return "(" + strings.Join(branches, " OR ") + ")", args
}

// viewFilterClause builds one saved view's predicate over an item alias. The
// view always matches all feeds; its tag/feed groups and time windows are the
// only content restrictions. System-feed (saved page) items never match a view.
// When the view is assigned to an author, that author's always-on rules also
// apply: a view is filtered by its assigned author, not by the author who owns
// the feed its items come from.
func viewFilterClause(itemID, timeExpr string, v ViewFilter) (string, []any) {
	parts := []string{
		itemID + " NOT IN (SELECT si.id FROM items si JOIN feeds sisf ON sisf.id = si.feed_id WHERE sisf.is_system = 1)",
	}
	var args []any
	if clause, groupArgs := filterGroupsClause(itemID, v.TagGroups, v.FeedGroups, v.AuthorGroups); clause != "" {
		parts = append(parts, "("+clause+")")
		args = append(args, groupArgs...)
	}
	if clause, timeArgs := timeGroupsClause(timeExpr, v.TimeGroups); clause != "" {
		parts = append(parts, "("+clause+")")
		args = append(args, timeArgs...)
	}
	if v.AuthorID != 0 {
		parts = append(parts, "("+authorRulesVisibleSQL(itemID, "?")+")")
		// authorRulesVisibleSQL binds the author twice (hide and show rules).
		args = append(args, v.AuthorID, v.AuthorID)
	}
	return strings.Join(parts, " AND "), args
}

// authorRulesVisibleSQL is the per-author form of the visible_items predicate:
// the item is visible under the rules of the author identified by authorExpr. An
// author page passes `af.author_id` from its member-feeds branch; a saved view
// passes `?` and binds its assigned author twice (the hide subquery and the show
// subquery). visible_items applies the same expression to the item's owner
// author. Keep the three in sync (TestAuthorRulesVisibleSQLMatchesView guards
// the view/duplication).
func authorRulesVisibleSQL(itemID, authorExpr string) string {
	match := authorRuleMatchSQL(itemID)
	return `NOT EXISTS (
		SELECT 1 FROM author_filter_rules r
		WHERE r.author_id = ` + authorExpr + ` AND r.action = 'hide' AND (` + match + `)
	)
	AND NOT EXISTS (
		SELECT 1 FROM author_filter_rules r
		WHERE r.author_id = ` + authorExpr + ` AND r.action = 'show' AND NOT (` + match + `)
	)`
}

// authorRuleMatchSQL is one rule's match expression over an item alias, the same
// shape visible_items uses. r is the author_filter_rules row.
func authorRuleMatchSQL(itemID string) string {
	return `CASE r.kind
		WHEN 'tag' THEN CASE r.combine
			WHEN 'all' THEN
				(SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
				   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
				  WHERE ic.item_id = ` + itemID + `)
				= (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
			ELSE EXISTS (SELECT 1 FROM item_categories ic
				   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
				  WHERE ic.item_id = ` + itemID + `)
		END
		WHEN 'feed' THEN CASE r.combine
			WHEN 'all' THEN
				(SELECT COUNT(DISTINCT mf2.feed_id) FROM item_feeds mf2
				   JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
				   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
				  WHERE mf2.item_id = ` + itemID + `)
				= (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
			ELSE EXISTS (SELECT 1 FROM item_feeds mf2
				   JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
				   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
				  WHERE mf2.item_id = ` + itemID + `)
		END
		WHEN 'author' THEN EXISTS (SELECT 1 FROM item_feeds mfa
			   JOIN author_feeds afa ON afa.feed_id = mfa.feed_id
			   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(afa.author_id AS TEXT)
			  WHERE mfa.item_id = ` + itemID + `)
		ELSE 0
	END`
}

// TabCounts is the unread/read/favorite split of one item scope.
type TabCounts struct {
	Unread    int
	Read      int
	Favorites int
}

// CountTabsFilter counts the unread, read and favorited items of one scope in a
// single scan. f must not carry a tab restriction (UnreadOnly and friends), or
// the other counts collapse to zero. It backs a scoped list's tab badges, which
// would otherwise run three separate counts over the same predicate.
func (s *ItemStore) CountTabsFilter(userID int64, f ItemFilter) (TabCounts, error) {
	source := f.itemSource()
	var b strings.Builder
	b.WriteString(`SELECT COUNT(CASE WHEN i.read = 0 THEN 1 END),
		COUNT(CASE WHEN i.read = 1 THEN 1 END),
		COUNT(CASE WHEN i.favorite = 1 THEN 1 END)
		FROM ` + source + ` i JOIN feeds f ON f.id = i.feed_id WHERE i.user_id = ?`)
	args := []any{userID}
	appendItemFilterPredicates(&b, &args, f)
	var t TabCounts
	err := s.db.QueryRowContext(context.Background(), b.String(), args...).Scan(&t.Unread, &t.Read, &t.Favorites)
	return t, err
}

// CountFiltered counts the items ListPage would return for f, ignoring its
// cursor and limit. It backs the "N matching" badge on a filtered item list.
func (s *ItemStore) CountFiltered(userID int64, f ItemFilter) (int, error) {
	return s.countFilteredFrom(userID, f, f.itemSource())
}

func (s *ItemStore) countFilteredFrom(userID int64, f ItemFilter, from string) (int, error) {
	var b strings.Builder
	b.WriteString(`SELECT COUNT(*) FROM ` + from + ` i JOIN feeds f ON f.id = i.feed_id WHERE i.user_id = ?`)
	args := []any{userID}
	appendItemFilterPredicates(&b, &args, f)
	var n int
	if err := s.db.QueryRowContext(context.Background(), b.String(), args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// MatchingViews reports which of the supplied view predicates each item
// matches. Values are positions into views. It reuses the same clause the
// collection scope uses, so view-source attribution cannot drift from the list
// the item appears in.
func (s *ItemStore) MatchingViews(userID int64, itemIDs []int64, views []ViewFilter) (map[int64][]int, error) {
	out := make(map[int64][]int)
	if userID == 0 || len(itemIDs) == 0 || len(views) == 0 {
		return out, nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	var b strings.Builder
	args := make([]any, 0, len(views)*(len(itemIDs)+4))
	for i, v := range views {
		if i > 0 {
			b.WriteString(" UNION ALL ")
		}
		clause, viewArgs := viewFilterClause("i.id", "COALESCE(i.published_at, i.fetched_at)", v)
		b.WriteString("SELECT ? AS view_index, i.id FROM items i WHERE i.user_id = ? AND i.id IN (")
		b.WriteString(placeholders)
		b.WriteString(") AND (")
		b.WriteString(clause)
		b.WriteString(")")
		args = append(args, i, userID)
		for _, id := range itemIDs {
			args = append(args, id)
		}
		args = append(args, viewArgs...)
	}
	rows, err := s.db.QueryContext(context.Background(), b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var index int
		var id int64
		if err := rows.Scan(&index, &id); err != nil {
			return nil, err
		}
		out[id] = append(out[id], index)
	}
	return out, rows.Err()
}

// AuthorFilterPreview is the draft-rule preview on the author settings page.
// Total and the allowed/blocked counts cover every item owned by the author;
// Allowed/Blocked are the newest samples.
type AuthorFilterPreview struct {
	Total        int
	AllowedCount int
	BlockedCount int
	Allowed      []ItemWithFeed
	Blocked      []ItemWithFeed
}

// PreviewAuthorFilters evaluates draft author rules against the author's owned
// items. It reads raw items, not visible_items, so saved rules are not
// double-applied. The blocked sample is the complement of the same group
// predicate the normal list uses.
func (s *ItemStore) PreviewAuthorFilters(userID, authorID int64, tagGroups []TagGroup, feedGroups []FeedGroup, authorGroups []AuthorGroup, limit int) (AuthorFilterPreview, error) {
	if limit <= 0 || limit > 20 {
		limit = 5
	}
	total, err := s.countFilteredFrom(userID, ItemFilter{OwnerAuthorID: authorID}, "items")
	if err != nil {
		return AuthorFilterPreview{}, err
	}
	f := ItemFilter{
		OwnerAuthorID: authorID,
		TagGroups:     tagGroups,
		FeedGroups:    feedGroups,
		AuthorGroups:  authorGroups,
	}
	allowedCount, err := s.countFilteredFrom(userID, f, "items")
	if err != nil {
		return AuthorFilterPreview{}, err
	}
	allowed, _, err := s.listPageTaggedFrom(userID, f, limit, "items")
	if err != nil {
		return AuthorFilterPreview{}, err
	}
	p := AuthorFilterPreview{
		Total:        total,
		AllowedCount: allowedCount,
		BlockedCount: total - allowedCount,
		Allowed:      allowed,
	}
	if p.BlockedCount <= 0 {
		return p, nil
	}
	clause, groupArgs := filterGroupsClause("i.id", tagGroups, feedGroups, authorGroups)
	if clause == "" {
		return p, nil
	}
	var b strings.Builder
	b.WriteString(itemListColumns("items"))
	b.WriteString(" WHERE i.user_id = ? AND EXISTS (SELECT 1 FROM item_feeds oamf JOIN author_feeds oaaf ON oaaf.feed_id = oamf.feed_id WHERE oamf.item_id = i.id AND oaaf.author_id = ?)")
	b.WriteString(" AND NOT (")
	b.WriteString(clause)
	b.WriteString(") ORDER BY COALESCE(i.published_at, i.fetched_at) DESC, i.id DESC LIMIT ?")
	args := []any{userID, authorID}
	args = append(args, groupArgs...)
	args = append(args, limit)
	rows, err := s.db.QueryContext(context.Background(), b.String(), args...)
	if err != nil {
		return AuthorFilterPreview{}, err
	}
	blocked, _, err := scanItemList(rows, limit)
	if err != nil {
		return AuthorFilterPreview{}, err
	}
	if err := s.attachSources(userID, blocked); err != nil {
		return AuthorFilterPreview{}, err
	}
	p.Blocked = blocked
	return p, nil
}

// Enclosure is one media attachment (podcast, video) on an item.
type Enclosure struct {
	URL      string
	Title    string
	MIMEType string
	Size     int64
	Sort     int
	// Kind is the plugin-declared render kind (feedparse.EnclosureKind*); empty
	// means the host infers it from the MIME type/extension.
	Kind string
	// Poster is a video/audio enclosure's thumbnail; empty falls back to the
	// item's ImageURL.
	Poster string
	// CacheKey is the object-storage key of the enclosure's cached bytes when it
	// is an image and host-side image caching is enabled; empty otherwise.
	CacheKey string
	// CacheSize is the byte size of the cached enclosure (0 when not cached).
	CacheSize int64
}

// Enclosures returns an item's media attachments in order.
func (s *ItemStore) Enclosures(itemID int64) ([]Enclosure, error) {
	rows, err := s.q.ListEnclosures(context.Background(), itemID)
	if err != nil {
		return nil, err
	}
	out := make([]Enclosure, 0, len(rows))
	for _, r := range rows {
		out = append(out, Enclosure{
			URL: r.Url, Title: r.Title, MIMEType: r.MimeType.String, Size: r.Size, Sort: int(r.Sort),
			Kind: r.Kind, Poster: r.Poster, CacheKey: r.CacheKey, CacheSize: r.CacheSize,
		})
	}
	return out, nil
}

// RecentTimes returns a feed's most recent item timestamps
// (published_at, falling back to fetched_at), newest first, up to limit.
// Used by the poller to derive a feed's posting cadence and newest item.
func (s *ItemStore) RecentTimes(feedID int64, limit int) ([]string, error) {
	rows, err := s.q.ListRecentItemTimes(context.Background(), sqlcgen.ListRecentItemTimesParams{
		FeedID: feedID,
		Limit:  int64(limit),
	})
	if err != nil {
		return nil, err
	}
	return rows, nil
}

// AuthorRecentTimes returns the newest item times across an author's feeds,
// newest first, up to limit. Used to estimate the author's posting cadence.
func (s *ItemStore) AuthorRecentTimes(userID, authorID int64, limit int) ([]string, error) {
	return s.RecentTimesFilter(userID, ItemFilter{AuthorID: authorID}, limit)
}

// AuthorItemStats aggregates one author's posts across all of their feeds.
type AuthorItemStats struct {
	Total     int    // all-time posts
	Unread    int    // unread posts
	Read      int    // read posts
	Favorites int    // favorited posts
	Recent    int    // posts within the recent window
	FirstAt   string // oldest post time, "" when the author has no posts
	LastAt    string // newest post time, "" when the author has no posts
	Storage   int64  // bytes of cached media across the author's feeds
}

// StatsAuthor returns all-time aggregate stats for an author across all of their
// feeds: total/read/unread/favorite counts, first and last post times, and how
// many posts fall in the last 30 days.
func (s *ItemStore) StatsAuthor(userID, authorID int64) (AuthorItemStats, error) {
	stats, err := s.StatsFilter(userID, ItemFilter{AuthorID: authorID})
	if err != nil {
		return AuthorItemStats{}, err
	}
	storage, _ := s.StorageByAuthor(userID, authorID)
	stats.Storage = storage
	return stats, nil
}

// StatsFilter returns author-style aggregate stats for an arbitrary item scope
// (used by author pages whose views extend the scope beyond owned feeds). The
// storage figure remains the author's own feed media, since view items belong to
// other authors' feeds.
func (s *ItemStore) StatsFilter(userID int64, f ItemFilter) (AuthorItemStats, error) {
	source := f.itemSource()
	var b strings.Builder
	b.WriteString(`SELECT COUNT(i.id),
		COUNT(CASE WHEN i.read = 0 THEN 1 END),
		COUNT(CASE WHEN i.read = 1 THEN 1 END),
		COUNT(CASE WHEN i.favorite = 1 THEN 1 END),
		COUNT(CASE WHEN COALESCE(i.published_at, i.fetched_at) >= ? THEN 1 END),
		CAST(COALESCE(MIN(COALESCE(i.published_at, i.fetched_at)), '') AS TEXT),
		CAST(COALESCE(MAX(COALESCE(i.published_at, i.fetched_at)), '') AS TEXT)
		FROM ` + source + ` i JOIN feeds f ON f.id = i.feed_id WHERE i.user_id = ?`)
	args := []any{db.FormatTime(time.Now().AddDate(0, 0, -30)), userID}
	appendItemFilterPredicates(&b, &args, f)
	var (
		total, unread, read, favorites, recent int
		firstAt, lastAt                        string
	)
	if err := s.db.QueryRowContext(context.Background(), b.String(), args...).Scan(
		&total, &unread, &read, &favorites, &recent, &firstAt, &lastAt,
	); err != nil {
		return AuthorItemStats{}, err
	}
	return AuthorItemStats{
		Total: total, Unread: unread, Read: read, Favorites: favorites, Recent: recent,
		FirstAt: firstAt, LastAt: lastAt,
	}, nil
}

// RecentTimesFilter returns the newest item times in an arbitrary scope, newest
// first. It backs the posting-frequency estimate when an author's scope includes
// saved views.
func (s *ItemStore) RecentTimesFilter(userID int64, f ItemFilter, limit int) ([]string, error) {
	if limit <= 0 {
		limit = 30
	}
	source := f.itemSource()
	var b strings.Builder
	b.WriteString(`SELECT COALESCE(i.published_at, i.fetched_at)
		FROM ` + source + ` i JOIN feeds f ON f.id = i.feed_id WHERE i.user_id = ?`)
	args := []any{userID}
	appendItemFilterPredicates(&b, &args, f)
	b.WriteString(" ORDER BY COALESCE(i.published_at, i.fetched_at) DESC, i.id DESC LIMIT ?")
	args = append(args, limit)
	rows, err := s.db.QueryContext(context.Background(), b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var t string
		if err := rows.Scan(&t); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

// ListCategoriesFilter returns the distinct tags and item counts for an
// arbitrary item scope, most-used first. It backs the filter modal when an
// author's items include view matches from other feeds.
func (s *ItemStore) ListCategoriesFilter(userID int64, f ItemFilter) ([]CategoryCount, error) {
	source := f.itemSource()
	var b strings.Builder
	b.WriteString(`SELECT ic.category, COUNT(DISTINCT ic.item_id)
		FROM item_categories ic WHERE ic.item_id IN (
			SELECT i.id FROM ` + source + ` i JOIN feeds f ON f.id = i.feed_id WHERE i.user_id = ?`)
	args := []any{userID}
	appendItemFilterPredicates(&b, &args, f)
	b.WriteString(`) GROUP BY ic.category ORDER BY COUNT(DISTINCT ic.item_id) DESC, ic.category`)
	rows, err := s.db.QueryContext(context.Background(), b.String(), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []CategoryCount
	for rows.Next() {
		var c CategoryCount
		if err := rows.Scan(&c.Category, &c.Count); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// FeedItemStats aggregates one feed's posts (by item membership).
type FeedItemStats struct {
	Total   int    // all-time posts in the feed
	Unread  int    // unread posts
	Read    int    // read posts
	FirstAt string // oldest post time, "" when the feed has no posts
	LastAt  string // newest post time, "" when the feed has no posts
}

// StatsFeed returns all-time aggregate stats for one feed: total/read/unread
// counts and the first and last post times, for the settings history card.
func (s *ItemStore) StatsFeed(userID, feedID int64) (FeedItemStats, error) {
	r, err := s.q.GetFeedItemStats(context.Background(), sqlcgen.GetFeedItemStatsParams{
		UserID: userID,
		FeedID: feedID,
	})
	if err != nil {
		return FeedItemStats{}, err
	}
	return FeedItemStats{
		Total:   int(r.TotalPosts),
		Unread:  int(r.UnreadPosts),
		Read:    int(r.ReadPosts),
		FirstAt: r.FirstPostAt,
		LastAt:  r.LastPostAt,
	}, nil
}

// ReplaceEnclosures deletes and re-inserts an item's enclosures. A previous
// slot's cache_key is carried forward when the incoming enclosure has none, so
// a re-poll does not drop an already-cached image (which is what keeps a
// cached copy showing after the user turns caching off).
func (s *ItemStore) ReplaceEnclosures(itemID int64, encs []Enclosure) error {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer tx.Rollback()
	q := s.q.WithTx(tx)
	prev := map[int]Enclosure{}
	if old, err := q.ListEnclosures(ctx, itemID); err == nil {
		for _, r := range old {
			prev[int(r.Sort)] = Enclosure{
				URL: r.Url, Title: r.Title, MIMEType: r.MimeType.String, Size: r.Size, Sort: int(r.Sort),
				Kind: r.Kind, Poster: r.Poster, CacheKey: r.CacheKey, CacheSize: r.CacheSize,
			}
		}
	}
	if err := q.DeleteEnclosures(ctx, itemID); err != nil {
		return err
	}
	for i, e := range encs {
		cacheKey := e.CacheKey
		cacheSize := e.CacheSize
		if cacheKey == "" {
			cacheKey = prev[i].CacheKey
			cacheSize = prev[i].CacheSize
		}
		if err := q.InsertEnclosure(ctx, sqlcgen.InsertEnclosureParams{
			ItemID:    itemID,
			Url:       e.URL,
			Title:     e.Title,
			MimeType:  ns(e.MIMEType),
			Size:      e.Size,
			Sort:      int64(i),
			Kind:      e.Kind,
			Poster:    e.Poster,
			CacheKey:  cacheKey,
			CacheSize: cacheSize,
		}); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// SetItemImageCacheKey records (or clears, with "", size 0) the object-storage
// key and byte size of an item's cached primary image. It is deliberately not
// part of the poll snapshot refresh, so a cached copy is never clobbered by a
// fresh remote URL.
func (s *ItemStore) SetItemImageCacheKey(itemID int64, key string, size int64) error {
	return s.q.SetItemImageCacheKey(context.Background(), sqlcgen.SetItemImageCacheKeyParams{
		Key:  ns(key),
		Size: size,
		ID:   itemID,
	})
}

// DeleteSaved hard-deletes a saved page: an item under the user's hidden
// system feed. Regular feed items are never touched (the query's system-feed
// guard). Child rows (enclosures, list memberships, shares) cascade. Returns
// ErrNotFound when the id is not one of the user's saved pages.
func (s *ItemStore) DeleteSaved(userID, itemID int64) error {
	res, err := s.q.DeleteSavedItem(context.Background(), sqlcgen.DeleteSavedItemParams{
		ItemID: itemID,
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

// AllCacheKeys returns every object-storage key referenced by cached item
// media. The storage audit diffs it against the filestore to find orphans.
func (s *ItemStore) AllCacheKeys() ([]string, error) {
	rows, err := s.q.AllCacheKeys(context.Background())
	if err != nil {
		return nil, err
	}
	return nonEmptyStrings(rows), nil
}

// ListUserCacheKeys returns the cached-media keys owned by a user, for purging
// when the account is deleted.
func (s *ItemStore) ListUserCacheKeys(userID int64) ([]string, error) {
	rows, err := s.q.ListUserCacheKeys(context.Background(), userID)
	if err != nil {
		return nil, err
	}
	return nonEmptyStrings(rows), nil
}

// ListFeedCacheKeys returns the cached-media keys of the items a feed deletion
// removes (items owned solely by the feed; re-homed cross-feed items keep
// theirs), for purging those blobs.
func (s *ItemStore) ListFeedCacheKeys(feedID int64) ([]string, error) {
	rows, err := s.q.ListFeedCacheKeys(context.Background(), feedID)
	if err != nil {
		return nil, err
	}
	return nonEmptyStrings(rows), nil
}

// SetItemImageCacheSizeByKey records the byte size of a cached primary image by
// its storage key. Used by the storage backfill.
func (s *ItemStore) SetItemImageCacheSizeByKey(key string, size int64) error {
	return s.q.SetItemImageCacheSizeByKey(context.Background(), sqlcgen.SetItemImageCacheSizeByKeyParams{
		ImageCacheSize: size,
		ImageCacheKey:  ns(key),
	})
}

// SetEnclosureCacheSizeByKey records the byte size of a cached enclosure by its
// storage key. Used by the storage backfill.
func (s *ItemStore) SetEnclosureCacheSizeByKey(key string, size int64) error {
	return s.q.SetEnclosureCacheSizeByKey(context.Background(), sqlcgen.SetEnclosureCacheSizeByKeyParams{
		CacheSize: size,
		CacheKey:  key,
	})
}

// StorageByFeed returns the cached-media bytes a feed lists (by membership).
func (s *ItemStore) StorageByFeed(feedID int64) (int64, error) {
	return s.q.StorageByFeed(context.Background(), feedID)
}

// StorageByAuthor returns the cached-media bytes across all of an author's feeds.
func (s *ItemStore) StorageByAuthor(userID, authorID int64) (int64, error) {
	return s.q.StorageByAuthor(context.Background(), sqlcgen.StorageByAuthorParams{
		UserID:   userID,
		AuthorID: authorID,
	})
}

// FeedStorage is one feed's cached-media footprint.
type FeedStorage struct {
	FeedID int64
	Title  string
	Bytes  int64
}

// ListFeedStorage returns a user's feeds that hold cached media, largest first.
func (s *ItemStore) ListFeedStorage(userID int64, limit int) ([]FeedStorage, error) {
	rows, err := s.q.ListFeedStorage(context.Background(), sqlcgen.ListFeedStorageParams{
		UserID: userID,
		Limit:  int64(limit),
	})
	if err != nil {
		return nil, err
	}
	out := make([]FeedStorage, 0, len(rows))
	for _, r := range rows {
		out = append(out, FeedStorage{FeedID: r.FeedID, Title: r.Title, Bytes: r.Bytes})
	}
	return out, nil
}

// nonEmptyStrings drops NULL/empty entries from a nullable-string column.
func nonEmptyStrings(rows []sql.NullString) []string {
	out := make([]string, 0, len(rows))
	for _, r := range rows {
		if r.Valid && r.String != "" {
			out = append(out, r.String)
		}
	}
	return out
}

// CategoryCount is one tag and how many items in a scope carry it.
type CategoryCount struct {
	Category string
	Count    int
}

// syncItemCategories replaces itemID's tag rows with cats (normalized through
// the same newline codec as items.categories), inside the caller's transaction.
func syncItemCategories(ctx context.Context, q *sqlcgen.Queries, itemID int64, cats []string) error {
	if err := q.DeleteItemCategories(ctx, itemID); err != nil {
		return err
	}
	return insertItemCategories(ctx, q, itemID, cats)
}

// insertItemCategories adds an item's normalized tags without clearing existing
// rows, for a newly inserted item that cannot have any yet.
func insertItemCategories(ctx context.Context, q *sqlcgen.Queries, itemID int64, cats []string) error {
	for _, c := range splitCategories(joinCategories(cats)) {
		if err := q.AddItemCategory(ctx, sqlcgen.AddItemCategoryParams{ItemID: itemID, Category: c}); err != nil {
			return err
		}
	}
	return nil
}

// ListCategories returns the distinct tags in a scope with their item counts,
// most-used first. It dispatches on the same FeedID/AuthorID/CollectionID
// fields as ListPage; all zero returns the user's tags across every feed.
func (s *ItemStore) ListCategories(userID int64, f ItemFilter) ([]CategoryCount, error) {
	ctx := context.Background()
	switch {
	case f.FeedID != 0:
		rows, err := s.q.ListCategoriesForFeed(ctx, sqlcgen.ListCategoriesForFeedParams{FeedID: f.FeedID, UserID: userID})
		if err != nil {
			return nil, err
		}
		return categoryCounts(len(rows), func(i int) (string, int64) { return rows[i].Category, rows[i].ItemCount }), nil
	case f.AuthorID != 0:
		return s.ListCategoriesFilter(userID, f)
	case f.CollectionID != 0:
		rows, err := s.q.ListCategoriesForCollection(ctx, sqlcgen.ListCategoriesForCollectionParams{CollectionID: f.CollectionID, UserID: userID})
		if err != nil {
			return nil, err
		}
		return categoryCounts(len(rows), func(i int) (string, int64) { return rows[i].Category, rows[i].ItemCount }), nil
	default:
		// No scope means every feed, the shape a saved view with all-feeds scope
		// uses. ListUserCategories is the same read as the global tag picker.
		return s.ListUserCategories(userID, false)
	}
}

// ListUserCategories returns the user's distinct tags with their item counts
// across every feed, most-used first. unreadOnly restricts the counts to unread
// items, which is what the global /unread filter offers. It reads visible_items
// so an author block rule also hides that author's tags from the picker.
func (s *ItemStore) ListUserCategories(userID int64, unreadOnly bool) ([]CategoryCount, error) {
	rows, err := s.q.ListCategoriesForUser(context.Background(), sqlcgen.ListCategoriesForUserParams{
		UserID: userID,
		Unread: boolInt(unreadOnly),
	})
	if err != nil {
		return nil, err
	}
	return categoryCounts(len(rows), func(i int) (string, int64) { return rows[i].Category, rows[i].ItemCount }), nil
}

// categoryCounts maps sqlc rows to CategoryCount via the caller's accessors.
func categoryCounts(n int, at func(i int) (string, int64)) []CategoryCount {
	out := make([]CategoryCount, 0, n)
	for i := 0; i < n; i++ {
		c, count := at(i)
		out = append(out, CategoryCount{Category: c, Count: int(count)})
	}
	return out
}

// BackfillItemCategories populates item_categories for items stored before
// schemaV48, deriving the rows from the denormalized items.categories column
// (SQLite cannot split it). Idempotent: items that already have tag rows are
// skipped, so it is a cheap no-op after the first run. Returns how many items
// were populated.
func (s *ItemStore) BackfillItemCategories() (int, error) {
	rows, err := s.q.ListItemsWithCategories(context.Background())
	if err != nil {
		return 0, err
	}
	if len(rows) == 0 {
		return 0, nil
	}
	tx, err := s.db.Begin()
	if err != nil {
		return 0, fmt.Errorf("begin category backfill: %w", err)
	}
	defer tx.Rollback()
	ctx := context.Background()
	q := s.q.WithTx(tx)
	n := 0
	for _, r := range rows {
		cats := splitCategories(r.Categories)
		if len(cats) == 0 {
			continue
		}
		if err := syncItemCategories(ctx, q, r.ID, cats); err != nil {
			return n, fmt.Errorf("backfill item %d categories: %w", r.ID, err)
		}
		n++
	}
	if err := tx.Commit(); err != nil {
		return n, err
	}
	return n, nil
}

// OneWithFeed returns a single item joined with its feed and author.
func (s *ItemStore) OneWithFeed(userID, itemID int64) (ItemWithFeed, error) {
	it, err := s.q.GetItemWithFeed(context.Background(), sqlcgen.GetItemWithFeedParams{ID: itemID, UserID: userID})
	if errors.Is(err, sql.ErrNoRows) {
		return ItemWithFeed{}, ErrNotFound
	}
	if err != nil {
		return ItemWithFeed{}, err
	}
	slice := []ItemWithFeed{toItemWithFeed(it.ID, it.FeedID, it.Guid, it.Title, it.Link, it.Summary, it.Categories,
		it.ImageUrl, it.ImageCacheKey, it.DurationSec, it.PublishedAt, it.FetchedAt, it.Read, it.Favorite, it.Bookmark, it.ReadAt,
		it.FeedTitle, it.FeedUrl, it.FeedHomeUrl, it.FeedIsSystem, it.AuthorID, it.AuthorName)}
	slice[0].Content = it.Content
	if err := s.attachSources(userID, slice); err != nil {
		return ItemWithFeed{}, err
	}
	return slice[0], nil
}

// OneWithFeedAny returns a single item regardless of user. Used by the public
// share page, which serves an item identified only by its share token.
func (s *ItemStore) OneWithFeedAny(itemID int64) (ItemWithFeed, error) {
	it, err := s.q.GetItemWithFeedAny(context.Background(), itemID)
	if errors.Is(err, sql.ErrNoRows) {
		return ItemWithFeed{}, ErrNotFound
	}
	if err != nil {
		return ItemWithFeed{}, err
	}
	itw := toItemWithFeed(it.ID, it.FeedID, it.Guid, it.Title, it.Link, it.Summary, it.Categories,
		it.ImageUrl, it.ImageCacheKey, it.DurationSec, it.PublishedAt, it.FetchedAt, it.Read, it.Favorite, it.Bookmark, it.ReadAt,
		it.FeedTitle, it.FeedUrl, it.FeedHomeUrl, it.FeedIsSystem, it.AuthorID, it.AuthorName)
	itw.Content = it.Content
	return itw, nil
}

// attachSources populates each item's Sources from its item_feeds memberships
// other than the owner feed, in one query for the whole page, and resolves its
// category tokens against userID's subscribed feeds. This is the persisted
// cross-feed membership set, replacing the old title-based view-time collapse
// for items stored once. userID 0 (a public page) skips the token resolution.
func (s *ItemStore) attachSources(userID int64, items []ItemWithFeed) error {
	return attachSources(s.q, userID, s.policy, s.decorator, items)
}

// attachSources is the query-layer implementation, shared by ItemStore and
// ListStore (which has no ItemStore handle of its own).
func attachSources(q *sqlcgen.Queries, userID int64, policy URLPolicy, decorator ItemDecorator, items []ItemWithFeed) error {
	if len(items) == 0 {
		return nil
	}
	ids := make([]int64, 0, len(items))
	for i := range items {
		ids = append(ids, items[i].ID)
	}
	rows, err := q.ListItemSourcesForItems(context.Background(), ids)
	if err != nil {
		return err
	}
	byID := make(map[int64]int, len(items))
	for i := range items {
		byID[items[i].ID] = i
	}
	for _, r := range rows {
		idx, ok := byID[r.ItemID]
		if !ok {
			continue
		}
		// cross_key rides along on every membership row for the item; capture it
		// once (the dedup guard needs it without a per-item query).
		if items[idx].CrossKey == "" {
			items[idx].CrossKey = r.CrossKey
		}
		if r.FeedID == items[idx].FeedID {
			continue
		}
		items[idx].Sources = append(items[idx].Sources, ItemSource{
			FeedID:     r.FeedID,
			FeedTitle:  r.FeedTitle,
			AuthorID:   r.AuthorID.Int64,
			AuthorName: r.AuthorName.String,
		})
	}
	// A claiming author wins the card's source line over the feed's earliest
	// member author. A page-scoped read (an author page) overrides this again
	// with the page author.
	claims, err := q.ListClaimAuthorsForItems(context.Background(), ids)
	if err != nil {
		return err
	}
	claimed := make(map[int64]bool, len(claims))
	for _, r := range claims {
		idx, ok := byID[r.ItemID]
		if !ok || claimed[r.ItemID] {
			continue
		}
		claimed[r.ItemID] = true
		items[idx].AuthorID = r.AuthorID
		items[idx].AuthorName = r.AuthorName
	}
	if err := decorate(q, userID, policy, decorator, items); err != nil {
		return err
	}
	return nil
}

// decorate runs the injected item decorator over a page of items and resolves
// its raw attribution tokens against the user's subscribed feeds. A token is
// matched to a feed by the URL policy's FeedToken (site rules owned by the
// plugin), not by the item's memberships, so a post seen through one feed links
// its other subjects internally even before those feeds have polled it.
func decorate(q *sqlcgen.Queries, userID int64, policy URLPolicy, decorator ItemDecorator, items []ItemWithFeed) error {
	if decorator == nil {
		return nil
	}
	raw, err := decorator.Decorate(items)
	if err != nil {
		return err
	}
	if len(raw) == 0 {
		return nil
	}
	// Resolve tokens to subscribed feeds only when there are any and the page is
	// user-scoped (a public page has no subscriptions to resolve against).
	byToken := map[string]TokenTarget{}
	if userID != 0 && policy != nil && anyTokens(raw) {
		feeds, err := q.ListUserFeeds(context.Background(), userID)
		if err != nil {
			return err
		}
		for _, f := range feeds {
			tok := tagnorm.Normalize(policy.FeedToken(f.FeedUrl))
			if tok == "" {
				continue
			}
			if _, ok := byToken[tok]; !ok {
				byToken[tok] = TokenTarget{FeedID: f.FeedID, AuthorID: f.AuthorID}
			}
		}
	}
	byID := make(map[int64]int, len(items))
	for i := range items {
		byID[items[i].ID] = i
	}
	for id, d := range raw {
		i, ok := byID[id]
		if !ok {
			continue
		}
		items[i].Kind = d.Kind
		items[i].ThumbURL = d.ThumbURL
		items[i].DedupeKey = d.DedupeKey
		items[i].Attribution = resolveAttribution(d.Attribution, byToken)
	}
	return nil
}

// TokenTarget is a subscribed feed a token resolved to.
type TokenTarget struct {
	FeedID   int64
	AuthorID int64 // 0 when the subscribed feed has no author
}

// resolveAttribution turns a decoration's raw parts into final parts: a token
// that resolves to a subscribed feed links internally (its author page, else
// its feed page), otherwise the part's external URL is used, and a part with
// neither is plain text.
func resolveAttribution(parts []RawAttributionPart, byToken map[string]TokenTarget) []AttributionPart {
	out := make([]AttributionPart, 0, len(parts))
	for _, p := range parts {
		ap := AttributionPart{Text: p.Text}
		if p.Token != "" {
			if t, ok := byToken[tagnorm.Normalize(p.Token)]; ok {
				if t.AuthorID != 0 {
					ap.URL = "/authors/" + strconv.FormatInt(t.AuthorID, 10)
				} else {
					ap.URL = "/feeds/" + strconv.FormatInt(t.FeedID, 10)
				}
				out = append(out, ap)
				continue
			}
		}
		if p.URL != "" {
			ap.URL = p.URL
			ap.External = true
		}
		out = append(out, ap)
	}
	return out
}

// anyTokens reports whether any decoration carries an unresolvable-needing token.
func anyTokens(raw map[int64]RawDecoration) bool {
	for _, d := range raw {
		for _, p := range d.Attribution {
			if p.Token != "" {
				return true
			}
		}
	}
	return false
}

// SetContent stores a plugin-enriched body on an item, scoped to its owner. It
// is written once (the poll snapshot refresh never touches items.content), so an
// enriched body survives re-polling.
func (s *ItemStore) SetContent(userID, itemID int64, content string) error {
	return s.q.SetItemContent(context.Background(), sqlcgen.SetItemContentParams{
		Content: sanitize.HTML(content),
		ID:      itemID,
		UserID:  userID,
	})
}

// Content returns an item's enriched body, or "" when it has not been enriched.
// Used to skip re-enriching an item the plugin already resolved.
func (s *ItemStore) Content(itemID int64) (string, error) {
	return s.q.GetItemContent(context.Background(), itemID)
}

// SetRead marks an item read/unread, verifying it belongs to the user. When an
// item is marked read its read_at timestamp is recorded; unread clears it.
func (s *ItemStore) SetRead(userID, itemID int64, read bool) error {
	var readAt sql.NullString
	if read {
		readAt = ns(db.Now())
	}
	res, err := s.q.SetItemRead(context.Background(), sqlcgen.SetItemReadParams{
		Read:   read,
		ReadAt: readAt,
		ID:     itemID,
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

// MarkNewerRead marks every unread item in the same feed page as itemID that is
// newer by item time (published, else fetched) as read. feedID is the page's
// feed; 0 falls back to the item's owner feed.
func (s *ItemStore) MarkNewerRead(userID, feedID, itemID int64) error {
	return s.q.MarkItemsNewerRead(context.Background(), sqlcgen.MarkItemsNewerReadParams{
		ReadAt: ns(db.Now()),
		FeedID: feedID,
		ItemID: itemID,
		UserID: userID,
	})
}

// MarkOlderRead marks every unread item in the same feed page as itemID that is
// older by item time (published, else fetched) as read. feedID is the page's
// feed; 0 falls back to the item's owner feed.
func (s *ItemStore) MarkOlderRead(userID, feedID, itemID int64) error {
	return s.q.MarkItemsOlderRead(context.Background(), sqlcgen.MarkItemsOlderReadParams{
		ReadAt: ns(db.Now()),
		FeedID: feedID,
		ItemID: itemID,
		UserID: userID,
	})
}

// MarkAuthorNewerRead marks every unread item newer than itemID across all
// feeds owned by the item's author as read. Used on an author page, where the
// bulk action spans the author's whole feed set.
func (s *ItemStore) MarkAuthorNewerRead(userID, authorID, itemID int64) error {
	return s.markAuthorRangeRead(userID, authorID, itemID, true)
}

// MarkAuthorOlderRead marks every unread item older than itemID across the
// author's displayed slice as read.
func (s *ItemStore) MarkAuthorOlderRead(userID, authorID, itemID int64) error {
	return s.markAuthorRangeRead(userID, authorID, itemID, false)
}

// markAuthorRangeRead applies the author's full scope (member feeds, views and
// the aggregator claim subtraction) to a newer/older bulk mark, so an
// aggregator's range action never touches a claimed item.
func (s *ItemStore) markAuthorRangeRead(userID, authorID, itemID int64, newer bool) error {
	ctx := context.Background()
	var itemTime string
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(published_at, fetched_at) FROM items WHERE id = ? AND user_id = ?`,
		itemID, userID).Scan(&itemTime); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	}
	var tz string
	if err := s.db.QueryRowContext(ctx,
		`SELECT COALESCE(timezone, '') FROM users WHERE id = ?`, userID).Scan(&tz); err != nil {
		return err
	}
	var aggregator bool
	if err := s.db.QueryRowContext(ctx,
		`SELECT is_aggregator FROM authors WHERE id = ? AND user_id = ?`, authorID, userID).Scan(&aggregator); err != nil {
		if err == sql.ErrNoRows {
			return ErrNotFound
		}
		return err
	}
	var views []ViewFilter
	if s.views != nil {
		var err error
		views, err = s.views.FiltersForAuthor(userID, authorID, tz)
		if err != nil {
			return err
		}
	}
	scope, scopeArgs := authorScopeClauseWith("i.id", "COALESCE(i.published_at, i.fetched_at)", authorID, views, aggregator)
	if scope == "" {
		return nil
	}
	op := ">"
	if !newer {
		op = "<"
	}
	q := `UPDATE items SET read = 1, read_at = ?
		WHERE read = 0 AND items.user_id = ?
		  AND items.id IN (
			SELECT i.id FROM items i JOIN feeds f ON f.id = i.feed_id
			WHERE i.user_id = ? AND f.is_system = 0
			  AND (` + scope + `)
			  AND (COALESCE(i.published_at, i.fetched_at), i.id) ` + op + ` (?, ?)
		  )`
	args := []any{ns(db.Now()), userID, userID}
	args = append(args, scopeArgs...)
	args = append(args, itemTime, itemID)
	_, err := s.db.ExecContext(ctx, q, args...)
	return err
}

// SetFavorite marks an item as a favorite or not, verifying it belongs to the user.
func (s *ItemStore) SetFavorite(userID, itemID int64, fav bool) error {
	// Removing a protection restarts the delete sweep's grace clock. Setting it
	// while the item is still listed is harmless: the delete query excludes
	// protected items, and the final removal stamps the clock again.
	var unprotected sql.NullString
	if !fav {
		unprotected = ns(db.Now())
	}
	res, err := s.q.SetItemFavorite(context.Background(), sqlcgen.SetItemFavoriteParams{
		Favorite:      fav,
		UnprotectedAt: unprotected,
		ID:            itemID,
		UserID:        userID,
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// SetBookmark marks an item as bookmarked (save-for-later) or not, verifying it
// belongs to the user.
func (s *ItemStore) SetBookmark(userID, itemID int64, bookmark bool) error {
	var unprotected sql.NullString
	if !bookmark {
		unprotected = ns(db.Now())
	}
	res, err := s.q.SetItemBookmark(context.Background(), sqlcgen.SetItemBookmarkParams{
		Bookmark:      bookmark,
		UnprotectedAt: unprotected,
		ID:            itemID,
		UserID:        userID,
	})
	if err != nil {
		return err
	}
	if n, _ := res.RowsAffected(); n == 0 {
		return ErrNotFound
	}
	return nil
}

// MarkAllRead marks every item read for a user; pass feedID 0 for all feeds.
func (s *ItemStore) MarkAllRead(userID, feedID int64) error {
	return s.q.MarkAllItemsRead(context.Background(), sqlcgen.MarkAllItemsReadParams{
		ReadAt: ns(db.Now()),
		UserID: userID,
		FeedID: feedID,
	})
}

// MarkReadIDs marks the given items read for a user, ignoring ids that are not
// the user's. Only unread rows are touched, so an already-read item's read_at
// (which orders the history list) is never re-stamped. It backs the list's
// "mark page as read" action, where the client sends the rows it has loaded.
func (s *ItemStore) MarkReadIDs(userID int64, ids []int64) error {
	if userID == 0 || len(ids) == 0 {
		return nil
	}
	// A loaded list can hold several appended pages, so chunk the IN list to
	// stay well inside SQLite's bound-variable limit.
	const chunk = 400
	for start := 0; start < len(ids); start += chunk {
		end := min(start+chunk, len(ids))
		placeholders := strings.TrimSuffix(strings.Repeat("?,", end-start), ",")
		q := `UPDATE items SET read = 1, read_at = ? WHERE user_id = ? AND read = 0 AND id IN (` + placeholders + `)`
		args := make([]any, 0, end-start+2)
		args = append(args, ns(db.Now()), userID)
		for _, id := range ids[start:end] {
			args = append(args, id)
		}
		if _, err := s.db.ExecContext(context.Background(), q, args...); err != nil {
			return err
		}
	}
	return nil
}

// MarkAllReadFiltered marks every unread item matching f read: the feed/author/
// collection scope is matched by item membership, and each tag is an extra AND
// predicate over item_categories. Only unread rows are touched, so an already-
// read item's read_at (which orders the history list) is never re-stamped. It
// returns how many rows were marked.
func (s *ItemStore) MarkAllReadFiltered(userID int64, f ItemFilter) (int64, error) {
	q, args := unreadFilteredQuery(userID, f, true)
	res, err := s.db.ExecContext(context.Background(), q, args...)
	if err != nil {
		return 0, err
	}
	return res.RowsAffected()
}

// CountUnreadFiltered counts unread items matching f (same predicates as
// MarkAllReadFiltered).
func (s *ItemStore) CountUnreadFiltered(userID int64, f ItemFilter) (int, error) {
	q, args := unreadFilteredQuery(userID, f, false)
	var n int
	if err := s.db.QueryRowContext(context.Background(), q, args...).Scan(&n); err != nil {
		return 0, err
	}
	return n, nil
}

// unreadFilteredQuery builds the scoped "unread items matching f" statement. When
// mark is true it is the UPDATE that marks them read; otherwise it is the COUNT.
// It delegates the scope to the shared item predicate builder, so feeds, author
// views, tags, groups and time windows all mean the same thing here as in the
// list and count paths.
func unreadFilteredQuery(userID int64, f ItemFilter, mark bool) (string, []any) {
	source := f.itemSource()
	var b strings.Builder
	var args []any
	if mark {
		b.WriteString(`UPDATE items SET read = 1, read_at = ? WHERE user_id = ? AND read = 0
		AND items.id IN (SELECT i.id FROM ` + source + ` i JOIN feeds f ON f.id = i.feed_id WHERE i.user_id = ?`)
		args = append(args, ns(db.Now()), userID, userID)
	} else {
		b.WriteString(`SELECT COUNT(*) FROM items WHERE user_id = ? AND read = 0
		AND items.id IN (SELECT i.id FROM ` + source + ` i JOIN feeds f ON f.id = i.feed_id WHERE i.user_id = ?`)
		args = append(args, userID, userID)
	}
	appendItemFilterPredicates(&b, &args, f)
	b.WriteString(")")
	return b.String(), args
}

// timeGroupsClause joins a set of time windows into one predicate with no
// leading AND. It is shared by the normal list path and saved-view branches.
func timeGroupsClause(expr string, groups []TimeGroup) (string, []any) {
	var clauses []string
	var args []any
	for _, g := range groups {
		var terms []string
		if g.After != "" {
			terms = append(terms, expr+" >= ?")
			args = append(args, g.After)
		}
		if g.Before != "" {
			terms = append(terms, expr+" <= ?")
			args = append(args, g.Before)
		}
		if len(terms) == 0 {
			continue
		}
		clause := "(" + strings.Join(terms, " AND ") + ")"
		if g.Exclude {
			clause = "NOT " + clause
		}
		clauses = append(clauses, clause)
	}
	return strings.Join(clauses, " AND "), args
}

// appendTimeGroups adds the time-window predicates to b. It is shared by the
// dynamic list/count query and the mark-all statement, so both evaluate the
// same windows; expr is the item time expression the caller's aliases allow.
func appendTimeGroups(b *strings.Builder, args *[]any, expr string, groups []TimeGroup) {
	clause, timeArgs := timeGroupsClause(expr, groups)
	if clause == "" {
		return
	}
	b.WriteString(" AND ")
	b.WriteString(clause)
	*args = append(*args, timeArgs...)
}

// filterGroupsClause builds the combined predicate for tag/feed/author groups,
// with no leading AND. It is shared by the normal list path and the author-filter
// preview, so both evaluate groups identically.
func filterGroupsClause(itemID string, tagGroups []TagGroup, feedGroups []FeedGroup, authorGroups []AuthorGroup) (string, []any) {
	var (
		clauses []string
		args    []any
	)
	for _, g := range tagGroups {
		terms := make([]string, 0, len(g.Tags))
		for _, tag := range g.Tags {
			terms = append(terms, "EXISTS (SELECT 1 FROM item_categories ic WHERE ic.item_id = "+itemID+" AND ic.category = ?)")
			args = append(args, tagnorm.Normalize(tag))
		}
		if clause := groupClause(terms, g.All, g.Exclude); clause != "" {
			clauses = append(clauses, clause)
		}
	}
	for _, g := range feedGroups {
		terms := make([]string, 0, len(g.FeedIDs))
		for _, feedID := range g.FeedIDs {
			terms = append(terms, "EXISTS (SELECT 1 FROM item_feeds mfg WHERE mfg.item_id = "+itemID+" AND mfg.feed_id = ?)")
			args = append(args, feedID)
		}
		if clause := groupClause(terms, g.All, g.Exclude); clause != "" {
			clauses = append(clauses, clause)
		}
	}
	for _, g := range authorGroups {
		terms := make([]string, 0, len(g.AuthorIDs))
		for _, authorID := range g.AuthorIDs {
			terms = append(terms, "EXISTS (SELECT 1 FROM item_feeds mfa JOIN author_feeds afa ON afa.feed_id = mfa.feed_id WHERE mfa.item_id = "+itemID+" AND afa.author_id = ?)")
			args = append(args, authorID)
		}
		if clause := groupClause(terms, false, g.Exclude); clause != "" {
			clauses = append(clauses, clause)
		}
	}
	return strings.Join(clauses, " AND "), args
}

// groupClause joins a group's terms with AND/OR and negates the whole predicate
// for a hide group.
func groupClause(terms []string, all, exclude bool) string {
	if len(terms) == 0 {
		return ""
	}
	joiner := " OR "
	if all {
		joiner = " AND "
	}
	inner := strings.Join(terms, joiner)
	if exclude {
		return "NOT (" + inner + ")"
	}
	return "(" + inner + ")"
}

// appendFilterGroups adds the combined tag/feed/author group predicate to b.
func appendFilterGroups(b *strings.Builder, args *[]any, itemID string, tagGroups []TagGroup, feedGroups []FeedGroup, authorGroups []AuthorGroup) {
	clause, groupArgs := filterGroupsClause(itemID, tagGroups, feedGroups, authorGroups)
	if clause == "" {
		return
	}
	b.WriteString(" AND ")
	b.WriteString(clause)
	*args = append(*args, groupArgs...)
}

// MarkAuthorRead marks every item read across an author's member feeds.
func (s *ItemStore) MarkAuthorRead(userID, authorID int64) error {
	_, err := s.MarkAllReadFiltered(userID, ItemFilter{AuthorID: authorID})
	return err
}

// MarkAutoRead applies the auto-read retention policy across a user's feeds.
// Each item is governed by its owner author's override when set, otherwise by
// the account's auto-read window. An effective window of 0 (off) excludes that
// author. It returns how many items were marked read.
func (s *ItemStore) MarkAutoRead(userID int64) (int64, error) {
	return s.markAutoRead(userID, 0)
}

// MarkAutoReadForAuthor applies the same policy to one author's feeds only. It
// is the immediate sweep after an author's auto-read setting changes.
func (s *ItemStore) MarkAutoReadForAuthor(userID, authorID int64) (int64, error) {
	return s.markAutoRead(userID, authorID)
}

func (s *ItemStore) markAutoRead(userID, authorID int64) (int64, error) {
	ctx := context.Background()
	rows, err := s.db.QueryContext(ctx, `
		SELECT a.id, COALESCE(a.auto_read_after_days, u.auto_read_after_days), a.is_aggregator
		FROM authors a
		JOIN users u ON u.id = a.user_id
		WHERE a.user_id = ? AND a.is_system = 0
		  AND COALESCE(a.auto_read_after_days, u.auto_read_after_days) > 0
		  AND (? = 0 OR a.id = ?)
		ORDER BY a.id`, userID, authorID, authorID)
	if err != nil {
		return 0, err
	}
	type target struct {
		id         int64
		days       int
		aggregator bool
	}
	var targets []target
	for rows.Next() {
		var t target
		var days int64
		if err := rows.Scan(&t.id, &days, &t.aggregator); err != nil {
			rows.Close()
			return 0, err
		}
		t.days = int(days)
		targets = append(targets, t)
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return 0, err
	}
	rows.Close()

	var total int64
	for _, t := range targets {
		n, err := s.markAutoReadAuthor(userID, t.id, t.days, t.aggregator)
		if err != nil {
			return total, err
		}
		total += n
	}
	// The library residual (feeds no author selected) follows the account
	// window. It is skipped for a single-author immediate sweep.
	if authorID == 0 {
		n, err := s.markAutoReadResidual(userID)
		if err != nil {
			return total, err
		}
		total += n
	}
	return total, nil
}

// markAutoReadAuthor sweeps one author's displayed slice: its member feeds with
// the author's rules applied, plus (for a claiming author) its claimed items.
// An aggregator additionally excludes every claimed item, matching its page.
func (s *ItemStore) markAutoReadAuthor(userID, authorID int64, days int, aggregator bool) (int64, error) {
	// Use the same scope builder as the author page, so views and the
	// aggregator claim subtraction behave identically.
	var tz string
	if err := s.db.QueryRowContext(context.Background(),
		`SELECT COALESCE(timezone, '') FROM users WHERE id = ?`, userID).Scan(&tz); err != nil {
		return 0, err
	}
	var views []ViewFilter
	if s.views != nil {
		var err error
		views, err = s.views.FiltersForAuthor(userID, authorID, tz)
		if err != nil {
			return 0, err
		}
	}
	scope, scopeArgs := authorScopeClauseWith("i.id", "COALESCE(i.published_at, i.fetched_at)", authorID, views, aggregator)
	if scope == "" {
		return 0, nil
	}
	q := `UPDATE items SET read = 1, read_at = ?
		WHERE read = 0 AND items.user_id = ?
		  AND items.id IN (
			SELECT i.id FROM items i JOIN feeds f ON f.id = i.feed_id
			WHERE i.user_id = ? AND f.is_system = 0
			  AND (` + scope + `)
			  AND COALESCE(i.published_at, i.fetched_at) < datetime(?, ?)
		  )`
	args := []any{ns(db.Now()), userID, userID}
	args = append(args, scopeArgs...)
	args = append(args, db.FormatTime(time.Now()), fmt.Sprintf("-%d days", days))
	res, err := s.db.ExecContext(context.Background(), q, args...)
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// markAutoReadResidual sweeps items on feeds no author selected, using the
// account window. It never touches a member feed, so an author with auto-read
// off is protected by the absence of an author sweep.
func (s *ItemStore) markAutoReadResidual(userID int64) (int64, error) {
	var days int
	if err := s.db.QueryRowContext(context.Background(),
		`SELECT auto_read_after_days FROM users WHERE id = ?`, userID).Scan(&days); err != nil {
		return 0, err
	}
	if days <= 0 {
		return 0, nil
	}
	res, err := s.db.ExecContext(context.Background(), `
		UPDATE items SET read = 1, read_at = ?
		WHERE read = 0 AND items.user_id = ?
		  AND items.feed_id IN (
			SELECT f.id FROM feeds f
			WHERE f.user_id = ? AND f.is_system = 0
			  AND NOT EXISTS (SELECT 1 FROM author_feeds af WHERE af.feed_id = f.id)
		  )
		  AND COALESCE(items.published_at, items.fetched_at) < datetime(?, ?)`,
		ns(db.Now()), userID, userID, db.FormatTime(time.Now()), fmt.Sprintf("-%d days", days))
	if err != nil {
		return 0, err
	}
	n, _ := res.RowsAffected()
	return n, nil
}

// deleteOldReadBatchSize bounds one retention transaction so a large backlog
// does not hold SQLite's write lock for long.
const deleteOldReadBatchSize = 500

// oldReadSelect selects one batch of items eligible for the delete sweep. The
// clock is read_at, not item time, so an item marked read now gets the full
// window. A legacy read row with a NULL read_at is never deleted.
// unprotected_at restarts the window when the item left its last list,
// favorite or bookmark; NULL means it was never protected.
const oldReadSelect = `
WITH eligible AS (
  SELECT items.id, items.image_cache_key, items.read_at, items.unprotected_at,
    COALESCE(
      (SELECT MAX(d) FROM (
         SELECT COALESCE(a.auto_delete_after_days, u.auto_delete_after_days) AS d
           FROM item_feeds mf
           JOIN author_feeds af ON af.feed_id = mf.feed_id
           JOIN authors a ON a.id = af.author_id
          WHERE mf.item_id = items.id
         UNION ALL
         SELECT COALESCE(a.auto_delete_after_days, u.auto_delete_after_days) AS d
           FROM item_claims ic
           JOIN authors a ON a.id = ic.author_id
          WHERE ic.item_id = items.id
       )),
      u.auto_delete_after_days) AS days,
    EXISTS (
      SELECT 1 FROM (
         SELECT COALESCE(a.auto_delete_after_days, u.auto_delete_after_days) AS d
           FROM item_feeds mf
           JOIN author_feeds af ON af.feed_id = mf.feed_id
           JOIN authors a ON a.id = af.author_id
          WHERE mf.item_id = items.id
         UNION ALL
         SELECT COALESCE(a.auto_delete_after_days, u.auto_delete_after_days) AS d
           FROM item_claims ic
           JOIN authors a ON a.id = ic.author_id
          WHERE ic.item_id = items.id
      ) WHERE d = 0) AS blocked
  FROM items
  JOIN users u ON u.id = items.user_id
  WHERE items.user_id = ?
    AND items.read = 1
    AND items.read_at IS NOT NULL
    AND items.favorite = 0
    AND items.bookmark = 0
    AND items.feed_id NOT IN (SELECT id FROM feeds WHERE is_system = 1)
    AND (? = 0 OR EXISTS (
      SELECT 1 FROM item_feeds mf
      JOIN author_feeds af ON af.feed_id = mf.feed_id
      WHERE mf.item_id = items.id AND af.author_id = ?))
    AND NOT EXISTS (SELECT 1 FROM list_items li WHERE li.item_id = items.id)
)
SELECT id, image_cache_key FROM eligible
WHERE days > 0
  AND NOT blocked
  AND read_at < datetime(?, printf('-%d days', days))
  AND (unprotected_at IS NULL OR unprotected_at < datetime(?, printf('-%d days', days)))
ORDER BY id
LIMIT ?`

// DeleteOldReadItems removes a user's eligible old read items and returns the
// deleted count plus the cached-media keys to purge. It runs in bounded
// batches to keep SQLite responsive.
func (s *ItemStore) DeleteOldReadItems(userID int64) (int64, []string, error) {
	return s.deleteOldReadItems(userID, 0)
}

// DeleteOldReadItemsForAuthor applies the same sweep to one author's feeds. It
// is the immediate pass after an author's delete window changes.
func (s *ItemStore) DeleteOldReadItemsForAuthor(userID, authorID int64) (int64, []string, error) {
	return s.deleteOldReadItems(userID, authorID)
}

func (s *ItemStore) deleteOldReadItems(userID, authorID int64) (int64, []string, error) {
	var total int64
	var keys []string
	for {
		n, batchKeys, err := s.deleteOldReadBatch(userID, authorID)
		if err != nil {
			return total, keys, err
		}
		total += n
		keys = append(keys, batchKeys...)
		if n < deleteOldReadBatchSize {
			return total, keys, nil
		}
	}
}

// deleteOldReadBatch selects and removes one batch in a single write
// transaction, so the eligibility check cannot race a concurrent favorite or
// list add. The DELETE cascades item_feeds, item_enclosures, item_categories,
// list_items and shared_items.
func (s *ItemStore) deleteOldReadBatch(userID, authorID int64) (int64, []string, error) {
	ctx := context.Background()
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, nil, fmt.Errorf("begin delete old items: %w", err)
	}
	defer tx.Rollback()

	now := db.Now()
	rows, err := tx.QueryContext(ctx, oldReadSelect,
		userID, authorID, authorID, now, now, deleteOldReadBatchSize)
	if err != nil {
		return 0, nil, fmt.Errorf("select old items: %w", err)
	}
	ids := make([]int64, 0, deleteOldReadBatchSize)
	var keys []string
	for rows.Next() {
		var id int64
		var imageKey sql.NullString
		if err := rows.Scan(&id, &imageKey); err != nil {
			rows.Close()
			return 0, nil, err
		}
		ids = append(ids, id)
		if imageKey.Valid && imageKey.String != "" {
			keys = append(keys, imageKey.String)
		}
	}
	if err := rows.Close(); err != nil {
		return 0, nil, err
	}
	if err := rows.Err(); err != nil {
		return 0, nil, err
	}
	if len(ids) == 0 {
		return 0, nil, tx.Commit()
	}

	encKeys, err := enclosureCacheKeys(ctx, tx, ids)
	if err != nil {
		return 0, nil, err
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	res, err := tx.ExecContext(ctx, "DELETE FROM items WHERE id IN ("+placeholders+")", args...)
	if err != nil {
		return 0, nil, fmt.Errorf("delete old items: %w", err)
	}
	n, err := res.RowsAffected()
	if err != nil {
		return 0, nil, err
	}
	if int(n) != len(ids) {
		return 0, nil, fmt.Errorf("delete old items: removed %d of %d", n, len(ids))
	}
	keys = append(keys, encKeys...)
	if err := tx.Commit(); err != nil {
		return 0, nil, err
	}
	return n, keys, nil
}

// enclosureCacheKeys lists the cached-media keys of the given items before
// their delete cascades the enclosure rows away.
func enclosureCacheKeys(ctx context.Context, tx *sql.Tx, itemIDs []int64) ([]string, error) {
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(itemIDs)), ",")
	args := make([]any, len(itemIDs))
	for i, id := range itemIDs {
		args[i] = id
	}
	rows, err := tx.QueryContext(ctx,
		"SELECT cache_key FROM item_enclosures WHERE cache_key <> '' AND item_id IN ("+placeholders+")", args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var keys []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			return nil, err
		}
		keys = append(keys, key)
	}
	return keys, rows.Err()
}

// MarkAllUnread marks every item unread for a user; pass feedID 0 for all feeds.
func (s *ItemStore) MarkAllUnread(userID, feedID int64) error {
	return s.q.MarkAllItemsUnread(context.Background(), sqlcgen.MarkAllItemsUnreadParams{
		UserID: userID,
		FeedID: feedID,
	})
}

// CountUnread counts unread items for a user; feedID 0 means all feeds.
func (s *ItemStore) CountUnread(userID, feedID int64) (int, error) {
	n, err := s.q.CountUnreadItems(context.Background(), sqlcgen.CountUnreadItemsParams{
		UserID: userID,
		FeedID: feedID,
	})
	return int(n), err
}

// CountRead counts read items for a user; feedID 0 means all feeds.
func (s *ItemStore) CountRead(userID, feedID int64) (int, error) {
	n, err := s.q.CountReadItems(context.Background(), sqlcgen.CountReadItemsParams{
		UserID: userID,
		FeedID: feedID,
	})
	return int(n), err
}

// CountFavorites counts favorited items for a user; feedID 0 means all feeds.
func (s *ItemStore) CountFavorites(userID, feedID int64) (int, error) {
	n, err := s.q.CountFavoriteItems(context.Background(), sqlcgen.CountFavoriteItemsParams{
		UserID: userID,
		FeedID: feedID,
	})
	return int(n), err
}

// CountBookmarks counts bookmarked items for a user; feedID 0 means all feeds.
func (s *ItemStore) CountBookmarks(userID, feedID int64) (int, error) {
	n, err := s.q.CountBookmarkItems(context.Background(), sqlcgen.CountBookmarkItemsParams{
		UserID: userID,
		FeedID: feedID,
	})
	return int(n), err
}

// CountUnreadAuthor counts unread items across an author's feeds.
func (s *ItemStore) CountUnreadAuthor(userID, authorID int64) (int, error) {
	return s.CountFiltered(userID, ItemFilter{AuthorID: authorID, UnreadOnly: true})
}

// CountReadAuthor counts read items across an author's feeds.
func (s *ItemStore) CountReadAuthor(userID, authorID int64) (int, error) {
	return s.CountFiltered(userID, ItemFilter{AuthorID: authorID, ReadOnly: true})
}

// CountFavoritesAuthor counts favorited items across an author's feeds.
func (s *ItemStore) CountFavoritesAuthor(userID, authorID int64) (int, error) {
	return s.CountFiltered(userID, ItemFilter{AuthorID: authorID, FavoritesOnly: true})
}

// CountBookmarksAuthor counts bookmarked items across an author's feeds.
func (s *ItemStore) CountBookmarksAuthor(userID, authorID int64) (int, error) {
	return s.CountFiltered(userID, ItemFilter{AuthorID: authorID, BookmarksOnly: true})
}

// CountUnreadCollection counts unread items across a collection's feeds.
func (s *ItemStore) CountUnreadCollection(userID, collectionID int64) (int, error) {
	n, err := s.q.CountUnreadItemsByCollection(context.Background(), sqlcgen.CountUnreadItemsByCollectionParams{
		UserID:       userID,
		CollectionID: collectionID,
	})
	return int(n), err
}

// CountReadCollection counts read items across a collection's feeds.
func (s *ItemStore) CountReadCollection(userID, collectionID int64) (int, error) {
	n, err := s.q.CountReadItemsByCollection(context.Background(), sqlcgen.CountReadItemsByCollectionParams{
		UserID:       userID,
		CollectionID: collectionID,
	})
	return int(n), err
}

// Count returns the total number of items across all users.
func (s *ItemStore) Count() (int, error) {
	n, err := s.q.CountAllItems(context.Background())
	return int(n), err
}

// CountAllUnread returns the total number of unread items across all users.
func (s *ItemStore) CountAllUnread() (int, error) {
	n, err := s.q.CountAllUnreadItems(context.Background())
	return int(n), err
}
