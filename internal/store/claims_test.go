package store

import (
	"testing"

	"github.com/metruzanca/nanoflux/internal/db"
)

// TestSharedFeedAuthorSlices covers the feed-library model: one feed selected by
// an aggregator, a view-backed poster author claiming u/sam, and the per-author
// rules that make their pages different.
func TestSharedFeedAuthorSlices(t *testing.T) {
	s := newTestStore(t)
	u := mustUser(t, s, "alice")

	agg, err := s.Authors.Create(u.ID, "r/sub", "", "")
	if err != nil {
		t.Fatal(err)
	}
	poster, err := s.Authors.Create(u.ID, "u/sam", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavedViews.Create(u.ID, SavedView{
		AuthorID: poster.ID, Title: "sam", Filters: []string{"tag:show:u/sam"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Authors.SetAggregator(u.ID, agg.ID, true); err != nil {
		t.Fatal(err)
	}

	f, err := s.Feeds.Create(u.ID, agg.ID, "sub", "https://example.dev/sub.xml", "", "", 900)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Items.Upsert(f.ID, Item{GUID: "sam", Title: "sam post", Link: "https://x/sam", Categories: []string{"u/sam"}, PublishedAt: daysAgo(10), FetchedAt: db.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Items.Upsert(f.ID, Item{GUID: "other", Title: "other post", Link: "https://x/other", Categories: []string{"u/other"}, PublishedAt: daysAgo(10), FetchedAt: db.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claims.RebuildAll(u.ID); err != nil {
		t.Fatal(err)
	}

	titles := func(items []ItemWithFeed) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Title)
		}
		return out
	}
	has := func(got []string, want string) bool {
		for _, v := range got {
			if v == want {
				return true
			}
		}
		return false
	}

	aggItems, err := s.Items.List(u.ID, ItemFilter{AuthorID: agg.ID, UnclaimedOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(aggItems); len(got) != 1 || got[0] != "other post" {
		t.Fatalf("aggregator slice = %v, want [other post]", got)
	}
	posterViews, err := s.SavedViews.FiltersForAuthor(u.ID, poster.ID, "")
	if err != nil {
		t.Fatal(err)
	}
	posterItems, err := s.Items.List(u.ID, ItemFilter{AuthorID: poster.ID, Views: posterViews})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(posterItems); len(got) != 1 || got[0] != "sam post" {
		t.Fatalf("poster slice = %v, want [sam post]", got)
	}
	global, err := s.Items.List(u.ID, ItemFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(global); !has(got, "sam post") || !has(got, "other post") {
		t.Fatalf("global union = %v, want both posts", got)
	}

	// Aggregator auto-read 3 days, poster off. The claimed post stays unread.
	three := 3
	if err := s.Authors.SetAutoReadAfterDays(u.ID, agg.ID, &three); err != nil {
		t.Fatal(err)
	}
	off := 0
	if err := s.Authors.SetAutoReadAfterDays(u.ID, poster.ID, &off); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Items.MarkAutoRead(u.ID); err != nil {
		t.Fatal(err)
	}
	byTitle := func(title string) Item {
		t.Helper()
		for _, it := range global {
			if it.Title == title {
				got, err := s.Items.ByID(u.ID, it.ID)
				if err != nil {
					t.Fatal(err)
				}
				return got
			}
		}
		t.Fatalf("missing item %q", title)
		return Item{}
	}
	if got := byTitle("other post"); !got.Read {
		t.Fatalf("aggregator-only post should be auto-read")
	}
	if got := byTitle("sam post"); got.Read {
		t.Fatalf("poster-claimed post must not be auto-read by the aggregator")
	}

	// Delete windows: aggregator 3 days, poster off. Read both posts; only the
	// aggregator-only post may be deleted (the poster's off window protects its
	// claim).
	if err := s.Authors.SetAutoDeleteAfterDays(u.ID, agg.ID, &three); err != nil {
		t.Fatal(err)
	}
	if err := s.Authors.SetAutoDeleteAfterDays(u.ID, poster.ID, &off); err != nil {
		t.Fatal(err)
	}
	var otherID, samID int64
	for _, it := range global {
		if it.Title == "other post" {
			otherID = it.ID
		}
		if it.Title == "sam post" {
			samID = it.ID
		}
		if err := s.Items.SetRead(u.ID, it.ID, true); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := s.DB().Exec(`UPDATE items SET read_at = ? WHERE user_id = ?`, daysAgo(10), u.ID); err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.Items.DeleteOldReadItems(u.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Items.ByID(u.ID, otherID); err == nil {
		t.Fatalf("aggregator-only read post should have been deleted")
	}
	if _, err := s.Items.ByID(u.ID, samID); err != nil {
		t.Fatalf("poster-claimed post must survive the delete sweep: %v", err)
	}
}

// TestFindByURLAttachesExistingFeed guards the add-flow rule: a URL already in
// the library is one feed, and adding it for another author only adds
// membership.
func TestFindByURLAttachesExistingFeed(t *testing.T) {
	s := newTestStore(t)
	u := mustUser(t, s, "alice")
	a, _ := s.Authors.Create(u.ID, "A", "", "")
	b, _ := s.Authors.Create(u.ID, "B", "", "")
	f, err := s.Feeds.Create(u.ID, a.ID, "feed", "https://example.dev/feed.xml", "", "", 900)
	if err != nil {
		t.Fatal(err)
	}
	found, ok := s.Feeds.FindByURL(u.ID, "https://example.dev/feed.xml")
	if !ok || found.ID != f.ID {
		t.Fatalf("FindByURL = %+v, %v; want feed %d", found, ok, f.ID)
	}
	if err := s.Feeds.AddAuthor(u.ID, found.ID, b.ID); err != nil {
		t.Fatal(err)
	}
	for _, id := range []int64{a.ID, b.ID} {
		feeds, err := s.Feeds.ListByAuthor(u.ID, id)
		if err != nil || len(feeds) != 1 || feeds[0].ID != f.ID {
			t.Fatalf("author %d feeds = %v, %v; want feed %d", id, feeds, err, f.ID)
		}
	}
}

// TestInboxScopeExcludesOrphanFeeds guards the split between the author inbox
// and the library: orphan-feed items stay in visible_items and favorites, but
// not in the topbar/unread scope. Claimed view items are part of the inbox.
func TestInboxScopeExcludesOrphanFeeds(t *testing.T) {
	s := newTestStore(t)
	u := mustUser(t, s, "alice")
	a, _ := s.Authors.Create(u.ID, "A", "", "")
	poster, _ := s.Authors.Create(u.ID, "u/sam", "", "")
	if _, err := s.SavedViews.Create(u.ID, SavedView{
		AuthorID: poster.ID, Title: "sam", Filters: []string{"tag:show:u/sam"},
	}); err != nil {
		t.Fatal(err)
	}
	memberFeed, _ := s.Feeds.Create(u.ID, a.ID, "member", "https://m.dev/feed", "", "", 900)
	orphanFeed, _ := s.Feeds.Create(u.ID, 0, "orphan", "https://o.dev/feed", "", "", 900)
	mustUpsert := func(feedID int64, guid, title string, cats ...string) {
		t.Helper()
		if _, err := s.Items.Upsert(feedID, Item{GUID: guid, Title: title, Link: "https://x/" + guid, Categories: cats, FetchedAt: db.Now()}); err != nil {
			t.Fatal(err)
		}
	}
	mustUpsert(memberFeed.ID, "member", "member post")
	mustUpsert(orphanFeed.ID, "orphan", "orphan post")
	mustUpsert(orphanFeed.ID, "claimed", "claimed post", "u/sam")
	if _, err := s.Claims.RebuildAll(u.ID); err != nil {
		t.Fatal(err)
	}

	titles := func(items []ItemWithFeed) []string {
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Title)
		}
		return out
	}
	contains := func(got []string, want string) bool {
		for _, v := range got {
			if v == want {
				return true
			}
		}
		return false
	}

	inbox, err := s.Items.List(u.ID, ItemFilter{InboxOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	inboxTitles := titles(inbox)
	if !contains(inboxTitles, "member post") || !contains(inboxTitles, "claimed post") {
		t.Fatalf("inbox should include member and claimed posts: %v", inboxTitles)
	}
	if contains(inboxTitles, "orphan post") {
		t.Fatalf("inbox must exclude a feed no author selected: %v", inboxTitles)
	}
	if n, err := s.Items.CountFiltered(u.ID, ItemFilter{UnreadOnly: true, InboxOnly: true}); err != nil || n != 2 {
		t.Fatalf("inbox unread = %d, %v; want 2", n, err)
	}
	if n, _ := s.Items.CountUnread(u.ID, 0); n != 3 {
		t.Fatalf("library unread = %d; want 3", n)
	}

	// Library scope still sees the orphan post.
	library, err := s.Items.List(u.ID, ItemFilter{})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(library); !contains(got, "orphan post") {
		t.Fatalf("library scope should include the orphan post: %v", got)
	}

	// Favoriting an orphan item must keep it visible on the library path.
	var orphanID int64
	for _, it := range library {
		if it.Title == "orphan post" {
			orphanID = it.ID
		}
	}
	if orphanID == 0 {
		t.Fatal("missing orphan post")
	}
	if err := s.Items.SetFavorite(u.ID, orphanID, true); err != nil {
		t.Fatal(err)
	}
	favs, err := s.Items.List(u.ID, ItemFilter{FavoritesOnly: true})
	if err != nil {
		t.Fatal(err)
	}
	if got := titles(favs); !contains(got, "orphan post") {
		t.Fatalf("favorites should still show an orphan-feed item: %v", got)
	}
}

// TestCollectionAggregatorHidesClaimedItems covers the aggregator rule inside
// collections: a collection whose member author is an aggregator shows only that
// author's unclaimed items, and the counts agree with the list. Adding the
// claiming author to the collection brings the claimed post back through its
// view.
func TestCollectionAggregatorHidesClaimedItems(t *testing.T) {
	s := newTestStore(t)
	u := mustUser(t, s, "alice")

	agg, err := s.Authors.Create(u.ID, "r/sub", "", "")
	if err != nil {
		t.Fatal(err)
	}
	poster, err := s.Authors.Create(u.ID, "u/sam", "", "")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.SavedViews.Create(u.ID, SavedView{
		AuthorID: poster.ID, Title: "sam", Filters: []string{"tag:show:u/sam"},
	}); err != nil {
		t.Fatal(err)
	}
	if err := s.Authors.SetAggregator(u.ID, agg.ID, true); err != nil {
		t.Fatal(err)
	}
	f, err := s.Feeds.Create(u.ID, agg.ID, "sub", "https://example.dev/sub.xml", "", "", 900)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.Items.Upsert(f.ID, Item{GUID: "sam", Title: "sam post", Link: "https://x/sam", Categories: []string{"u/sam"}, PublishedAt: daysAgo(10), FetchedAt: db.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Items.Upsert(f.ID, Item{GUID: "other", Title: "other post", Link: "https://x/other", Categories: []string{"u/other"}, PublishedAt: daysAgo(10), FetchedAt: db.Now()}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.Claims.RebuildAll(u.ID); err != nil {
		t.Fatal(err)
	}

	c, err := s.Collections.Create(u.ID, "c")
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Collections.AddAuthor(u.ID, c.ID, agg.ID); err != nil {
		t.Fatal(err)
	}

	views := func() []ViewFilter {
		t.Helper()
		stored, err := s.SavedViews.ListByCollection(u.ID, c.ID)
		if err != nil {
			t.Fatal(err)
		}
		out := make([]ViewFilter, 0, len(stored))
		for _, v := range stored {
			if vf := savedViewFilter(v, ""); !viewFilterEmpty(vf) {
				out = append(out, vf)
			}
		}
		return out
	}
	titles := func() []string {
		t.Helper()
		items, err := s.Items.List(u.ID, ItemFilter{CollectionID: c.ID, CollectionViews: views()})
		if err != nil {
			t.Fatal(err)
		}
		out := make([]string, 0, len(items))
		for _, it := range items {
			out = append(out, it.Title)
		}
		return out
	}
	counts := func() (int, int) {
		t.Helper()
		unread, err := s.Items.CountFiltered(u.ID, ItemFilter{CollectionID: c.ID, CollectionViews: views(), UnreadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		read, err := s.Items.CountFiltered(u.ID, ItemFilter{CollectionID: c.ID, CollectionViews: views(), ReadOnly: true})
		if err != nil {
			t.Fatal(err)
		}
		return unread, read
	}

	if got := titles(); len(got) != 1 || got[0] != "other post" {
		t.Fatalf("aggregator-only collection = %v, want [other post]", got)
	}
	if unread, read := counts(); unread != 1 || read != 0 {
		t.Fatalf("aggregator-only counts = %d unread, %d read; want 1, 0", unread, read)
	}
	byAuthor, err := s.Collections.CountsByAuthor(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	if got := byAuthor[c.ID]; got.Unread != 1 || got.Read != 0 {
		t.Fatalf("CountsByAuthor = %+v, want 1 unread, 0 read", got)
	}
	if claims, err := s.Collections.CountsByClaims(u.ID); err != nil {
		t.Fatal(err)
	} else if got := claims[c.ID]; got.Unread != 0 || got.Read != 0 {
		t.Fatalf("CountsByClaims without the claiming member = %+v, want 0", got)
	}
	if n, err := s.Items.CountUnreadCollection(u.ID, c.ID); err != nil || n != 1 {
		t.Fatalf("CountUnreadCollection = %d, %v; want 1", n, err)
	}
	cats, err := s.Items.ListCategories(u.ID, ItemFilter{CollectionID: c.ID})
	if err != nil {
		t.Fatal(err)
	}
	if len(cats) != 1 || cats[0].Category != "u/other" {
		t.Fatalf("collection tags = %+v, want [u/other]", cats)
	}

	if err := s.Collections.AddAuthor(u.ID, c.ID, poster.ID); err != nil {
		t.Fatal(err)
	}
	if got := titles(); len(got) != 2 {
		t.Fatalf("collection with the claiming author = %v, want both posts", got)
	}
	if unread, read := counts(); unread != 2 || read != 0 {
		t.Fatalf("collection counts = %d unread, %d read; want 2, 0", unread, read)
	}
	scoped, err := s.Collections.CountsByScope(u.ID, []CollectionScope{{CollectionID: c.ID, Views: views()}})
	if err != nil {
		t.Fatal(err)
	}
	if got := scoped[c.ID]; got.Unread != 2 || got.Read != 0 {
		t.Fatalf("CountsByScope = %+v, want 2 unread, 0 read", got)
	}
	// The fast index path is base + claim-only delta.
	byAuthor, err = s.Collections.CountsByAuthor(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	claims, err := s.Collections.CountsByClaims(u.ID)
	if err != nil {
		t.Fatal(err)
	}
	got := byAuthor[c.ID]
	got.Unread += claims[c.ID].Unread
	got.Read += claims[c.ID].Read
	if got.Unread != 2 || got.Read != 0 {
		t.Fatalf("base+claims = %+v, want 2 unread, 0 read", got)
	}
}
