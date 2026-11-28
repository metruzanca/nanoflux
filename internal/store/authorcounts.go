package store

import (
	"context"
	"strings"
)

// UnreadCountsByAuthor returns unread item counts keyed by the author who
// selects the feed. It applies each author's rules and the aggregator claim
// subtraction, and covers view-bearing authors through
// UnreadCountsByAuthorScope in the caller.
func (s *ItemStore) UnreadCountsByAuthor(userID int64) (map[int64]int, error) {
	out := make(map[int64]int)
	rows, err := s.db.QueryContext(context.Background(), `
		SELECT af.author_id, COUNT(DISTINCT i.id) AS unread
		FROM items i
		JOIN item_feeds mf ON mf.item_id = i.id
		JOIN author_feeds af ON af.feed_id = mf.feed_id
		JOIN feeds f ON f.id = i.feed_id
		WHERE i.user_id = ? AND i.read = 0 AND f.is_system = 0
		  AND `+authorRulesVisibleSQL(`i.id`, `af.author_id`)+`
		  AND (
		    NOT EXISTS (SELECT 1 FROM authors a WHERE a.id = af.author_id AND a.is_aggregator = 1)
		    OR NOT EXISTS (SELECT 1 FROM item_claims ic WHERE ic.item_id = i.id AND ic.author_id <> af.author_id)
		  )
		GROUP BY af.author_id`, userID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var authorID int64
		var n int
		if err := rows.Scan(&authorID, &n); err != nil {
			return out, err
		}
		out[authorID] = n
	}
	return out, rows.Err()
}

// UnreadCountsByClaims returns unread counts keyed by claiming author from the
// derived item_claims table. A claiming author's claims already cover its full
// page scope (member feeds with rules plus views), so this replaces the old
// per-author UNION ALL view-scope query on the author index. Aggregators have no
// claims and keep their member-feed count from UnreadCountsByAuthor.
func (s *ItemStore) UnreadCountsByClaims(userID int64) (map[int64]int, error) {
	out := make(map[int64]int)
	rows, err := s.db.QueryContext(context.Background(), `
		SELECT ic.author_id, COUNT(*)
		FROM item_claims ic
		JOIN items i ON i.id = ic.item_id
		JOIN authors a ON a.id = ic.author_id
		WHERE a.user_id = ? AND i.read = 0
		GROUP BY ic.author_id`, userID)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var authorID int64
		var n int
		if err := rows.Scan(&authorID, &n); err != nil {
			return out, err
		}
		out[authorID] = n
	}
	return out, rows.Err()
}

// UnreadCountsByFeedScope returns unread counts keyed by feed for one author
// page's scope: the author's selected feeds ORed with the assigned view
// predicates, with the author's always-on rules applied. It is the grouped form
// of CountFiltered(ItemFilter{AuthorID, Views, FeedID, UnreadOnly}), so a page
// with many feed cards does not run one count per feed.
func (s *ItemStore) UnreadCountsByFeedScope(userID, authorID int64, views []ViewFilter, unclaimedOnly bool) (map[int64]int, error) {
	out := make(map[int64]int)
	clause, clauseArgs := authorScopeClauseWith("i.id", "COALESCE(i.published_at, i.fetched_at)", authorID, views, unclaimedOnly)
	if clause == "" {
		return out, nil
	}
	var b strings.Builder
	b.WriteString(`SELECT mf.feed_id, COUNT(*) AS unread
		FROM items i JOIN feeds f ON f.id = i.feed_id
		JOIN item_feeds mf ON mf.item_id = i.id
		WHERE i.user_id = ? AND i.read = 0 AND f.is_system = 0 AND `)
	b.WriteString(clause)
	b.WriteString(` GROUP BY mf.feed_id`)
	args := append([]any{userID}, clauseArgs...)
	rows, err := s.db.QueryContext(context.Background(), b.String(), args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		var feedID int64
		var n int
		if err := rows.Scan(&feedID, &n); err != nil {
			return out, err
		}
		out[feedID] = n
	}
	return out, rows.Err()
}
