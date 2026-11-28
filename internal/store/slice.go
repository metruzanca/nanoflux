package store

import (
	"database/sql"
	"fmt"
	"strings"
)

// AuthorSlice is one author's displayed item set: the author's member feeds
// (evaluated in SQL through author_feeds, with the author's always-on rules) OR
// the saved views assigned to it, optionally narrowed by the aggregator claim
// subtraction.
//
// It is the one description of an author scope the read paths share. Storage
// still keeps feeds and views in separate tables; callers go through
// loadAuthorSlice so a future unified author-source table changes one loader.
type AuthorSlice struct {
	AuthorID      int64
	Views         []ViewFilter
	UnclaimedOnly bool
}

// loadAuthorSlice assembles an author's slice from storage: the account
// timezone (needed to compile view time filters), the author's aggregator flag
// and the usable view predicates. Background work (claims, auto-read, range
// marks) uses it; page requests already carry compiled views in ItemFilter and
// build the slice directly.
func loadAuthorSlice(db *sql.DB, views *SavedViewStore, userID, authorID int64) (AuthorSlice, error) {
	sl := AuthorSlice{AuthorID: authorID}
	var tz string
	if err := db.QueryRow(
		`SELECT COALESCE(timezone, '') FROM users WHERE id = ?`, userID).Scan(&tz); err != nil {
		return AuthorSlice{}, fmt.Errorf("author slice timezone: %w", err)
	}
	var aggregator int
	if err := db.QueryRow(
		`SELECT is_aggregator FROM authors WHERE id = ? AND user_id = ?`,
		authorID, userID).Scan(&aggregator); err != nil {
		if err == sql.ErrNoRows {
			return AuthorSlice{}, ErrNotFound
		}
		return AuthorSlice{}, fmt.Errorf("author slice settings: %w", err)
	}
	sl.UnclaimedOnly = aggregator != 0
	if views != nil {
		filters, err := views.FiltersForAuthor(userID, authorID, tz)
		if err != nil {
			return AuthorSlice{}, err
		}
		sl.Views = filters
	}
	return sl, nil
}

// authorSliceClause builds the SQL predicate for a slice over the caller's item
// alias. The member-feed branch applies the slice author's rules through
// author_feeds membership, not the rules of the author who owns the item's
// feed: a cross-feed post can be owned by another author while still being part
// of this author's feed. Each view branch applies the rules of the author the
// view is assigned to (see viewFilterClause).
//
// The aggregator subtraction is page-local: global and collection reads do not
// pass it. itemID is the item-id expression of the caller's query; timeExpr is
// its item-time expression.
func authorSliceClause(itemID, timeExpr string, sl AuthorSlice) (string, []any) {
	var branches []string
	var args []any
	if sl.AuthorID != 0 {
		branch := "EXISTS (SELECT 1 FROM item_feeds mf JOIN author_feeds af ON af.feed_id = mf.feed_id WHERE mf.item_id = " + itemID + " AND af.author_id = ? AND (" + authorRulesVisibleSQL(itemID, "af.author_id") + "))"
		branches = append(branches, branch)
		args = append(args, sl.AuthorID)
	}
	for _, v := range sl.Views {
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
	if sl.UnclaimedOnly {
		self := sl.AuthorID
		if self == 0 {
			for _, v := range sl.Views {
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
