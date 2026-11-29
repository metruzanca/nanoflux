package httpapi

import (
	"context"
	"errors"
	"fmt"
	"html/template"
	"net"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/a-h/templ"
	"github.com/charmbracelet/log"

	"github.com/metruzanca/nanoflux/internal/auth"
	"github.com/metruzanca/nanoflux/internal/db"
	"github.com/metruzanca/nanoflux/internal/store"
	"github.com/metruzanca/nanoflux/internal/web"
	"github.com/metruzanca/nanoflux/pluginapi"
)

type homeData struct {
	Unread        []store.ItemWithFeed
	UnreadCount   int
	Sort          itemSort
	More          *loadMoreData
	Mode          string // saved display mode for "/unread"
	Filters       listFilters
	FilteredCount int
	TagOptions    []comboItem
	FeedOptions   []comboItem
	AuthorOptions []comboItem
	// Scope fields are carried into the save-view toolbar; /unread is global.
	ScopeAuthorID     int64
	ScopeCollectionID int64
}

// pageSize is the number of items rendered per page on every list.
const pageSize = 25

type readData struct {
	Read          []store.ItemWithFeed
	ReadCount     int
	More          *loadMoreData
	Mode          string // saved display mode for "/read"
	Filters       listFilters
	FilteredCount int
	TagOptions    []comboItem
	FeedOptions   []comboItem
	AuthorOptions []comboItem
}

type favoritesData struct {
	Favorites     []store.ItemWithFeed
	FavCount      int
	ShareToken    string // public share token for the favorites list, "" when unshared
	Sort          itemSort
	More          *loadMoreData
	Mode          string // saved display mode for "/favorites"
	Filters       listFilters
	FilteredCount int
	TagOptions    []comboItem
	FeedOptions   []comboItem
	AuthorOptions []comboItem
}

// bookmarksData drives the native bookmarks list page.
type bookmarksData struct {
	Bookmarks     []store.ItemWithFeed
	BookCount     int
	ShareToken    string // public share token for the bookmarks list, "" when unshared
	Sort          itemSort
	More          *loadMoreData
	Mode          string // saved display mode for "/bookmarks"
	Filters       listFilters
	FilteredCount int
	TagOptions    []comboItem
	FeedOptions   []comboItem
	AuthorOptions []comboItem
}

type feedRow struct {
	store.Feed
	AuthorName  string
	Unread      int
	Storage     int64              // cached-media bytes this feed lists (feed page only)
	Timezone    string             // user's IANA timezone, for relative timestamps in templates
	Collections []store.Collection // the collections this feed belongs to (author page)
}

// Cooling reports whether the feed is currently inside a rate-limit backoff, so
// the row can show a retry badge and disable its refresh button. A scheduled
// time-of-day deadline (NextPollScheduled) is not a backoff: it is not a retry
// and a manual refresh may override it.
func (r feedRow) Cooling() bool { return cooling(r.NextPollAt) && !r.NextPollScheduled }

type feedForm struct {
	ID               int64
	Title            string
	FeedURL          string
	HomeURL          string
	Description      string
	AuthorID         int64
	PollIntervalSec  int
	PollIntervalAuto bool
	CollectionIDs    []int64
	Enabled          bool
	CacheImages      bool
	// CacheForced is true when the feed's plugin forces image caching on
	// (CapImageCache), in which case the user cannot turn it off.
	CacheForced bool
	// MinPollIntervalSec is the effective poll floor (seconds) for this feed:
	// the configured minimum raised by its plugin's floor.
	MinPollIntervalSec int
}

type feedsData struct {
	Collections []store.Collection
	Form        feedForm
	// DocsPlugin is the loaded plugin that documents this feed's URL (matched on
	// CapDocs, so a generic-parser feed still finds it), or "" when none does.
	// It drives the "plugin docs" button on the editor.
	DocsPlugin string
	// Panel is the "managed feed" card for a feed a plugin manages remotely:
	// its display fields and the title-sync action, shown on the edit page.
	// nil when no plugin manages the feed.
	Panel *feedPanelData
	// NextPageURL is the feed's older-history cursor; non-empty renders the
	// "load older items" control in the settings panel.
	NextPageURL string
	// Stats backs the settings panel's history card (unread/read/oldest post).
	Stats store.FeedItemStats
	// Timezone is the user's IANA timezone for relative dates in the card.
	Timezone string
	// LastError/LastPolledAt/PluginName back the settings panel's fetch-error
	// section, so a failed poll shows the underlying message (e.g. a plugin's
	// configuration error) instead of a bare "last poll failed".
	LastError    string
	LastPolledAt string
	PluginName   string
	// FormError renders a validation error after an auto-save attempt.
	FormError string
}

type authorRow struct {
	store.Author
	FeedCount int
	ViewCount int
	Unread    int
	// Taste is the magic-sort key: the author's rank tier (raised > neutral >
	// lowered), then total favorites across their feeds. Higher sorts first.
	Taste int
}

type authorForm struct {
	ID           int64
	Name         string
	AvatarURL    string
	Description  string
	IsAggregator bool
}

type authorsData struct {
	Rows []authorRow
	// InboxUnread is the unique unread total across author inboxes, the same
	// number the topbar shows. Per-author rows are per-slice and may sum to a
	// different number.
	InboxUnread int
	// OrphanFeedCount is how many feeds the author delete will remove because no
	// other author selects them.
	OrphanFeedCount int
	Form            authorForm
	Links           []store.AuthorLink   // edit page: the author's external links, editable
	Feeds           []feedRow            // edit page: the author's feeds, shown as a UX assist
	AvatarCard      authorAvatarCardData // edit page avatar cache card
	// FeedChoices/FeedIDs back the author's feed membership picker.
	FeedChoices []comboItem
	FeedIDs     []string
	FeedError   string
	// Editor is the combined page's feed editor, for the feed named by the
	// ?feed= query. nil when no feed is selected.
	Editor *feedsData
	// Views are the views assigned to this author, rendered as an accordion
	// below the feeds. ViewEditor is the panel selected by ?view=.
	Views      []savedViewRow
	ViewEditor *savedViewForm
	// Rules are the author's always-on filters, rendered as allow/block rows.
	Rules listFilters
	// FilterTagOptions/FilterFeedOptions/FilterAuthorOptions back the rule row
	// value pickers.
	FilterTagOptions    []comboItem
	FilterFeedOptions   []comboItem
	FilterAuthorOptions []comboItem
	// FilterPreview is the draft/saved rule preview rendered under the rows.
	FilterPreview store.AuthorFilterPreview
	// AutoReadValue is the author's auto-read override ("inherit", "off", or a
	// day count); AutoReadDefault labels the account window it inherits from.
	// AutoDeleteValue/AutoDeleteDefault are the same for the delete window.
	AutoReadValue     string
	AutoReadDefault   string
	AutoDeleteValue   string
	AutoDeleteDefault string
	// Collections are the user collections this author belongs to. The edit
	// page saves them from an explicit card.
	Collections       []store.Collection
	CollectionIDs     []int64
	CollectionOptions []comboItem
	// FormError/AutoReadError/FilterError/CollectionError render validation
	// errors in the auto-saving author cards.
	FormError       string
	AutoReadError   string
	FilterError     string
	CollectionError string
}

type authorData struct {
	Author store.Author
	Rows   []feedRow
	Views  []savedViewRow
	Links  []store.AuthorLink
	// LinkIcons maps a link's normalized domain to its cached Simple Icons path
	// data. A domain absent from the map has no icon.
	LinkIcons map[string][]string
	// Collections are the user collections this author belongs to. Shown as
	// chips on the author card.
	Collections []store.Collection
	Scoped      scopedItemsData
	Stats       store.AuthorItemStats
	Frequency   string // approximate posting cadence, "" when unknown
	Timezone    string
	MarkAll     markAllReadData
}

// markAllReadData drives the "mark all as read" control on a feed or author
// page: the button, its confirmation dialog, and the POST that performs it.
type markAllReadData struct {
	Action string // POST endpoint that marks the scope read
	Unread int    // items the confirmation names and the button counts
	Label  string // optional visible text; empty renders the icon-only control
}

type collectionData struct {
	Collection store.Collection
	Authors    []authorRow
	AllAuthors []comboItem
	MarkAll    markAllReadData
	Scoped     scopedItemsData
}

// collectionFeedGroup is one author's feeds for an author-grouped feed picker.
type collectionFeedGroup struct {
	AuthorName string
	Feeds      []store.FeedWithUnread
}

// scopedItemsData renders the unread/read tabs and an item list scoped to a
// single feed, author, or collection.
type scopedItemsData struct {
	Path        string // full page URL base, e.g. "/authors/1"
	ItemsPath   string // fragment URL base, e.g. "/authors/1/items"
	View        string // "unread", "read", "favorites", "bookmarks" or "feeds"
	Sort        itemSort
	Sorts       sortSet // item sorts this list offers (its scope decides)
	UnreadCount int
	ReadCount   int
	Items       []store.ItemWithFeed
	More        *loadMoreData  // "load more" cursor, nil when no next page
	SwapOOB     bool           // render with hx-swap-oob for the collection OOB fragment
	HideAuthor  bool           // drop the author link from item meta (author-scoped page)
	Mode        string         // saved display mode for this scope ("list" or "grid")
	FeedsTab    bool           // collection scope only: render the "sources" tab
	FeedCount   int            // sources in the collection, for the "sources (N)" tab
	Feeds       []feedRow      // feed cards for the sources view
	Authors     []authorRow    // author cards for the sources view
	Views       []savedViewRow // view cards for the sources view
	ViewCount   int            // views in the collection, for the "sources (N)" tab
	FavTab      bool           // author scope only: render the "favorites" tab
	FavCount    int            // favorited items in scope, for the "favorites (N)" tab
	Filters     listFilters    // active tag/feed filters (show or hide)
	// FilteredCount is how many items in the current view match the active
	// filters, shown as a "N matching" badge. Only meaningful when Filters is
	// non-empty.
	FilteredCount int
	TagOptions    []comboItem // distinct tags in scope, for the filter modal
	// TagCounts are the same tags with their item counts, for the author tag
	// cloud. Nil when the scope has no tags.
	TagCounts []store.CategoryCount
	// FeedOptions are the author's feeds for the filter modal.
	FeedOptions []comboItem
	// AuthorOptions are the user's authors for the filter modal's author kind.
	AuthorOptions []comboItem
	// ScopeAuthorID/ScopeCollectionID identify the list the save-view action was
	// opened from. Only the author id is used, as the create form's default
	// assignment; the view itself always spans all feeds.
	ScopeAuthorID     int64
	ScopeCollectionID int64
	// ViewID is the selected saved view on a view-scoped author page.
	ViewID int64
	// ViewName is the title of the selected saved view, shown as a removable
	// chip on the list. Empty when no view is selected.
	ViewName string
	// NoFilters hides the generic filter toolbar for a saved view page, whose
	// recipe is fixed.
	NoFilters bool
	// NoSaveView hides the inline "save as view" chip. It is set for a custom
	// list, whose membership a saved view cannot preserve.
	NoSaveView bool
	// Stats is the author scope's all-time aggregate. It is populated only when
	// the list is the author's unfiltered, view-less scope, so the author page
	// can render its stats card without running the same aggregate twice.
	Stats store.AuthorItemStats
}

// itemSort is the ordering of an item list: newest first (time desc), oldest
// first (time asc), magic (feed taste; see store.ItemFilter.Magic) or momentum
// (author blocks with the smallest backlog first; see store.ItemFilter.Momentum).
type itemSort string

const (
	sortNewest   itemSort = "newest"
	sortOldest   itemSort = "oldest"
	sortMagic    itemSort = "magic"
	sortMomentum itemSort = "momentum"
)

// sortSet is the set of item sorts a list offers. Page scopes differ: only the
// global unread/search scope and collections offer the taste and momentum
// sorts, and momentum needs an unread backlog so it is offered on the unread
// tab only.
type sortSet uint8

const (
	offerNewest sortSet = 1 << iota
	offerOldest
	offerMagic
	offerMomentum
)

const (
	sortsTime   = offerNewest | offerOldest
	sortsTaste  = sortsTime | offerMagic
	sortsUnread = sortsTaste | offerMomentum
)

// unreadSorts drops momentum for a tab that is not the unread list. Magic stays
// available on the read and favorites tabs of a scope that offers it.
func unreadSorts(view string) sortSet {
	if view == "unread" {
		return sortsUnread
	}
	return sortsTaste
}

// offers reports whether the set includes sort.
func (s sortSet) offers(sort itemSort) bool {
	switch sort {
	case sortNewest:
		return s&offerNewest != 0
	case sortOldest:
		return s&offerOldest != 0
	case sortMagic:
		return s&offerMagic != 0
	case sortMomentum:
		return s&offerMomentum != 0
	}
	return false
}

// coerce maps a requested sort onto one the set offers. A momentum or magic
// request that arrives on a scope or tab that does not offer it falls back to
// newest, so the picker and the rendered order never disagree.
func (s sortSet) coerce(sort itemSort) itemSort {
	if s.offers(sort) {
		return sort
	}
	return sortNewest
}

// itemSortFromParam maps a ?sort= value onto a sort. Anything unknown is the
// default newest.
func itemSortFromParam(v string) itemSort {
	switch v {
	case "magic":
		return sortMagic
	case "momentum":
		return sortMomentum
	case "oldest":
		return sortOldest
	case "newest":
		return sortNewest
	}
	return sortNewest
}

// itemSortOf reads the list's sort from ?sort=. The legacy ?dir=asc spelling is
// still honored so an old bookmark or in-flight link keeps working.
func itemSortOf(r *http.Request) itemSort {
	s := r.URL.Query().Get("sort")
	if s == "" && r.URL.Query().Get("dir") == "asc" {
		return sortOldest
	}
	return itemSortFromParam(s)
}

// param is the canonical ?sort= value.
func (s itemSort) param() string { return string(s) }

func (s itemSort) asc() bool         { return s == sortOldest }
func (s itemSort) magic() bool       { return s == sortMagic }
func (s itemSort) momentum() bool    { return s == sortMomentum }
func (s itemSort) offsetPaged() bool { return s.magic() || s.momentum() }

// itemsAsc reports whether the list is ordered oldest-first.
func itemsAsc(r *http.Request) bool { return itemSortOf(r).asc() }

// moreURLFor builds a load-more URL for a cursor value under a sort. For newest
// and oldest the cursor is the last item's id; for magic and momentum it is the
// next offset.
func moreURLFor(base string, sort itemSort, cursor int64) string {
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	key := "before"
	switch sort {
	case sortOldest:
		key = "after"
	case sortMagic, sortMomentum:
		key = "offset"
	}
	return base + sep + key + "=" + strconv.FormatInt(cursor, 10)
}

// pageCursorFor returns the load-more cursor for a fetched page, or nil when
// the list is empty or there is no next page. Magic and momentum pages advance
// by offset rather than a keyset id.
func pageCursorFor(base string, items []store.ItemWithFeed, hasMore bool, sort itemSort, offset int) *loadMoreData {
	if !hasMore || len(items) == 0 {
		return nil
	}
	if sort.offsetPaged() {
		return &loadMoreData{URL: moreURLFor(base, sort, int64(offset+pageSize))}
	}
	return &loadMoreData{URL: moreURLFor(base, sort, items[len(items)-1].ID)}
}

// scopedFilter builds the item filter for a feed/author/collection list or the
// global unread list, honoring the sort, a page cursor (a keyset id for the
// time sorts, an offset for magic and momentum), the active show/hide tag and
// feed filters, and time windows resolved in the user's timezone.
func scopedFilter(view string, sort itemSort, cursor int64, authorID, collectionID int64, filters listFilters, tz string) store.ItemFilter {
	tagGroups, feedGroups, authorGroups, _ := filters.storeGroups()
	f := store.ItemFilter{
		AuthorID: authorID, CollectionID: collectionID, Limit: pageSize,
		TagGroups: tagGroups, FeedGroups: feedGroups, AuthorGroups: authorGroups, TimeGroups: filters.timeGroups(tz),
	}
	switch sort {
	case sortOldest:
		f.Ascending = true
		f.AfterID = cursor
	case sortMagic:
		f.Magic = true
		f.Offset = int(cursor)
	case sortMomentum:
		f.Momentum = true
		f.Offset = int(cursor)
	default:
		f.BeforeID = cursor
	}
	switch view {
	case "read":
		f.ReadOnly = true
	case "favorites":
		f.FavoritesOnly = true
	case "bookmarks":
		f.BookmarksOnly = true
	default:
		f.UnreadOnly = true
	}
	return f
}

// maxTagFilters caps how many tags a list request may carry, so a hand-crafted
// URL cannot build an unbounded IN (...) predicate.
const maxTagFilters = 100

// scopedViewQuery builds the tab query prefix shared by a scoped list's tab,
// sort, filter and pagination links. The sort, filters and the load-more cursor
// are appended by the caller (see scopedTabURL, sortPicker and moreURLFor).
func scopedViewQuery(path, view string) string {
	return scopedViewQueryFor(path, view, 0)
}

// scopedViewQueryFor builds the tab/sort prefix for a scoped list. A numeric
// saved-view selection uses ?view=<id> and keeps the tab in ?tab=.
func scopedViewQueryFor(path, view string, viewID int64) string {
	if viewID > 0 {
		return path + "?view=" + strconv.FormatInt(viewID, 10) + "&tab=" + url.QueryEscape(view)
	}
	return path + "?tab=" + url.QueryEscape(view)
}

// scopedViewSep is the separator a sort picker appends before sort=, matching
// scopedViewQueryFor.
func scopedViewSep(view string, viewID int64) string {
	if viewID > 0 {
		return "?view=" + strconv.FormatInt(viewID, 10) + "&tab=" + url.QueryEscape(view) + "&"
	}
	return "?tab=" + url.QueryEscape(view) + "&"
}

// cursorID reads the page cursor from a load-more request: before= (newest),
// after= (oldest), offset= (magic or momentum).
func cursorID(r *http.Request, sort itemSort) int64 {
	key := "before"
	switch sort {
	case sortOldest:
		key = "after"
	case sortMagic, sortMomentum:
		key = "offset"
	}
	n, _ := strconv.ParseInt(r.URL.Query().Get(key), 10, 64)
	return n
}

func (s *Server) itemsReadAll(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	// /unread is the author inbox; orphan-feed items are library-only and must
	// not be marked read by the inbox action.
	if _, err := s.store.Items.MarkAllReadFiltered(u.ID, store.ItemFilter{UnreadOnly: true, InboxOnly: true}); err != nil {
		log.Error("mark all read", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.renderItemsList(w, r, u.ID, u.Timezone)
}

// itemsReadIDs marks the item rows the client currently has loaded read, for
// the list's "mark page as read" action. The client sends the ids it rendered;
// the store scopes the update to the user and touches only unread rows. The
// client reloads afterwards to show fresh items, so this returns no body.
func (s *Server) itemsReadIDs(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	ids, err := parseIDList(r.FormValue("ids"))
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	if err := s.store.Items.MarkReadIDs(u.ID, ids); err != nil {
		log.Error("mark page read", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// parseIDList parses a comma-separated item id list, skipping blank entries. It
// caps the count so a malformed client cannot build an unbounded UPDATE.
func parseIDList(raw string) ([]int64, error) {
	const maxIDs = 2000
	parts := strings.Split(raw, ",")
	ids := make([]int64, 0, len(parts))
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p == "" {
			continue
		}
		id, err := strconv.ParseInt(p, 10, 64)
		if err != nil || id <= 0 {
			return nil, errors.New("invalid item id")
		}
		if len(ids) == maxIDs {
			return nil, errors.New("too many items")
		}
		ids = append(ids, id)
	}
	return ids, nil
}

// authorReadAll marks every item across all of an author's feeds read ("mark all
// as read" on the author page). The client reloads the page on success.
func (s *Server) authorReadAll(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Authors.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	// The author page's mark-all honors the active show/hide filters and the
	// selected view, so a click marks exactly the items the list shows.
	filters := s.authorFilters(u.ID, id, filtersFromRequest(r))
	_, viewID := authorViewState(r)
	scopeAuthor, scopeViews, unclaimed, ok := s.authorScope(u.ID, id, viewID, u.Timezone)
	if !ok {
		http.NotFound(w, r)
		return
	}
	tagGroups, feedGroups, authorGroups, _ := filters.storeGroups()
	if _, err := s.store.Items.MarkAllReadFiltered(u.ID, store.ItemFilter{
		AuthorID: scopeAuthor, Views: scopeViews, UnclaimedOnly: unclaimed,
		TagGroups: tagGroups, FeedGroups: feedGroups, AuthorGroups: authorGroups,
		TimeGroups: filters.timeGroups(u.Timezone),
	}); err != nil {
		log.Error("mark author read", "author_id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// authorReadAllURL is the author mark-all action, carrying the active filters
// and selected view (as query params the POST re-reads) so it marks the shown
// items only.
func authorReadAllURL(authorID int64, filters listFilters, viewID int64) string {
	base := filterActionURL("/authors/"+strconv.FormatInt(authorID, 10)+"/read-all", filters)
	if viewID <= 0 {
		return base
	}
	sep := "?"
	if strings.Contains(base, "?") {
		sep = "&"
	}
	return base + sep + "view=" + strconv.FormatInt(viewID, 10)
}

// readPage is the history page: the user's read items, most recently read
// first. It has no sort control (the order is fixed to read_at), so it pages by
// offset rather than a sort-keyed cursor.
func (s *Server) readPage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	offset := historyOffset(r)
	filters := filtersFromRequest(r)
	scope := store.ItemFilter{ReadOnly: true}
	items, more, _ := s.store.Items.ListReadHistoryFiltered(u.ID, offset, pageSize, filterScope(scope, filters, u.Timezone))
	count, _ := s.store.Items.CountRead(u.ID, 0)
	tags, feeds, authors := s.filterOptions(u.ID, scope)
	web.Render(w, r, basePage("history", u, readPage(readData{
		Read: withTZ(u.Timezone, items), ReadCount: count,
		More:    historyMore(filters.appendFilters("/items?read=1"), more, offset),
		Mode:    s.store.ViewPrefs.Mode(u.ID, "/read"),
		Filters: filters, FilteredCount: s.filteredCount(u.ID, filterScope(scope, filters, u.Timezone), filters),
		TagOptions: tags, FeedOptions: feeds, AuthorOptions: authors,
	})))
}

// historyOffset reads the history page's offset cursor.
func historyOffset(r *http.Request) int {
	n, _ := strconv.Atoi(r.URL.Query().Get("offset"))
	if n < 0 {
		return 0
	}
	return n
}

// historyMore builds the load-more cursor for the offset-paged history list.
func historyMore(base string, hasMore bool, offset int) *loadMoreData {
	if !hasMore {
		return nil
	}
	return &loadMoreData{URL: moreURLFor(base, sortMagic, int64(offset+pageSize))}
}

func (s *Server) favoritesPage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	sort := sortsTime.coerce(itemSortOf(r))
	filters := filtersFromRequest(r)
	scope := store.ItemFilter{FavoritesOnly: true}
	items, more, _ := s.store.Items.ListPage(u.ID, scopedFilter("favorites", sort, cursorID(r, sort), 0, 0, filters, u.Timezone))
	count, _ := s.store.Items.CountFavorites(u.ID, 0)
	tok, _ := s.store.Users.FavoritesShareToken(u.ID)
	mode := s.store.ViewPrefs.Mode(u.ID, "/favorites")
	base := filters.appendFilters("/items?fav=1&sort=" + sort.param())
	tags, feeds, authors := s.filterOptions(u.ID, scope)
	web.Render(w, r, basePage("favorites", u, favoritesPage(favoritesData{
		Favorites: withTZ(u.Timezone, items), FavCount: count, ShareToken: tok, Sort: sort,
		More: pageCursorFor(base, items, more, sort, int(cursorID(r, sort))), Mode: mode,
		Filters: filters, FilteredCount: s.filteredCount(u.ID, filterScope(scope, filters, u.Timezone), filters),
		TagOptions: tags, FeedOptions: feeds, AuthorOptions: authors,
	})))
}

// bookmarksPage is the native bookmarks list (save-for-later), the sibling of
// favorites.
func (s *Server) bookmarksPage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	sort := sortsTime.coerce(itemSortOf(r))
	filters := filtersFromRequest(r)
	scope := store.ItemFilter{BookmarksOnly: true}
	items, more, _ := s.store.Items.ListPage(u.ID, scopedFilter("bookmarks", sort, cursorID(r, sort), 0, 0, filters, u.Timezone))
	count, _ := s.store.Items.CountBookmarks(u.ID, 0)
	tok, _ := s.store.Users.BookmarksShareToken(u.ID)
	mode := s.store.ViewPrefs.Mode(u.ID, "/bookmarks")
	base := filters.appendFilters("/items?bookmark=1&sort=" + sort.param())
	tags, feeds, authors := s.filterOptions(u.ID, scope)
	web.Render(w, r, basePage("bookmarks", u, bookmarksPage(bookmarksData{
		Bookmarks: withTZ(u.Timezone, items), BookCount: count, ShareToken: tok, Sort: sort,
		More: pageCursorFor(base, items, more, sort, int(cursorID(r, sort))), Mode: mode,
		Filters: filters, FilteredCount: s.filteredCount(u.ID, filterScope(scope, filters, u.Timezone), filters),
		TagOptions: tags, FeedOptions: feeds, AuthorOptions: authors,
	})))
}

func (s *Server) itemsMarkAllUnread(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	if err := s.store.Items.MarkAllUnread(u.ID, 0); err != nil {
		log.Error("mark all unread", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	s.renderReadItemsList(w, r, u.ID, u.Timezone)
}

// displayPrefSet persists the user's list/grid choice for a page scope. The
// client applies the mode immediately; this only records it so the choice
// follows the account across devices. Only known scope shapes are accepted so
// a malformed client can't write arbitrary keys.
func (s *Server) displayPrefSet(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	scope := r.FormValue("scope")
	mode := store.NormalizeViewMode(r.FormValue("mode"))
	if !validViewScope(scope) {
		http.Error(w, "invalid scope", http.StatusBadRequest)
		return
	}
	if err := s.store.ViewPrefs.Set(u.ID, scope, mode); err != nil {
		log.Error("set display pref", "scope", scope, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// validViewScope reports whether scope is one of the display-preference page
// keys: a fixed view ("/unread", "/read", "/favorites", "/bookmarks") or an
// entity page ("/authors/{id}", "/collections/{id}", "/lists/{id}"). A query
// string or fragment is rejected.
func validViewScope(scope string) bool {
	switch scope {
	case "/unread", "/search", "/read", "/favorites", "/bookmarks":
		return true
	}
	for _, prefix := range []string{"/authors/", "/collections/", "/lists/"} {
		if id, ok := strings.CutPrefix(scope, prefix); ok {
			if id == "" || strings.ContainsAny(id, "/?#") {
				return false
			}
			_, err := strconv.ParseInt(id, 10, 64)
			return err == nil
		}
	}
	return false
}

func (s *Server) renderReadItemsList(w http.ResponseWriter, r *http.Request, userID int64, tz string) {
	offset := historyOffset(r)
	filters := filtersFromRequest(r)
	items, more, _ := s.store.Items.ListReadHistoryFiltered(userID, offset, pageSize, filterScope(store.ItemFilter{ReadOnly: true}, filters, tz))
	web.Render(w, r, ItemsSection(withTZ(tz, items), historyMore(filters.appendFilters("/items?read=1"), more, offset), false, s.store.ViewPrefs.Mode(userID, "/read"), false))
}

func (s *Server) renderItemsList(w http.ResponseWriter, r *http.Request, userID int64, tz string) {
	sort := sortsUnread.coerce(itemSortOf(r))
	filters := filtersFromRequest(r)
	items, more, _ := s.store.Items.ListPage(userID, scopedFilter("unread", sort, cursorID(r, sort), 0, 0, filters, tz))
	base := filters.appendFilters("/items?sort=" + sort.param())
	web.Render(w, r, ItemsSection(withTZ(tz, items), pageCursorFor(base, items, more, sort, int(cursorID(r, sort))), false, s.store.ViewPrefs.Mode(userID, "/unread"), true))
}

// itemsFragment serves a "load more" page of rows for the home/read/favorites/
// bookmarks lists. The fragment targets the existing #items-list element.
func (s *Server) itemsFragment(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	// The history list is ordered by read_at and offset-paged, so it does not
	// share the sort-keyed cursor path below.
	if r.URL.Query().Get("read") == "1" {
		offset := historyOffset(r)
		filters := filtersFromRequest(r)
		items, more, err := s.store.Items.ListReadHistoryFiltered(u.ID, offset, pageSize, filterScope(store.ItemFilter{ReadOnly: true}, filters, u.Timezone))
		if err != nil {
			log.Error("history fragment", "err", err)
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		web.Render(w, r, ItemsPage(withTZ(u.Timezone, items), historyMore(filters.appendFilters("/items?read=1"), more, offset), false, false))
		return
	}
	sort := itemSortOf(r)
	filters := filtersFromRequest(r)
	view := "unread"
	// The unread list offers momentum; favorites and bookmarks are time-ordered.
	if r.URL.Query().Get("fav") == "1" {
		view = "favorites"
	} else if r.URL.Query().Get("bookmark") == "1" {
		view = "bookmarks"
	}
	sorts := sortsTime
	if view == "unread" {
		sorts = sortsUnread
	}
	sort = sorts.coerce(sort)
	base := "/items?sort=" + sort.param()
	switch view {
	case "favorites":
		base = "/items?fav=1&sort=" + sort.param()
	case "bookmarks":
		base = "/items?bookmark=1&sort=" + sort.param()
	}
	filter := scopedFilter(view, sort, cursorID(r, sort), 0, 0, filters, u.Timezone)
	base = filters.appendFilters(base)
	items, more, err := s.store.Items.ListPage(u.ID, filter)
	if err != nil {
		log.Error("items fragment", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	web.Render(w, r, ItemsPage(withTZ(u.Timezone, items), pageCursorFor(base, items, more, sort, int(cursorID(r, sort))), false, view == "unread"))
}

// withTZ stamps the user's timezone onto each item so templates can render
// relative timestamps.
func withTZ(tz string, items []store.ItemWithFeed) []store.ItemWithFeed {
	for i := range items {
		items[i].Timezone = tz
	}
	return items
}

type itemViewData struct {
	ID          int64
	GUID        string
	Title       string
	AuthorName  string
	AuthorID    int64
	FeedID      int64
	PublishedAt string
	Summary     string
	ImageURL    string
	Categories  []string
	// ImageCacheKey is the object-storage key of the cached primary image, "" when
	// not cached. When set (and this view may use the authenticated /cache route)
	// the image renders from cache instead of the remote URL.
	ImageCacheKey string
	Kind          store.ItemKind // plugin-supplied card kind (KindText default)
	DurationSec   int
	Link          string
	Body          template.HTML
	SourceURL     string                  // external destination of a link post
	EmbedSrc      string                  // iframe src from the destination's oEmbed
	EmbedSandbox  bool                    // render the embed in a restrictive sandbox (plugin-claimed)
	Gallery       []string                // full-res images of a gallery post
	FeedIsSystem  bool                    // true for a saved page (hidden feed/author, no internal links)
	Attribution   []store.AttributionPart // source line from the item's decoration; author/feed when empty
	// Sources are the item's alternate feeds ("also in ..."). Cards show one
	// source line only, so they render in the item details instead.
	Sources []store.ItemSource
	// ViewSources link the saved views that bring this item into the collection
	// it was opened from, when its feeds are not collection members.
	ViewSources []store.ItemViewSource
	// CollectionID is the collection context the modal was opened from (0 when
	// it has none), carried through toggle requests.
	CollectionID int64
	Enclosures   []store.Enclosure
	ShareToken   string        // public share token, "" when the item is not shared
	Timezone     string        // user's IANA timezone, for relative timestamps in templates
	Favorite     bool          // drives the modal's favorite toggle
	Bookmark     bool          // drives the modal's bookmark toggle
	Read         bool          // drives the modal's read/unread toggle (true after auto-mark)
	ProxyImages  bool          // route remote images through /img (authenticated modal only)
	Progress     *itemProgress // saved playback position; nil when not resumable
}

// imgSrc returns a remote image URL as it should be rendered: proxied through
// /img when the view may use that authenticated route, unchanged otherwise.
func (d itemViewData) imgSrc(u string) string {
	if d.ProxyImages {
		return web.ProxiedImageURL(u)
	}
	return u
}

// cachedImageSrc returns the cached primary image when this item has one and the
// view may use the authenticated /cache route; else the normal proxy/remote path.
// It only applies when remote is the item's own ImageURL (a body image picked by
// BestImageURL is not what was cached).
func (d itemViewData) cachedImageSrc(remote string) string {
	if d.ImageCacheKey != "" && d.ProxyImages && remote == d.ImageURL {
		return web.CachedImageURL(d.ImageCacheKey, remote)
	}
	return d.imgSrc(remote)
}

// enclosureSrc returns an image enclosure's source: the cached copy when this item
// has one for it and the view may use /cache, else the remote URL through the
// usual proxy rule.
func (d itemViewData) enclosureSrc(e store.Enclosure) string {
	if e.CacheKey != "" && d.ProxyImages {
		return web.CachedImageURL(e.CacheKey, e.URL)
	}
	return d.imgSrc(e.URL)
}

// enclosurePoster returns a video/audio enclosure's poster frame: the
// enclosure's own poster when set, else the item's thumbnail (cached when
// available).
func (d itemViewData) enclosurePoster(e store.Enclosure) string {
	if e.Poster != "" {
		return d.imgSrc(e.Poster)
	}
	return d.cachedImageSrc(d.ImageURL)
}

// itemBody returns the HTML an item's modal renders: a plugin-enriched body
// when present, else the feed's own summary. Classification (image posts) still
// uses the stored summary, so enrichment never changes a card's kind.
func itemBody(it store.ItemWithFeed) string {
	if it.Content != "" {
		return it.Content
	}
	return it.Summary
}

// bodyHTML returns the item body ready for rendering, proxying its images when
// the view may use /img.
func (d itemViewData) bodyHTML() string {
	if d.ProxyImages {
		return web.ProxyImageSrcs(string(d.Body))
	}
	return web.UpgradeImageSrcs(string(d.Body))
}

// itemView renders an item's stored content as a fragment, injected into the
// modal by the frontend.
func (s *Server) itemView(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	it, err := s.store.Items.OneWithFeed(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if !it.Read {
		if err := s.store.Items.SetRead(u.ID, id, true); err != nil {
			log.Error("auto mark read on view", "item_id", id, "err", err)
		} else {
			it.Read = true
		}
	}
	// A modal opened from a collection carries that context so it can show the
	// view(s) that brought the item in. An unknown or foreign collection is
	// ignored and the modal opens normally.
	if cid, err := strconv.ParseInt(r.URL.Query().Get("collection"), 10, 64); err == nil && cid > 0 {
		if _, err := s.store.Collections.ByID(u.ID, cid); err == nil {
			rows := []store.ItemWithFeed{it}
			s.annotateCollectionViews(u.ID, cid, u.Timezone, rows)
			it = rows[0]
		}
	}
	data := itemViewData{
		ID:            it.ID,
		GUID:          it.GUID,
		Title:         it.DisplayTitle(),
		AuthorName:    it.AuthorName,
		AuthorID:      it.AuthorID,
		FeedID:        it.FeedID,
		PublishedAt:   it.PublishedAt,
		Summary:       it.Summary,
		ImageURL:      it.ImageURL,
		ImageCacheKey: it.ImageCacheKey,
		Categories:    it.Categories,
		Kind:          it.Kind,
		DurationSec:   it.DurationSec,
		Link:          it.Link,
		Body:          template.HTML(itemBody(it)),
		Timezone:      u.Timezone,
		Favorite:      it.Favorite,
		Bookmark:      it.Bookmark,
		Read:          it.Read,
		FeedIsSystem:  it.FeedIsSystem,
		Attribution:   it.Attribution,
		Sources:       it.Sources,
		ViewSources:   it.ViewSources,
		CollectionID:  it.CollectionID,
		ProxyImages:   true,
	}
	// Enclosures are loaded before the render plugins so a renderer can see the
	// item's stored media.
	data.Enclosures, _ = s.store.Items.Enclosures(it.ID)
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	data.SourceURL, data.EmbedSrc, data.Gallery = s.resolveItemPlugins(ctx, data)
	if data.EmbedSrc == "" {
		data.EmbedSrc = s.resolveMediaEmbed(ctx, data)
	}
	if data.EmbedSrc != "" {
		data.EmbedSandbox = s.embedsSandboxed(data.Link)
	}
	s.loadProgress(u.ID, &it, &data, s.requestBaseURL(r))
	if sh, err := s.store.Shares.ByItem(u.ID, it.ID); err == nil {
		data.ShareToken = sh.Token
	}
	web.Render(w, r, ItemView(data))
}

// resolveMediaEmbed returns an embeddable player for an item whose own link is
// a media page that publishes oEmbed. It runs only when the item carries a
// playable enclosure, so ordinary article links never trigger the fetch, and it
// skips a link that is itself a direct media file (nothing to discover there).
// An empty result means the item keeps its native media rendering.
func (s *Server) resolveMediaEmbed(ctx context.Context, it itemViewData) string {
	playable := false
	for _, e := range it.Enclosures {
		if k := web.EnclosureKind(e); k == "video" || k == "audio" {
			playable = true
			break
		}
	}
	if !playable || it.Link == "" {
		return ""
	}
	if web.EnclosureKind(store.Enclosure{URL: it.Link}) != "" {
		return ""
	}
	if e, err := s.oembed.Resolve(ctx, it.Link); err == nil && e.Src != "" {
		return e.Src
	}
	return ""
}

// itemShare creates a public share link for an item and re-renders the share
// control in the modal.
func (s *Server) itemShare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Items.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	sh, err := s.store.Shares.Create(u.ID, id)
	if err != nil {
		log.Error("share item", "item_id", id, "err", err)
		http.Error(w, "share failed", http.StatusInternalServerError)
		return
	}
	web.Render(w, r, shareControl(id, sh.Token))
}

// itemRevokeShare removes an item's public share link.
func (s *Server) itemRevokeShare(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Shares.Delete(u.ID, id); err != nil {
		log.Error("revoke share", "item_id", id, "err", err)
		http.Error(w, "revoke failed", http.StatusInternalServerError)
		return
	}
	web.Render(w, r, shareControl(id, ""))
}

// sharedPage serves an item publicly by its share token. It is intentionally
// unauthenticated, never marks the item read, and links only to external
// content — the author/feed pages require a login.
func (s *Server) sharedPage(w http.ResponseWriter, r *http.Request) {
	sh, err := s.store.Shares.ByToken(r.PathValue("token"))
	if err != nil {
		http.NotFound(w, r)
		return
	}
	it, err := s.store.Items.OneWithFeedAny(sh.ItemID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data := itemViewData{
		ID:            it.ID,
		GUID:          it.GUID,
		Title:         it.DisplayTitle(),
		PublishedAt:   it.PublishedAt,
		Summary:       it.Summary,
		ImageURL:      it.ImageURL,
		ImageCacheKey: it.ImageCacheKey,
		Categories:    it.Categories,
		Kind:          it.Kind,
		DurationSec:   it.DurationSec,
		Link:          it.Link,
		Body:          template.HTML(itemBody(it)),
	}
	data.Enclosures, _ = s.store.Items.Enclosures(it.ID)
	ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
	defer cancel()
	data.SourceURL, data.EmbedSrc, data.Gallery = s.resolveItemPlugins(ctx, data)
	if data.EmbedSrc == "" {
		data.EmbedSrc = s.resolveMediaEmbed(ctx, data)
	}
	if data.EmbedSrc != "" {
		data.EmbedSandbox = s.embedsSandboxed(data.Link)
	}
	web.Render(w, r, sharedItemPage(it, data))
}

// formCollectionID reads the collection context a row toggle carries. 0 when
// the row was not rendered in a collection.
func formCollectionID(r *http.Request) int64 {
	id, _ := strconv.ParseInt(r.FormValue("collection"), 10, 64)
	return id
}

// collectionItemRow loads an item for a row swap and re-attaches the view
// sources when the row came from a collection, so a favorite/read/bookmark
// toggle does not drop the "from view" link.
func (s *Server) collectionItemRow(userID, itemID, collectionID int64, tz string) (store.ItemWithFeed, error) {
	row, err := s.store.Items.OneWithFeed(userID, itemID)
	if err != nil {
		return row, err
	}
	row.Timezone = tz
	if collectionID > 0 {
		rows := []store.ItemWithFeed{row}
		s.annotateCollectionViews(userID, collectionID, tz, rows)
		row = rows[0]
	}
	return row, nil
}

func (s *Server) itemRead(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	it, err := s.store.Items.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Items.SetRead(u.ID, id, !it.Read); err != nil {
		log.Error("set read", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// From the item modal there is no row to swap; return the fresh toggle pair
	// plus an out-of-band update of the row behind the dialog (if the list is
	// author-scoped, keep it author-scoped) so the two never disagree.
	if r.FormValue("view") == "1" {
		collectionID := formCollectionID(r)
		row, _ := s.collectionItemRow(u.ID, id, collectionID, u.Timezone)
		hideAuthor := isAuthorPageURL(r.Header.Get("HX-Current-URL"))
		web.Render(w, r, templ.Join(
			itemViewControls(id, it.Favorite, it.Bookmark, !it.Read, collectionID),
			ItemRowOOB(row, hideAuthor),
		))
		return
	}
	row, err := s.collectionItemRow(u.ID, id, formCollectionID(r), u.Timezone)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// Author-scoped pages suppress the (self-referential) author link; the row's
	// toggle buttons carry hideAuthor=1 so a swapped row stays consistent.
	web.Render(w, r, ItemRow(row, r.FormValue("hideAuthor") == "1"))
}

// itemReadNewer marks every unread item newer than this one (in the same feed)
// as read, then lets the client reload the list.
func (s *Server) itemReadNewer(w http.ResponseWriter, r *http.Request) {
	s.markRangeRead(w, r, true)
}

// itemReadOlder marks every unread item older than this one (in the same feed)
// as read, then lets the client reload the list.
func (s *Server) itemReadOlder(w http.ResponseWriter, r *http.Request) {
	s.markRangeRead(w, r, false)
}

// itemUnread marks a single item unread and re-renders its row so the list
// reflects the change, keeping the modal open. Used by the item modal's "mark
// as not read". The author link is suppressed when the request came from an
// author page, mirroring the read toggle.
func (s *Server) itemUnread(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Items.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Items.SetRead(u.ID, id, false); err != nil {
		log.Error("set unread", "item_id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	row, err := s.collectionItemRow(u.ID, id, formCollectionID(r), u.Timezone)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	hideAuthor := r.FormValue("hideAuthor") == "1" || isAuthorPageURL(r.Header.Get("HX-Current-URL"))
	web.Render(w, r, ItemRow(row, hideAuthor))
}

// markRangeRead marks items newer or older than the target item as read,
// comparing item time (published, else fetched) so the result never depends on
// the page's sort order. The target item itself is left alone. On an author
// page with no feed filter the range spans every feed owned by the item's
// author; on an author page filtered to one feed (?feed=) it is limited to that
// feed, and elsewhere to the item's own feed. The page is read from htmx's
// HX-Current-URL so no extra state is threaded through the menu.
func (s *Server) markRangeRead(w http.ResponseWriter, r *http.Request, newer bool) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Items.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	currentURL := r.Header.Get("HX-Current-URL")
	authorScoped := isAuthorPageURL(currentURL)
	authorID := int64(0)
	feedID := int64(0)
	if authorScoped {
		authorID = authorPageID(currentURL)
		feedID = feedFilterID(currentURL)
	}
	var derr error
	switch {
	case authorScoped && feedID == 0 && newer:
		derr = s.store.Items.MarkAuthorNewerRead(u.ID, authorID, id)
	case authorScoped && feedID == 0:
		derr = s.store.Items.MarkAuthorOlderRead(u.ID, authorID, id)
	case newer:
		derr = s.store.Items.MarkNewerRead(u.ID, feedID, id)
	default:
		derr = s.store.Items.MarkOlderRead(u.ID, feedID, id)
	}
	if derr != nil {
		log.Error("mark range read", "item_id", id, "newer", newer, "author_scoped", authorScoped, "err", derr)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// isAuthorPageURL reports whether a page URL (htmx's HX-Current-URL) is an
// author page, e.g. "/authors/65". Used to broaden the bulk "mark newer/older
// as read" action from one feed to every feed of that author.
func isAuthorPageURL(rawurl string) bool {
	if rawurl == "" {
		return false
	}
	u, err := url.Parse(rawurl)
	if err != nil {
		return false
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 || parts[0] != "authors" {
		return false
	}
	_, err = strconv.ParseInt(parts[1], 10, 64)
	return err == nil
}

// authorPageID parses the author id from an /authors/{id} page URL, or 0.
func authorPageID(rawurl string) int64 {
	if rawurl == "" {
		return 0
	}
	u, err := url.Parse(rawurl)
	if err != nil {
		return 0
	}
	parts := strings.Split(strings.Trim(u.Path, "/"), "/")
	if len(parts) != 2 || parts[0] != "authors" {
		return 0
	}
	id, _ := strconv.ParseInt(parts[1], 10, 64)
	return id
}

// feedFilterID parses a single-feed filter (?feed=) out of a page URL, or 0
// when absent. Used to scope a range mark to the page's feed filter rather than
// the item's owner feed.
func feedFilterID(rawurl string) int64 {
	if rawurl == "" {
		return 0
	}
	u, err := url.Parse(rawurl)
	if err != nil {
		return 0
	}
	id, _ := strconv.ParseInt(u.Query().Get("feed"), 10, 64)
	return id
}

func (s *Server) itemFavorite(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	it, err := s.store.Items.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Items.SetFavorite(u.ID, id, !it.Favorite); err != nil {
		log.Error("set favorite", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	// From the item modal there is no row to swap; return the fresh toggle pair
	// plus an out-of-band update of the row behind the dialog (if the list is
	// author-scoped, keep it author-scoped) so the two never disagree.
	if r.FormValue("view") == "1" {
		collectionID := formCollectionID(r)
		row, _ := s.collectionItemRow(u.ID, id, collectionID, u.Timezone)
		hideAuthor := isAuthorPageURL(r.Header.Get("HX-Current-URL"))
		web.Render(w, r, templ.Join(
			itemViewControls(id, !it.Favorite, it.Bookmark, it.Read, collectionID),
			ItemRowOOB(row, hideAuthor),
		))
		return
	}
	row, err := s.collectionItemRow(u.ID, id, formCollectionID(r), u.Timezone)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	web.Render(w, r, ItemRow(row, r.FormValue("hideAuthor") == "1"))
}

// itemBookmark toggles an item's bookmark state (save-for-later). It mirrors
// itemFavorite: from the modal it returns the fresh toggle set plus an OOB row
// update, otherwise it re-renders the row.
func (s *Server) itemBookmark(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	it, err := s.store.Items.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Items.SetBookmark(u.ID, id, !it.Bookmark); err != nil {
		log.Error("set bookmark", "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	if r.FormValue("view") == "1" {
		collectionID := formCollectionID(r)
		row, _ := s.collectionItemRow(u.ID, id, collectionID, u.Timezone)
		hideAuthor := isAuthorPageURL(r.Header.Get("HX-Current-URL"))
		web.Render(w, r, templ.Join(
			itemViewControls(id, !it.Bookmark, it.Favorite, it.Read, collectionID),
			ItemRowOOB(row, hideAuthor),
		))
		return
	}
	row, err := s.collectionItemRow(u.ID, id, formCollectionID(r), u.Timezone)
	if err != nil {
		w.WriteHeader(http.StatusNoContent)
		return
	}
	web.Render(w, r, ItemRow(row, r.FormValue("hideAuthor") == "1"))
}

// itemDeleteSaved hard-deletes a saved page. It responds 204 and signals the
// client with HX-Trigger: item-deleted (carrying the id), so app.js drops the
// row and closes the modal; no swap body is needed.
func (s *Server) itemDeleteSaved(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Items.DeleteSaved(u.ID, id); err != nil {
		if errors.Is(err, store.ErrNotFound) {
			http.NotFound(w, r)
			return
		}
		log.Error("delete saved item", "item_id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.Header().Set("HX-Trigger", `{"item-deleted":{"id":`+strconv.FormatInt(id, 10)+`}}`)
	w.WriteHeader(http.StatusNoContent)
}

// feedCreate is the global add flow: the URL auto-detect result is an author
// with their first feed attached. The author selection is required — creating
// one when "new" is chosen — and the response is the author's row, not the
// feed's: a new author is appended to the authors list, an existing one has
// its row (and feed count) refreshed via an HX-Retarget.
func (s *Server) feedCreate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)

	if errMsg := validateFeedFields(r); errMsg != "" {
		writeFormError(w, r, "add-feed-error", errMsg)
		return
	}
	var authorID int64
	var isNew bool
	var errMsg string
	if r.FormValue("author_id") == "none" || r.FormValue("author_id") == "0" {
		// An unassigned feed is a library row: it polls and appears in the
		// global lists and /feeds, but on no author page or collection.
	} else {
		authorID, isNew, errMsg = s.resolveAuthor(r, u.ID, "feed")
		if errMsg != "" {
			writeFormError(w, r, "add-feed-error", errMsg)
			return
		}
	}
	f, errMsg := s.createFeed(r, u.ID, authorID)
	if errMsg != "" {
		writeFormError(w, r, "add-feed-error", errMsg)
		return
	}
	if authorID == 0 {
		// The add dialog has no author row to swap, so land on the new feed.
		w.Header().Set("HX-Redirect", "/feeds/"+strconv.FormatInt(f.ID, 10))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	// The share-target flow asks to land on the new author's page.
	if r.FormValue("redirect") == "1" {
		w.Header().Set("HX-Redirect", "/authors/"+strconv.FormatInt(authorID, 10))
		w.WriteHeader(http.StatusNoContent)
		return
	}
	author, _ := s.store.Authors.ByID(u.ID, authorID)
	feeds, _ := s.store.Feeds.ListByAuthor(u.ID, authorID)
	unread, _ := s.store.Items.CountUnreadAuthor(u.ID, authorID)
	row := authorRow{Author: author, FeedCount: len(feeds), Unread: unread}
	if isNew {
		w.Header().Set("HX-Retarget", "#authors-list")
		w.Header().Set("HX-Reswap", "beforeend")
	} else {
		w.Header().Set("HX-Retarget", "#author-"+strconv.FormatInt(authorID, 10))
		w.Header().Set("HX-Reswap", "outerHTML")
	}
	web.Render(w, r, AuthorRow(row))
}

// authorFeedCreate adds a feed to a specific author from the author page. The
// author is fixed by the route, so the response is the new feed row appended
// to the author's feeds list.
func (s *Server) authorFeedCreate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	authorID, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	author, err := s.store.Authors.ByID(u.ID, authorID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if errMsg := validateFeedFields(r); errMsg != "" {
		writeFormError(w, r, "add-feed-error", errMsg)
		return
	}
	f, errMsg := s.createFeed(r, u.ID, authorID)
	if errMsg != "" {
		writeFormError(w, r, "add-feed-error", errMsg)
		return
	}
	f.AuthorID = authorID
	views := s.authorStoreViewFilters(u.ID, authorID, u.Timezone)
	unreadByFeed, _ := s.store.Items.UnreadCountsByFeedScope(u.ID, authorID, views, author.IsAggregator)
	web.Render(w, r, FeedRow(s.feedRowFor(u.ID, f, author.Name, u.Timezone, unreadByFeed[f.ID])))
}

// validateFeedFields checks the required title and feed url fields of the add
// form, returning a user-facing error message when either is missing.
func validateFeedFields(r *http.Request) string {
	title := strings.TrimSpace(r.FormValue("title"))
	feedURL := normalizeURL(r.FormValue("feed_url"))
	if title == "" || feedURL == "" {
		return "title and feed url are required"
	}
	return ""
}

// createFeed validates and persists a new feed under an author, adding the
// author to any selected collections, and caching the site icon. Returns the
// created feed, or a non-empty user-facing error message on failure.
func (s *Server) createFeed(r *http.Request, userID, authorID int64) (store.Feed, string) {
	title := strings.TrimSpace(r.FormValue("title"))
	feedURL := normalizeURL(r.FormValue("feed_url"))
	homeURL := r.FormValue("home_url")
	interval, _ := strconv.Atoi(r.FormValue("poll_interval_sec"))
	interval = s.clampPollIntervalSec(feedURL, interval)
	if title == "" || feedURL == "" {
		return store.Feed{}, "title and feed url are required"
	}
	// A URL already in the library is the same subscription: attach the selected
	// author to it instead of creating a duplicate feed and item set.
	if existing, ok := s.store.Feeds.FindByURL(userID, feedURL); ok {
		if authorID != 0 {
			if err := s.store.Feeds.AddAuthor(userID, existing.ID, authorID); err != nil {
				log.Error("attach existing feed", "feed_id", existing.ID, "author_id", authorID, "err", err)
				return store.Feed{}, "could not attach this feed"
			}
			if _, err := s.store.Claims.RebuildAuthor(userID, authorID); err != nil {
				log.Error("rebuild claims after feed attach", "author_id", authorID, "err", err)
			}
			for _, cid := range r.Form["collections"] {
				if n, err := strconv.ParseInt(cid, 10, 64); err == nil {
					s.store.Collections.AddAuthor(userID, n, authorID)
				}
			}
		}
		s.pollFeedNow()
		return existing, ""
	}
	f, err := s.store.Feeds.CreateWithPlugin(userID, authorID, title, feedURL, homeURL, "",
		s.pluginNameFor(feedURL), interval)
	if err != nil {
		log.Error("create feed", "err", err)
		return store.Feed{}, "could not create feed"
	}
	// A plugin whose images expire forces caching on; the user cannot disable it
	// later. A feed with no forcing plugin starts with caching off (the user may
	// enable it from the feed's edit page).
	if authorID != 0 {
		if _, err := s.store.Claims.RebuildAuthor(userID, authorID); err != nil {
			log.Error("rebuild claims after feed create", "author_id", authorID, "err", err)
		}
	}
	if s.imageCacheForced(feedURL) {
		if err := s.store.Feeds.SetCacheImages(userID, f.ID, true); err != nil {
			log.Error("force feed image cache", "feed_id", f.ID, "err", err)
		} else {
			f.CacheImages = true
		}
	}
	for _, cid := range r.Form["collections"] {
		if n, err := strconv.ParseInt(cid, 10, 64); err == nil {
			s.store.Collections.AddAuthor(userID, n, authorID)
		}
	}
	// Auto-cache the site's favicon when the form supplied a home url. Best
	// effort and bounded so a slow site can't stall the create response. A
	// plugin-owned page is skipped: a page fetch shares the host's request budget
	// with the feed (a tight anonymous limit), and the immediate poll needs that
	// budget more.
	if homeURL != "" && !s.urlPolicyOwned(homeURL) {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		s.autoCacheFeedIcon(ctx, userID, homeURL)
		cancel()
	}
	// Kick off the first poll right away so the feed's items show up without
	// waiting for the next poller tick. Fire-and-forget: the poller's http
	// client bounds the fetch, and a slow feed can't stall the add response.
	s.pollFeedNow()
	return f, ""
}

// pluginNameFor reports the name of the plugin that owns feedURL for fetching,
// or "" when the generic parser does. It is recorded on the feed so the startup
// reconciler can detect a missing plugin later.
func (s *Server) pluginNameFor(feedURL string) string {
	if s.plugins == nil || s.plugins.Empty() {
		return ""
	}
	u, err := url.Parse(feedURL)
	if err != nil {
		return ""
	}
	if f := s.plugins.Match(u, pluginapi.CapFetch); f != nil {
		return f.Meta().Name
	}
	return ""
}

// imageCacheForced reports whether a feed's plugin forces host-side image
// caching on (it claims CapImageCache for the URL), so the user cannot disable
// it. It is evaluated against the plugin registry, never stored, so it tracks
// which plugins are loaded.
func (s *Server) imageCacheForced(feedURL string) bool {
	if s.plugins == nil || s.plugins.Empty() {
		return false
	}
	return s.plugins.CachesImages(feedURL)
}

// pollFeedNow wakes the poller so a newly added feed is picked up on the next
// cycle. The poller owns host pacing, so adding several feeds to one host
// cannot burst it.
func (s *Server) pollFeedNow() {
	if s.poller != nil {
		s.poller.Wake()
	}
}

// resolveAuthor maps an author selection to an author id, creating a new author
// when the selection is "new". An author is required on every feed and saved
// view, so noun names the thing the user is creating in the error message. It
// returns a non-empty error message when the selection is invalid.
func (s *Server) resolveAuthor(r *http.Request, userID int64, noun string) (int64, bool, string) {
	switch r.FormValue("author_id") {
	case "new":
		name := strings.TrimSpace(r.FormValue("author_name"))
		if name == "" {
			return 0, false, "new author needs a name"
		}
		a, err := s.store.Authors.Create(
			userID, name, r.FormValue("avatar_url"), "",
		)
		if err != nil {
			log.Error("create author", "err", err)
			return 0, false, "could not create author"
		}
		if a.AvatarURL != "" {
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			s.autoCacheAuthorAvatar(ctx, a)
			cancel()
		}
		return a.ID, true, ""
	default:
		id, err := strconv.ParseInt(r.FormValue("author_id"), 10, 64)
		if err != nil || id == 0 {
			return 0, false, "a " + noun + " needs an author — create one or pick an existing author"
		}
		if _, err := s.store.Authors.ByID(userID, id); err != nil {
			return 0, false, "author not found"
		}
		return id, false, ""
	}
}

// feedEdit is the feed library's edit page, shared by assigned and unassigned
// feeds. Author edit still embeds the same editor for its own feeds.
func (s *Server) feedEdit(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	authorName := ""
	if f.AuthorID != 0 {
		if a, err := s.store.Authors.ByID(u.ID, f.AuthorID); err == nil {
			authorName = a.Name
		}
	}
	unread, _ := s.store.Items.CountUnread(u.ID, f.ID)
	row := s.feedRowFor(u.ID, f, authorName, u.Timezone, unread)
	web.Render(w, r, basePage("edit "+f.Title, u, feedEditPage(u, *s.feedEditorData(u, f), row)))
}

// feedEditFragment returns one feed's editor body for the author edit page's
// lazy feed accordion. Ownership is checked through Feeds.ByID.
func (s *Server) feedEditFragment(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	web.Render(w, r, feedEditorPanel(*s.feedEditorData(u, f)))
}

// feedEditorData assembles the editor for a single feed: its form fields, the
// collections it belongs to, its plugin docs link and its plugin panel. It backs
// the combined author edit page's ?feed= editor.
func (s *Server) feedEditorData(u store.User, f store.Feed) *feedsData {
	floor := s.pollFloorSec(f.FeedURL)
	interval := f.PollIntervalSec
	if floor > interval {
		interval = floor
	}
	form := feedForm{
		ID: f.ID, Title: f.Title, FeedURL: f.FeedURL, HomeURL: f.HomeURL,
		Description: f.Description, AuthorID: f.AuthorID,
		PollIntervalSec: interval, PollIntervalAuto: f.PollIntervalAuto, Enabled: f.Enabled,
		CacheImages: f.CacheImages, CacheForced: s.imageCacheForced(f.FeedURL),
		MinPollIntervalSec: floor,
	}
	var panel *feedPanelData
	if p, ok := s.feedPanel(f, ""); ok {
		panel = &p
	}
	stats, _ := s.store.Items.StatsFeed(u.ID, f.ID)
	return &feedsData{
		Form: form, DocsPlugin: s.pluginDocNameFor(f.FeedURL), Panel: panel,
		NextPageURL: f.NextPageURL, Stats: stats, Timezone: u.Timezone,
		LastError: f.LastError, LastPolledAt: f.LastPolledAt, PluginName: f.PluginName,
	}
}

func (s *Server) feedUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	old, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	back := "/feeds/" + strconv.FormatInt(id, 10) + "/edit"
	if old.AuthorID != 0 {
		back = "/authors/" + strconv.FormatInt(old.AuthorID, 10) + "/edit?feed=" + strconv.FormatInt(id, 10)
	}
	ok, applyErr := s.applyFeedForm(u, old, r.Form)
	if applyErr != nil {
		log.Error("update feed", "feed_id", id, "err", applyErr)
	}
	if r.Header.Get("HX-Request") != "" {
		f, err := s.store.Feeds.ByID(u.ID, id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		editor := s.feedEditorData(u, f)
		switch {
		case applyErr != nil:
			editor.FormError = "could not save this feed"
		case !ok:
			editor.FormError = "title and feed url are required"
		}
		authorName := ""
		if f.AuthorID != 0 {
			if author, err := s.store.Authors.ByID(u.ID, f.AuthorID); err == nil {
				authorName = author.Name
			}
		}
		unread, _ := s.store.Items.CountUnread(u.ID, f.ID)
		status := http.StatusOK
		if editor.FormError != "" {
			status = http.StatusBadRequest
		}
		w.WriteHeader(status)
		row := s.feedRowFor(u.ID, f, authorName, u.Timezone, unread)
		// The library edit page has no accordion summary: swap just the form.
		if strings.Contains(r.Header.Get("HX-Current-URL"), "/feeds/") {
			web.Render(w, r, feedEditorPanel(*editor))
			return
		}
		web.Render(w, r, feedAccordionBody(row, editor))
		return
	}
	if applyErr != nil {
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, back, http.StatusFound)
}

// applyFeedForm persists one feed's settings from form values. It reports ok=false
// when the form is incomplete (a blank title or url), leaving the feed untouched.
func (s *Server) applyFeedForm(u store.User, old store.Feed, form url.Values) (bool, error) {
	id := old.ID
	title := strings.TrimSpace(form.Get("title"))
	feedURL := normalizeURL(form.Get("feed_url"))
	if title == "" || feedURL == "" {
		return false, nil
	}
	interval, _ := strconv.Atoi(form.Get("poll_interval_sec"))
	auto := form.Get("poll_interval_auto") == "1"
	if auto {
		// Adaptive polling owns the interval; keep the stored value.
		interval = old.PollIntervalSec
	}
	// The configured minimum (raised by a plugin floor) wins over a user value
	// below it, so editing a feed cannot undercut its pacing.
	interval = s.clampPollIntervalSec(feedURL, interval)
	homeURL := form.Get("home_url")
	cacheImages := form.Get("cache_images") == "1" || s.imageCacheForced(feedURL)
	if err := s.store.Feeds.Update(u.ID, id, title, feedURL,
		homeURL, "", interval, auto, form.Get("enabled") == "1", cacheImages); err != nil {
		return false, err
	}
	return true, nil
}

// normalizeURL trims s and prepends https:// when no scheme is present, so
// user-entered URLs like "x.com/metruzanca" and "https://x.com/metruzanca"
// are equivalent.
func normalizeURL(s string) string {
	s = strings.TrimSpace(s)
	if s == "" {
		return s
	}
	lower := strings.ToLower(s)
	if strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://") {
		return s
	}
	return "https://" + s
}

// stripWWW removes a leading "www." subdomain from a URL's host, preserving the
// rest of the host's case and any port. Auto-filled urls (the find-author
// preview form's feed/home fields, new-author prefill) are
// cleaned through this so "https://www.example.com" shows up as
// "https://example.com". A URL a plugin owns is exempt: its canonical shape
// (which serves a feed without a redirect) must be preserved, so rewriting it
// would spend a request from the host's tight rate-limit budget. Returns s
// unchanged when it can't be parsed.
func (s *Server) stripWWW(raw string) string {
	if s.urlPolicyKeepsHost(raw) {
		return raw
	}
	return stripWWW(raw)
}

// urlPolicyKeepsHost reports whether a plugin's URL policy keeps the URL's host
// as-is (its canonical form differs from the generic www-stripping). It is how
// the preview form knows not to rewrite a plugin-owned URL.
func (s *Server) urlPolicyKeepsHost(raw string) bool {
	return s.urlPolicyOwned(raw)
}

// urlPolicyOwned reports whether a plugin owns URL rules for raw. A plugin-owned
// page shares its request budget with the feed (a tight anonymous limit), so
// page metadata fetches for icon/avatar discovery must be skipped.
func (s *Server) urlPolicyOwned(raw string) bool {
	if s.plugins == nil || s.plugins.Empty() {
		return false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return false
	}
	return s.plugins.URLPolicy(u) != nil
}

// stripWWW is the plugin-agnostic www-stripper (see Server.stripWWW).
func stripWWW(s string) string {
	u, err := url.Parse(s)
	if err != nil {
		return s
	}
	host := u.Hostname()
	if !strings.HasPrefix(strings.ToLower(host), "www.") || len(host) <= 4 {
		return s
	}
	rest := host[4:]
	if p := u.Port(); p != "" {
		u.Host = net.JoinHostPort(rest, p)
	} else {
		u.Host = rest
	}
	return u.String()
}

// purgeObjects deletes the given object-storage keys, best-effort. A flaky
// store must never block a feed/account mutation that already committed.
func (s *Server) purgeObjects(ctx context.Context, keys []string) {
	for _, k := range keys {
		if err := s.files.Delete(ctx, k); err != nil {
			log.Warn("purge object", "key", k, "err", err)
		}
	}
}

func (s *Server) feedDelete(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	cacheKeys, err := s.store.Feeds.Delete(u.ID, id)
	if err != nil {
		log.Error("delete feed", "err", err)
		http.Error(w, "delete failed", http.StatusInternalServerError)
		return
	}
	s.purgeObjects(r.Context(), cacheKeys)
	// When the user opted in and a plugin manages this feed, delete the remote
	// feed too. Best-effort, after the local delete: a remote failure must not
	// block removing the feed from nanoflux, so it is only logged.
	if deleteRemoteRequested(r, id) {
		if fa, pf := s.feedAdmin(f.FeedURL); fa != nil {
			if _, err := fa.Action(r.Context(), pluginapi.FeedActionRequest{
				FeedURL: f.FeedURL, Action: "delete",
			}, s.pluginHosts.For(pf)); err != nil {
				log.Error("delete remote feed", "feed_id", id, "err", err)
			}
		}
	}
	back := "/feeds"
	if f.AuthorID != 0 {
		back = "/authors/" + strconv.FormatInt(f.AuthorID, 10)
	}
	http.Redirect(w, r, back, http.StatusSeeOther)
}

func (s *Server) feedRefresh(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// Respect a rate-limit backoff: don't re-hit a host that asked us to wait.
	// The row already shows the retry deadline, so a click during the window is
	// a no-op rather than another 429.
	newItems := 0
	if (!cooling(f.NextPollAt) || f.NextPollScheduled) && s.poller != nil {
		// A manual refresh is a user action, not a page render: do not tie the
		// fetch to the request context. Navigating away or htmx aborting the
		// request would otherwise cancel an in-flight plugin login/fetch and
		// record a bogus "context canceled" poll error on the feed.
		pollCtx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), 30*time.Second)
		defer cancel()
		if n, err := s.poller.PollOne(pollCtx, f); err != nil {
			log.Error("refresh feed", "feed_id", id, "err", err)
		} else {
			newItems = n
		}
		f, _ = s.store.Feeds.ByID(u.ID, id)
	}
	unread, _ := s.store.Items.CountUnread(u.ID, id)
	authorName := ""
	if f.AuthorID != 0 {
		if author, err := s.store.Authors.ByID(u.ID, f.AuthorID); err == nil {
			authorName = author.Name
		}
	}
	row := s.feedRowFor(u.ID, f, authorName, u.Timezone, unread)
	// A refresh that stored new posts also updates the author page's item list
	// (the feed "on the author"), so the new posts appear without a reload. Only
	// when the visitor is on this feed's author page: the list is rebuilt from
	// htmx's HX-Current-URL so its view, sort, feed filter and tag filters are
	// preserved rather than reset. The row is the primary swap; the list rides
	// along as an out-of-band swap.
	if newItems > 0 {
		if scoped, ok := s.authorScopedFromCurrentURL(u.ID, u.Timezone, r, f.AuthorID); ok {
			web.Render(w, r, templ.Join(FeedRow(row), ScopedItems(scoped)))
			return
		}
	}
	web.Render(w, r, FeedRow(row))
}

// authorScopedFromCurrentURL rebuilds the author page's current scoped item list
// from htmx's HX-Current-URL, so a manual refresh can out-of-band replace the
// list the visitor is looking at (honoring its view, sort, feed filter and tag
// filters) instead of resetting it to the default. ok is false when the current
// page is not this author's page, so no list is swapped (e.g. a refresh from the
// feed settings page or a collection).
func (s *Server) authorScopedFromCurrentURL(userID int64, tz string, r *http.Request, authorID int64) (scopedItemsData, bool) {
	raw := r.Header.Get("HX-Current-URL")
	if raw == "" {
		return scopedItemsData{}, false
	}
	u, err := url.Parse(raw)
	if err != nil {
		return scopedItemsData{}, false
	}
	if u.Path != "/authors/"+strconv.FormatInt(authorID, 10) {
		return scopedItemsData{}, false
	}
	view, viewID := authorViewStateValues(u.Query())
	sort := itemSortFromParam(u.Query().Get("sort"))
	filters := s.authorFilters(userID, authorID, filtersFromValues(u.Query()))
	scoped, ok := s.authorScopedItems(userID, authorID, view, sort, tz, filters, viewID)
	if !ok {
		return scopedItemsData{}, false
	}
	scoped.SwapOOB = true
	return scoped, true
}

// cooling reports whether a feed's stored NextPollAt is in the future, i.e. the
// host asked us to wait after a rate limit. An empty or unparseable value means
// not cooling.
func cooling(nextPollAt string) bool {
	if nextPollAt == "" {
		return false
	}
	t, err := db.ParseTime(nextPollAt)
	if err != nil {
		return false
	}
	return time.Now().Before(t)
}

// feedOlder fetches the next page of a paginated feed ("load older items") and
// re-renders the control in the feed's settings panel. The response reports how
// many items and unread the load produced, or an error when the fetch fails, so
// a click always gives visible feedback.
func (s *Server) feedOlder(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data := s.feedHistoryData(u.ID, f, u.Timezone)
	renderCard := func(status int) {
		if status != http.StatusOK {
			w.WriteHeader(status)
		}
		web.Render(w, r, feedHistoryCard(data))
	}
	if f.NextPageURL == "" {
		// History already exhausted: keep "full history loaded" without an error.
		renderCard(http.StatusOK)
		return
	}
	if s.poller == nil {
		data.Err = "could not load older items"
		renderCard(http.StatusBadRequest)
		return
	}
	newItems, _, err := s.poller.PollOlder(r.Context(), f)
	if err != nil {
		log.Error("load older items", "feed_id", id, "err", err)
		data.Err = "could not load older items"
		renderCard(http.StatusBadRequest)
		return
	}
	if newItems > 0 {
		log.Info("loaded older items", "feed_id", id, "new_items", newItems)
	}
	// Re-read the feed and its stats: PollOlder advanced (or cleared) the
	// next-page cursor and the load changed the counts and oldest post.
	f, err = s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	data = s.feedHistoryData(u.ID, f, u.Timezone)
	data.Message = "loaded " + strconv.Itoa(newItems) + " items · " + strconv.Itoa(data.Unread) + " unread"
	// A request from the feed page carries the list query, so refresh the list
	// out of band with the new entries; the feed editor has no item list.
	if r.URL.Query().Get("tab") != "" {
		scoped := s.feedScopedItems(u.ID, f, itemsView(r), itemSortOf(r), u.Timezone, filtersFromRequest(r))
		scoped.SwapOOB = true
		web.Render(w, r, templ.Join(feedHistoryCard(data), ScopedItems(scoped)))
		return
	}
	renderCard(http.StatusOK)
}

// feedHistoryData assembles a feed's history card data (counts, oldest post and
// the older-history cursor).
func (s *Server) feedHistoryData(userID int64, f store.Feed, tz string) feedHistoryData {
	stats, _ := s.store.Items.StatsFeed(userID, f.ID)
	return feedHistoryData{
		FeedID: f.ID, Unread: stats.Unread, Read: stats.Read,
		OldestAt: stats.FirstAt, Timezone: tz, NextPageURL: f.NextPageURL,
	}
}

// feedToggle pauses or resumes a feed's polling and re-renders its row.
func (s *Server) feedToggle(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Feeds.SetEnabled(u.ID, id, !f.Enabled); err != nil {
		log.Error("toggle feed", "feed_id", id, "err", err)
		http.Error(w, "toggle failed", http.StatusInternalServerError)
		return
	}
	f.Enabled = !f.Enabled
	unread, _ := s.store.Items.CountUnread(u.ID, id)
	author, _ := s.store.Authors.ByID(u.ID, f.AuthorID)
	web.Render(w, r, FeedRow(s.feedRowFor(u.ID, f, author.Name, u.Timezone, unread)))
}

// feedClearError clears a feed's stored poll error from the feed editor. It
// removes the error block being swapped and empties the accordion summary's
// error badge out of band, so a paused feed stops showing a failure it cannot
// retry. Unsaved edits on the rest of the page are left alone.
func (s *Server) feedClearError(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Feeds.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Feeds.ClearError(u.ID, id); err != nil {
		log.Error("clear feed error", "feed_id", id, "err", err)
		http.Error(w, "clear failed", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	fmt.Fprintf(w, `<span id="feed-error-badge-%d" hx-swap-oob="true"></span><span hidden></span>`, id)
}

// feedRank sets a feed's magic-sort manual lever (-1 lowered, 0 neutral, +1
// raised) from the algorithm editor and re-renders just its control.
func (s *Server) feedRank(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	f, err := s.store.Feeds.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rank, _ := strconv.Atoi(r.FormValue("rank"))
	if rank < -1 {
		rank = -1
	} else if rank > 1 {
		rank = 1
	}
	if err := s.store.Feeds.SetRank(u.ID, id, rank); err != nil {
		log.Error("set feed rank", "feed_id", id, "err", err)
		http.Error(w, "could not set rank", http.StatusInternalServerError)
		return
	}
	web.Render(w, r, rankControl(f.ID, rank))
}

// favoritesAlgorithmPage is the magic-sort editor: every feed with its favorite
// count (the taste signal) and a manual raise/lower control. It makes the
// ranking transparent and adjustable, so the "magic" never feels arbitrary.
func (s *Server) favoritesAlgorithmPage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	rows, _ := s.store.Feeds.ListWithFavorites(u.ID)
	web.Render(w, r, basePage("favorites algorithm", u, favoritesAlgorithmPage(u, algorithmData{Rows: rows})))
}

func (s *Server) authors(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	rows := s.authorRows(u.ID, u.Timezone)
	// Default sort is most unread first (the sort picker's default); app.js
	// reorders client-side once the user picks another mode. Ties break by name
	// so the order is stable.
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Unread != rows[j].Unread {
			return rows[i].Unread > rows[j].Unread
		}
		return rows[i].Name < rows[j].Name
	})
	web.Render(w, r, basePage("authors", u, authorsPage(u, authorsData{
		Rows: rows, InboxUnread: navCountsFrom(r.Context()).Unread,
	})))
}

// authorRows returns the author index's rows. Feed and view counts and the
// taste signal are read live; unread counts come from the per-user
// authorUnreadCache and may lag by up to authorUnreadTTL.
func (s *Server) authorRows(userID int64, tz string) []authorRow {
	rows, _ := s.store.Authors.ListWithFeedCount(userID)
	viewCounts := s.savedViewCountsByAuthor(userID)
	counts, ok := s.authorUnread.get(userID, tz)
	if !ok {
		counts = s.computeAuthorUnread(userID)
		s.authorUnread.set(userID, tz, counts)
	}
	out := make([]authorRow, 0, len(rows))
	for _, r := range rows {
		out = append(out, authorRow{
			Author: r.Author, FeedCount: r.FeedCount, ViewCount: viewCounts[r.ID],
			Unread: counts[r.ID], Taste: authorTaste(r.MaxRank, r.FavCount),
		})
	}
	return out
}

// computeAuthorUnread is the slow path behind authorRows. It starts from the
// member-feed counts the nav middleware already computed and overrides every
// claiming author with its derived claim count. A claim count is the author's
// full page scope (member feeds with rules plus views), so the author index no
// longer runs one UNION ALL scope per view-bearing author.
func (s *Server) computeAuthorUnread(userID int64) map[int64]int {
	counts := map[int64]int{}
	if cached, ok := s.navCounts.byAuthor(userID); ok {
		counts = make(map[int64]int, len(cached))
		for id, n := range cached {
			counts[id] = n
		}
	} else if live, err := s.store.Items.UnreadCountsByAuthor(userID); err == nil {
		counts = live
	}
	claims, err := s.store.Items.UnreadCountsByClaims(userID)
	if err != nil {
		return counts
	}
	for authorID, n := range claims {
		counts[authorID] = n
	}
	return counts
}

// authorTaste builds the author index's magic-sort key: raised authors rank
// above neutral above lowered, and within a tier the author with more
// favorites ranks higher. Kept in one place so the client sort and any server
// tie-break agree.
func authorTaste(maxRank, favCount int) int {
	tier := 1 // neutral
	if maxRank > 0 {
		tier = 2 // raised: the author has at least one raised feed
	} else if maxRank < 0 {
		tier = 0 // lowered: every feed is lowered
	}
	return tier*1_000_000_000 + favCount
}

func (s *Server) authorCreate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	if err := r.ParseForm(); err != nil {
		writeFormError(w, r, "add-author-error", "could not create author")
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		writeFormError(w, r, "add-author-error", "name is required")
		return
	}
	a, err := s.store.Authors.Create(u.ID, name, r.FormValue("avatar_url"), r.FormValue("description"))
	if err != nil {
		log.Error("create author", "err", err)
		writeFormError(w, r, "add-author-error", "could not create author")
		return
	}
	if r.FormValue("is_aggregator") == "1" {
		if err := s.store.Authors.SetAggregator(u.ID, a.ID, true); err != nil {
			log.Error("set new author aggregator", "author_id", a.ID, "err", err)
		}
	}
	s.reconcileAuthorLinks(u.ID, a.ID, r)
	if a.AvatarURL != "" {
		ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
		s.autoCacheAuthorAvatar(ctx, a)
		cancel()
	}
	// A standalone author has no feeds yet, so land on the new author's page
	// where feeds can be added.
	w.Header().Set("HX-Redirect", "/authors/"+strconv.FormatInt(a.ID, 10))
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) authorPage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.store.Authors.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	rows, err := s.feedRowsForAuthor(u.ID, id, u.Timezone)
	if err != nil {
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	links, _ := s.store.AuthorLinks.ListByAuthor(u.ID, id)
	icons := s.authorLinkIcons(r.Context(), links)
	filters := s.authorFilters(u.ID, id, filtersFromRequest(r))
	tab, viewID := authorViewState(r)
	scoped, ok := s.authorScopedItems(u.ID, id, tab, itemSortOf(r), u.Timezone, filters, viewID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	statsFilter := store.ItemFilter{AuthorID: id, Views: s.authorStoreViewFilters(u.ID, id, u.Timezone)}
	// The unfiltered, view-less page already computed this aggregate for its tab
	// counts; only the other scopes need a separate author-level stats read.
	stats := scoped.Stats
	if viewID != 0 || len(filters) > 0 {
		stats, _ = s.store.Items.StatsFilter(u.ID, statsFilter)
	}
	stats.Storage, _ = s.store.Items.StorageByAuthor(u.ID, id)
	frequency := ""
	if times, err := s.store.Items.RecentTimesFilter(u.ID, statsFilter, 30); err == nil {
		if gap, ok := web.AverageGapSeconds(times); ok {
			frequency = web.PostFrequency(gap)
		}
	}
	// The header's "mark all read" is always shown and honors the active
	// show/hide filters and selected view, so it marks exactly the unread items
	// the list shows.
	markAll := markAllReadData{
		Action: authorReadAllURL(id, filters, viewID),
		Unread: scoped.UnreadCount,
	}
	views := s.savedViewsForAuthor(u.ID, id, u.Timezone)
	collections, _ := s.store.Collections.ListForAuthor(u.ID, id)
	web.Render(w, r, basePage(a.Name, u, authorPage(u, authorData{
		Author: a, Rows: rows, Views: views, Links: links,
		LinkIcons: icons,
		Scoped:    scoped, Collections: collections,
		Stats: stats, Frequency: frequency, Timezone: u.Timezone,
		MarkAll: markAll,
	})))
}

// authorLinks loads an author's external bookmarks for the edit form.
func (s *Server) authorLinks(userID, authorID int64) []store.AuthorLink {
	links, _ := s.store.AuthorLinks.ListByAuthor(userID, authorID)
	return links
}

// reconcileAuthorLinks applies the edit form's link rows: each row is a
// link_id plus link_label/link_url. A row with an id updates the existing link;
// a row with no id creates a new one; a row whose url is blank/invalid deletes
// its link. Any existing link whose id is not submitted was removed from the
// form (its ✕ took it out of the DOM), so it is deleted too. A "links_present"
// marker guards the lot: a post without the link fields (e.g. an API client)
// leaves the links untouched.
func (s *Server) reconcileAuthorLinks(userID, authorID int64, r *http.Request) {
	if r.FormValue("links_present") == "" {
		return
	}
	existing, _ := s.store.AuthorLinks.ListByAuthor(userID, authorID)
	ids := r.Form["link_id"]
	labels := r.Form["link_label"]
	urls := r.Form["link_url"]
	kept := make(map[int64]bool, len(ids))
	for i := range urls {
		var id int64
		if i < len(ids) {
			id, _ = strconv.ParseInt(ids[i], 10, 64)
		}
		var label string
		if i < len(labels) {
			label = strings.TrimSpace(labels[i])
		}
		linkURL := normalizeURL(urls[i])
		valid := linkURL != "" && invalidURL(linkURL) == ""
		if id == 0 {
			if valid {
				if _, err := s.store.AuthorLinks.Create(userID, authorID, label, linkURL); err != nil {
					log.Error("create author link", "err", err)
				}
			}
			continue
		}
		kept[id] = true
		if !valid {
			if err := s.store.AuthorLinks.Delete(userID, id); err != nil && err != store.ErrNotFound {
				log.Error("delete author link", "link_id", id, "err", err)
			}
			continue
		}
		if err := s.store.AuthorLinks.Update(userID, id, label, linkURL); err != nil && err != store.ErrNotFound {
			log.Error("update author link", "link_id", id, "err", err)
		}
	}
	for _, e := range existing {
		if kept[e.ID] {
			continue
		}
		if err := s.store.AuthorLinks.Delete(userID, e.ID); err != nil && err != store.ErrNotFound {
			log.Error("delete removed author link", "link_id", e.ID, "err", err)
		}
	}
}

// authorRulesToFilters converts stored author rules to the shared HTTP filter
// rows, validating feed values against the author and filling display labels.
func (s *Server) authorRulesToFilters(userID, authorID int64, rules []store.FilterRule) listFilters {
	fs := make(listFilters, 0, len(rules))
	for _, r := range rules {
		fs = append(fs, listFilter{
			Kind: r.Kind, Action: r.Action, Combine: r.Combine,
			Values: append([]string(nil), r.Values...), Labels: append([]string(nil), r.Values...),
		})
	}
	return s.validateAuthorRules(userID, authorID, fs)
}

// validateAuthorRules drops stale/foreign feed and author values and labels
// those rows. Unlike authorFilters it keeps feed rows for a single-feed author:
// a persistent rule may intentionally target that feed. Author rows are
// validated against every author the user owns, since the kind matches an item
// seen through a selected author's feeds.
func (s *Server) validateAuthorRules(userID, authorID int64, fs listFilters) listFilters {
	if len(fs) == 0 {
		return nil
	}
	feeds, _ := s.store.Feeds.ListByAuthor(userID, authorID)
	titles := make(map[int64]string, len(feeds))
	for _, feed := range feeds {
		titles[feed.ID] = feed.Title
	}
	authors, _ := s.store.Authors.List(userID)
	names := make(map[int64]string, len(authors))
	for _, a := range authors {
		names[a.ID] = a.Name
	}
	out := make(listFilters, 0, len(fs))
	for _, f := range fs {
		// Time windows are transient list filters; they are never persisted as
		// author rules, so a crafted submission is dropped here.
		if f.isTime() {
			continue
		}
		if f.isFeed() {
			values := make([]string, 0, len(f.Values))
			for _, value := range f.Values {
				id, _ := strconv.ParseInt(value, 10, 64)
				if _, ok := titles[id]; ok {
					values = append(values, value)
				}
			}
			if len(values) == 0 {
				continue
			}
			f.Values = values
		}
		if f.isAuthor() {
			values := make([]string, 0, len(f.Values))
			for _, value := range f.Values {
				id, _ := strconv.ParseInt(value, 10, 64)
				if _, ok := names[id]; ok {
					values = append(values, value)
				}
			}
			if len(values) == 0 {
				continue
			}
			f.Values = values
		}
		out = append(out, f)
	}
	return filterAuthorNames(filterFeedTitles(normalizeFilters(out), titles), names)
}

// authorFilterPreview renders the draft allow/block result for the author
// settings card. It reads the submitted rows and never persists anything.
func (s *Server) authorFilterPreview(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Authors.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	filters := s.validateAuthorRules(u.ID, id, filtersFromValues(r.Form))
	tagGroups, feedGroups, authorGroups, _ := filters.storeGroups()
	preview, err := s.store.Items.PreviewAuthorFilters(u.ID, id, tagGroups, feedGroups, authorGroups, 5)
	if err != nil {
		log.Error("author filter preview", "author_id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	web.Render(w, r, authorFilterPreviewFragment(preview))
}

// authorFilters validates and labels author-page filters. Feed rows must name a
// feed the page can actually show: the author's own feeds, or any feed reachable
// through an assigned view. With a single available feed, feed filters are
// redundant and dropped (the feed kind is not offered).
func (s *Server) authorFilters(userID, authorID int64, filters listFilters) listFilters {
	if len(filters) == 0 {
		return nil
	}
	feeds, _ := s.store.Feeds.ListByAuthor(userID, authorID)
	titles := make(map[int64]string, len(feeds))
	for _, feed := range feeds {
		titles[feed.ID] = feed.Title
	}
	// A view-backed author page can filter by feeds the views select from, not
	// just the author's own feeds.
	if s.authorHasViews(userID, authorID) {
		all, _ := s.store.Feeds.List(userID)
		for _, feed := range all {
			titles[feed.ID] = feed.Title
		}
	}
	authors, _ := s.store.Authors.List(userID)
	names := make(map[int64]string, len(authors))
	for _, a := range authors {
		names[a.ID] = a.Name
	}
	out := make(listFilters, 0, len(filters))
	for _, f := range filters {
		if f.isFeed() {
			if len(titles) <= 1 {
				continue
			}
			values := make([]string, 0, len(f.Values))
			for _, value := range f.Values {
				id, _ := strconv.ParseInt(value, 10, 64)
				if _, ok := titles[id]; ok {
					values = append(values, value)
				}
			}
			if len(values) == 0 {
				continue
			}
			f.Values = values
		}
		if f.isAuthor() {
			values := make([]string, 0, len(f.Values))
			for _, value := range f.Values {
				id, _ := strconv.ParseInt(value, 10, 64)
				if _, ok := names[id]; ok {
					values = append(values, value)
				}
			}
			if len(values) == 0 {
				continue
			}
			f.Values = values
		}
		out = append(out, f)
	}
	return filterAuthorNames(filterFeedTitles(normalizeFilters(out), titles), names)
}

// authorHasViews reports whether an author has at least one usable view.
func (s *Server) authorHasViews(userID, authorID int64) bool {
	views, _ := s.store.SavedViews.ListByAuthor(userID, authorID)
	for _, v := range views {
		if len(s.savedViewFilters(userID, filtersFromParams(v.Filters))) > 0 {
			return true
		}
	}
	return false
}

// authorScopedItems loads one item list (unread/read/favorites) for an author
// plus the counts that drive the tabs. The author's own feeds are ORed with the
// views assigned to them; a selected view narrows the list to just that view.
// The bool is false when viewID is not an assigned view of this author.
func (s *Server) authorScopedItems(userID, authorID int64, view string, sort itemSort, tz string, filters listFilters, viewID int64) (scopedItemsData, bool) {
	// An author page is a time-ordered list: the taste and momentum sorts only
	// make sense across authors (and are offered on the global list and
	// collections), so a momentum/magic request here falls back to newest.
	sorts := sortsTime
	sort = sorts.coerce(sort)
	scopeAuthor, scopeViews, unclaimed, ok := s.authorScope(userID, authorID, viewID, tz)
	if !ok {
		return scopedItemsData{}, false
	}
	pageFilter := scopedFilter(view, sort, 0, scopeAuthor, 0, filters, tz)
	pageFilter.Views = scopeViews
	pageFilter.UnclaimedOnly = unclaimed
	items, more, _ := s.store.Items.ListPage(userID, pageFilter)
	// The card names the page author, not the feed's earliest member author or a
	// claiming author from another stream.
	if a, err := s.store.Authors.ByID(userID, authorID); err == nil {
		for i := range items {
			items[i].AuthorID = authorID
			items[i].AuthorName = a.Name
		}
	}
	tagScope := store.ItemFilter{AuthorID: scopeAuthor, Views: scopeViews, UnclaimedOnly: unclaimed}
	// The common page (no transient filters, no selected view) can take its tab
	// counts from the same aggregate the stats card needs. Everything else runs
	// one combined tab count instead of three separate ones.
	var (
		stats              store.AuthorItemStats
		unread, read, favs int
		filtered           int
	)
	if viewID == 0 && len(filters) == 0 {
		stats, _ = s.store.Items.StatsFilter(userID, tagScope)
		unread, read, favs = stats.Unread, stats.Read, stats.Favorites
	} else {
		tabsFilter := pageFilter
		tabsFilter.UnreadOnly, tabsFilter.ReadOnly = false, false
		tabsFilter.FavoritesOnly, tabsFilter.BookmarksOnly = false, false
		tabsFilter.BeforeID, tabsFilter.AfterID = 0, 0
		tabsFilter.Ascending, tabsFilter.Magic = false, false
		tabsFilter.Momentum = false
		tabsFilter.Limit, tabsFilter.Offset = 0, 0
		tabs, _ := s.store.Items.CountTabsFilter(userID, tabsFilter)
		unread, read, favs = tabs.Unread, tabs.Read, tabs.Favorites
	}
	base := "/authors/" + strconv.FormatInt(authorID, 10)
	itemsBase := filters.appendFilters(scopedViewQueryFor(base+"/items", view, viewID) + "&sort=" + sort.param())
	cats, _ := s.store.Items.ListCategoriesFilter(userID, tagScope)
	feedOpts := s.authorFeedOptions(userID, authorID, len(scopeViews) > 0)
	if len(filters) > 0 {
		// The active tab's count is already the filtered count; do not re-count
		// the same predicate.
		switch view {
		case "read":
			filtered = read
		case "favorites":
			filtered = favs
		default:
			filtered = unread
		}
	}
	viewName := ""
	if viewID > 0 {
		if v, err := s.store.SavedViews.ByID(userID, viewID); err == nil {
			viewName = v.Title
		}
	}
	return scopedItemsData{
		Path: base, ItemsPath: base + "/items", View: view, Sort: sort, Sorts: sorts,
		UnreadCount: unread, ReadCount: read, Items: withTZ(tz, dedupItems(items)),
		More: pageCursorFor(itemsBase, items, more, sort, 0), HideAuthor: true,
		Mode: s.store.ViewPrefs.Mode(userID, base), FavTab: favs > 0 || view == "favorites", FavCount: favs,
		Filters: filters, FilteredCount: filtered, TagOptions: tagItems(cats), TagCounts: cats, FeedOptions: feedOpts,
		AuthorOptions: s.authorOptions(userID),
		ScopeAuthorID: authorID, ViewID: viewID, ViewName: viewName, Stats: stats,
	}, true
}

// globalScopedItems loads one item list across every feed for /search. It has
// the same unread/read/favorites tabs, sort, filters and display mode as an
// author's item list, but no author or collection scope.
func (s *Server) globalScopedItems(userID int64, view string, sort itemSort, tz string, filters listFilters) scopedItemsData {
	sorts := unreadSorts(view)
	sort = sorts.coerce(sort)
	items, more, _ := s.store.Items.ListPage(userID, scopedFilter(view, sort, 0, 0, 0, filters, tz))
	tabs, _ := s.store.Items.CountTabsFilter(userID, filterScope(store.ItemFilter{}, filters, tz))
	cats, _ := s.store.Items.ListUserCategories(userID, false)
	feeds, _ := s.store.Feeds.ListWithUnread(userID)
	base := "/search"
	itemsBase := filters.appendFilters(scopedViewQueryFor(base+"/items", view, 0) + "&sort=" + sort.param())
	filtered := 0
	if len(filters) > 0 {
		switch view {
		case "read":
			filtered = tabs.Read
		case "favorites":
			filtered = tabs.Favorites
		default:
			filtered = tabs.Unread
		}
	}
	return scopedItemsData{
		Path: base, ItemsPath: base + "/items", View: view, Sort: sort, Sorts: sorts,
		UnreadCount: tabs.Unread, ReadCount: tabs.Read,
		Items:  withTZ(tz, dedupItems(items)),
		More:   pageCursorFor(itemsBase, items, more, sort, 0),
		Mode:   s.store.ViewPrefs.Mode(userID, base),
		FavTab: true, FavCount: tabs.Favorites,
		Filters: filters, FilteredCount: filtered,
		TagOptions: tagItems(cats), FeedOptions: groupedFeedItems(groupFeedsByAuthor(feeds)),
		AuthorOptions: s.authorOptions(userID),
	}
}

// searchPage is the global, all-feeds item browser. It is deliberately not a
// full-text search: it exposes the same tabs, sort and filter recipe as an
// author page without requiring a saved view.
func (s *Server) searchPage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	web.Render(w, r, basePage("search", u, searchPage(s.globalScopedItems(
		u.ID, itemsView(r), itemSortOf(r), u.Timezone, filtersFromRequest(r),
	))))
}

// searchItems serves a "load more" page or the whole scoped fragment for
// /search, mirroring authorItems.
func (s *Server) searchItems(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	view := itemsView(r)
	sort := unreadSorts(view).coerce(itemSortOf(r))
	filters := filtersFromRequest(r)
	if cursor := cursorID(r, sort); cursor > 0 {
		items, more, err := s.store.Items.ListPage(u.ID, scopedFilter(view, sort, cursor, 0, 0, filters, u.Timezone))
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		base := filters.appendFilters(scopedViewQueryFor("/search/items", view, 0) + "&sort=" + sort.param())
		web.Render(w, r, ItemsPage(withTZ(u.Timezone, dedupItems(items)), pageCursorFor(base, items, more, sort, int(cursor)), false, view == "unread"))
		return
	}
	web.Render(w, r, ScopedItems(s.globalScopedItems(u.ID, view, sort, u.Timezone, filters)))
}

// authorScope resolves the store scope for an author page: the author's feeds
// plus all usable views, or just one selected view.
func (s *Server) authorScope(userID, authorID, viewID int64, tz string) (scopeAuthor int64, views []store.ViewFilter, unclaimed bool, ok bool) {
	a, err := s.store.Authors.ByID(userID, authorID)
	if err != nil {
		return 0, nil, false, false
	}
	if viewID > 0 {
		vf, found := s.authorStoreViewFilter(userID, authorID, viewID, tz)
		if !found {
			return 0, nil, false, false
		}
		return 0, []store.ViewFilter{vf}, a.IsAggregator, true
	}
	return authorID, s.authorStoreViewFilters(userID, authorID, tz), a.IsAggregator, true
}

// authorFeedOptions maps the feeds offered by the author filter modal. When the
// scope includes views it offers every feed, since view items can come from any
// feed the views select; otherwise it stays on the author's own feeds.
func (s *Server) authorFeedOptions(userID, authorID int64, all bool) []comboItem {
	var out []comboItem
	if all {
		feeds, _ := s.store.Feeds.ListWithUnread(userID)
		for _, f := range feeds {
			out = append(out, comboItem{Value: strconv.FormatInt(f.Feed.ID, 10), Label: f.Feed.Title})
		}
		return out
	}
	feeds, _ := s.store.Feeds.ListByAuthorWithUnread(userID, authorID)
	for _, f := range feeds {
		out = append(out, comboItem{Value: strconv.FormatInt(f.Feed.ID, 10), Label: f.Feed.Title})
	}
	return out
}

func (s *Server) authorItems(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	view, viewID := authorViewState(r)
	sort := sortsTime.coerce(itemSortOf(r))
	filters := s.authorFilters(u.ID, id, filtersFromRequest(r))
	scopeAuthor, scopeViews, unclaimed, ok := s.authorScope(u.ID, id, viewID, u.Timezone)
	if !ok {
		http.NotFound(w, r)
		return
	}
	if cursor := cursorID(r, sort); cursor > 0 {
		f := scopedFilter(view, sort, cursor, scopeAuthor, 0, filters, u.Timezone)
		f.Views = scopeViews
		f.UnclaimedOnly = unclaimed
		items, more, err := s.store.Items.ListPage(u.ID, f)
		if err != nil {
			http.Error(w, "internal error", http.StatusInternalServerError)
			return
		}
		if a, err := s.store.Authors.ByID(u.ID, id); err == nil {
			for i := range items {
				items[i].AuthorID = id
				items[i].AuthorName = a.Name
			}
		}
		base := filters.appendFilters(scopedViewQueryFor("/authors/"+strconv.FormatInt(id, 10)+"/items", view, viewID) + "&sort=" + sort.param())
		web.Render(w, r, ItemsPage(withTZ(u.Timezone, dedupItems(items)), pageCursorFor(base, items, more, sort, int(cursor)), true, view == "unread"))
		return
	}
	scoped, ok := s.authorScopedItems(u.ID, id, view, sort, u.Timezone, filters, viewID)
	if !ok {
		http.NotFound(w, r)
		return
	}
	web.Render(w, r, ScopedItems(scoped))
}

// feedRowFor builds a single feed card row with its collection tags and cached
// media, for the feed row fragments the add/refresh/toggle handlers render.
func (s *Server) feedRowFor(userID int64, f store.Feed, authorName, tz string, unread int) feedRow {
	storage, _ := s.store.Items.StorageByFeed(f.ID)
	return feedRow{
		Feed: f, AuthorName: authorName, Unread: unread, Timezone: tz,
		Storage: storage,
	}
}

// authorFeedURL is the author page scoped to a single feed. It returns "" when
// the author is unknown, so callers fall back to /feeds/{id}.
func authorFeedURL(authorID, feedID int64) string {
	if authorID == 0 {
		return ""
	}
	return "/authors/" + strconv.FormatInt(authorID, 10) + "?feed=" + strconv.FormatInt(feedID, 10)
}

// authorTagHref is the author page filtered to one tag, for the item modal's
// tag chips. It returns "" when the author is unknown (a saved page).
func authorTagHref(authorID int64, tag string) string {
	if authorID == 0 {
		return ""
	}
	return "/authors/" + strconv.FormatInt(authorID, 10) + "?tags=" + url.QueryEscape(tag)
}

// feedIconURL is the URL a feed's source icon is looked up from: its home page,
// falling back to the feed URL. Some feed URLs (API endpoints, scrape targets,
// ...) have no favicon while the home page does.
func feedIconURL(f store.Feed) string {
	if strings.TrimSpace(f.HomeURL) != "" {
		return f.HomeURL
	}
	return f.FeedURL
}

// itemIconURL is feedIconURL for an item's joined feed.
func itemIconURL(it store.ItemWithFeed) string {
	if strings.TrimSpace(it.FeedHomeURL) != "" {
		return it.FeedHomeURL
	}
	return it.FeedURL
}

func (s *Server) feedRowsForAuthor(userID, authorID int64, tz string) ([]feedRow, error) {
	rows, err := s.store.Feeds.ListByAuthorWithUnread(userID, authorID)
	if err != nil {
		return nil, err
	}
	// Count with the same predicate the feed-scoped list uses: the author's
	// rules apply to items reached through the feed's membership, and a
	// cross-feed post owned by another author must not leak into the badge. One
	// grouped query covers every feed, instead of a count per card.
	views := s.authorStoreViewFilters(userID, authorID, tz)
	a, _ := s.store.Authors.ByID(userID, authorID)
	unreadByFeed, _ := s.store.Items.UnreadCountsByFeedScope(userID, authorID, views, a.IsAggregator)
	out := make([]feedRow, 0, len(rows))
	for _, r := range rows {
		storage, _ := s.store.Items.StorageByFeed(r.Feed.ID)
		out = append(out, feedRow{
			Feed: r.Feed, AuthorName: r.AuthorName, Unread: unreadByFeed[r.Feed.ID], Timezone: tz,
			Storage: storage,
		})
	}
	return out, nil
}

func (s *Server) authorEdit(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.store.Authors.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	links, _ := s.store.AuthorLinks.ListByAuthor(u.ID, a.ID)
	feeds, _ := s.feedRowsForAuthor(u.ID, a.ID, u.Timezone)
	views := s.savedViewsForAuthor(u.ID, a.ID, u.Timezone)
	var editor *feedsData
	if fid, err := strconv.ParseInt(r.URL.Query().Get("feed"), 10, 64); err == nil && fid != 0 {
		if f, err := s.store.Feeds.ByID(u.ID, fid); err == nil && s.store.Feeds.IsAuthorOfFeed(u.ID, f.ID, a.ID) {
			editor = s.feedEditorData(u, f)
		}
	}
	var viewEditor *savedViewForm
	if vid, err := strconv.ParseInt(r.URL.Query().Get("view"), 10, 64); err == nil && vid != 0 {
		if v, err := s.store.SavedViews.ByID(u.ID, vid); err == nil && v.AuthorID == a.ID {
			form := s.viewEditorData(u, v)
			viewEditor = &form
		}
	}
	rules, _ := s.store.AuthorFilters.List(u.ID, a.ID)
	ruleFilters := s.authorRulesToFilters(u.ID, a.ID, rules)
	tagGroups, feedGroups, authorGroups, _ := ruleFilters.storeGroups()
	preview, _ := s.store.Items.PreviewAuthorFilters(u.ID, a.ID, tagGroups, feedGroups, authorGroups, 5)
	viewsForTags := s.authorStoreViewFilters(u.ID, a.ID, u.Timezone)
	cats, _ := s.store.Items.ListCategoriesFilter(u.ID, store.ItemFilter{AuthorID: a.ID, Views: viewsForTags, UnclaimedOnly: a.IsAggregator})
	feedOpts := make([]comboItem, 0, len(feeds))
	for _, f := range feeds {
		feedOpts = append(feedOpts, comboItem{Value: strconv.FormatInt(f.ID, 10), Label: f.Title})
	}
	allCollections, _ := s.store.Collections.List(u.ID)
	collectionIDs, _ := s.store.Collections.CollectionIDsForAuthor(u.ID, a.ID)
	allFeeds, _ := s.store.Feeds.ListWithUnread(u.ID)
	orphanFeeds, _ := s.store.Feeds.OrphanedByAuthor(u.ID, a.ID)
	feedChoices := make([]comboItem, 0, len(allFeeds))
	for _, f := range allFeeds {
		feedChoices = append(feedChoices, comboItem{Value: strconv.FormatInt(f.ID, 10), Label: f.Title})
	}
	feedIDs := make([]string, 0, len(feeds))
	for _, f := range feeds {
		feedIDs = append(feedIDs, strconv.FormatInt(f.ID, 10))
	}
	web.Render(w, r, basePage("edit "+a.Name, u, authorEditPage(u, authorsData{
		Form:                authorForm{ID: a.ID, Name: a.Name, AvatarURL: a.AvatarURL, Description: a.Description, IsAggregator: a.IsAggregator},
		Links:               links,
		Feeds:               feeds,
		AvatarCard:          s.authorAvatarCardData(a, u.Timezone, ""),
		Editor:              editor,
		Views:               views,
		ViewEditor:          viewEditor,
		Rules:               ruleFilters,
		FilterTagOptions:    tagItems(cats),
		FilterFeedOptions:   feedOpts,
		FilterAuthorOptions: s.authorOptions(u.ID),
		FilterPreview:       preview,
		AutoReadValue:       authorAutoReadValue(a.AutoReadAfterDays),
		AutoReadDefault:     autoReadLabel(u.AutoReadAfterDays),
		AutoDeleteValue:     authorAutoReadValue(a.AutoDeleteAfterDays),
		AutoDeleteDefault:   autoReadLabel(u.AutoDeleteAfterDays),
		Collections:         allCollections,
		CollectionIDs:       collectionIDs,
		CollectionOptions:   nonAutoCollections(allCollections),
		FeedChoices:         feedChoices,
		FeedIDs:             feedIDs,
		OrphanFeedCount:     len(orphanFeeds),
	})))
}

func (s *Server) authorUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	old, err := s.store.Authors.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	name := r.FormValue("name")
	if name == "" {
		if r.Header.Get("HX-Request") != "" {
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorBasicsCard(s.authorBasicsData(u, old, "name is required")))
			return
		}
		http.Redirect(w, r, "/authors", http.StatusFound)
		return
	}
	avatarURL := r.FormValue("avatar_url")
	if avatarURL != old.AvatarURL {
		// The source changed (or was cleared): drop the stale cache before the
		// row changes so neither an orphaned object nor a stale key survives.
		s.clearAuthorAvatar(r.Context(), old)
	}
	aggregator := r.FormValue("is_aggregator") == "1"
	if err := s.store.Authors.Update(u.ID, id, name, avatarURL, r.FormValue("description")); err != nil {
		log.Error("update author", "err", err)
		if r.Header.Get("HX-Request") != "" {
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorBasicsCard(s.authorBasicsData(u, old, "could not save this author")))
			return
		}
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	if aggregator != old.IsAggregator {
		if err := s.store.Authors.SetAggregator(u.ID, id, aggregator); err != nil {
			log.Error("set author aggregator", "author_id", id, "err", err)
		} else if _, err := s.store.Claims.RebuildAuthor(u.ID, id); err != nil {
			log.Error("rebuild author claims", "author_id", id, "err", err)
		}
	}
	s.reconcileAuthorLinks(u.ID, id, r)
	if avatarURL != "" {
		a, _ := s.store.Authors.ByID(u.ID, id)
		if a.ID != 0 {
			ctx, cancel := context.WithTimeout(r.Context(), 4*time.Second)
			s.autoCacheAuthorAvatar(ctx, a)
			cancel()
		}
	}
	if r.Header.Get("HX-Request") != "" {
		a, err := s.store.Authors.ByID(u.ID, id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		web.Render(w, r, authorBasicsCard(s.authorBasicsData(u, a, "")))
		return
	}
	http.Redirect(w, r, "/authors/"+strconv.FormatInt(id, 10), http.StatusFound)
}

// authorFeedsUpdate replaces the feeds an author selects. It reloads the edit
// page so the sources accordion reflects added and removed feeds immediately.
func (s *Server) authorFeedsUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Authors.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	var feedIDs []int64
	for _, raw := range r.Form["author_feed_ids"] {
		if v, err := strconv.ParseInt(raw, 10, 64); err == nil && v > 0 {
			feedIDs = append(feedIDs, v)
		}
	}
	if err := s.store.Feeds.SetAuthorFeeds(u.ID, id, feedIDs); err != nil {
		log.Error("set author feeds", "author_id", id, "err", err)
		if r.Header.Get("HX-Request") != "" {
			a, aerr := s.store.Authors.ByID(u.ID, id)
			if aerr != nil {
				http.NotFound(w, r)
				return
			}
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorFeedsCard(s.authorFeedsCardData(u, a, "could not save these feeds")))
			return
		}
		http.Error(w, "could not save feeds", http.StatusBadRequest)
		return
	}
	if _, err := s.store.Claims.RebuildAuthor(u.ID, id); err != nil {
		log.Error("rebuild author claims", "author_id", id, "err", err)
	}
	if r.Header.Get("HX-Request") != "" {
		w.Header().Set("HX-Refresh", "true")
		w.WriteHeader(http.StatusOK)
		return
	}
	http.Redirect(w, r, "/authors/"+strconv.FormatInt(id, 10)+"/edit", http.StatusFound)
}

// authorFeedsCardData rebuilds the feed membership card for an error response.
func (s *Server) authorFeedsCardData(u store.User, a store.Author, errMsg string) authorsData {
	feeds, _ := s.store.Feeds.ListByAuthor(u.ID, a.ID)
	allFeeds, _ := s.store.Feeds.ListWithUnread(u.ID)
	choices := make([]comboItem, 0, len(allFeeds))
	for _, f := range allFeeds {
		choices = append(choices, comboItem{Value: strconv.FormatInt(f.ID, 10), Label: f.Title})
	}
	ids := make([]string, 0, len(feeds))
	for _, f := range feeds {
		ids = append(ids, strconv.FormatInt(f.ID, 10))
	}
	return authorsData{
		Form:        authorForm{ID: a.ID, Name: a.Name, IsAggregator: a.IsAggregator},
		FeedChoices: choices, FeedIDs: ids, FeedError: errMsg,
	}
}

// authorBasicsData assembles just the top author card: its fields, links and
// cached-avatar state, with an optional validation error.
func (s *Server) authorBasicsData(u store.User, a store.Author, formErr string) authorsData {
	links, _ := s.store.AuthorLinks.ListByAuthor(u.ID, a.ID)
	return authorsData{
		Form:       authorForm{ID: a.ID, Name: a.Name, AvatarURL: a.AvatarURL, Description: a.Description, IsAggregator: a.IsAggregator},
		Links:      links,
		AvatarCard: s.authorAvatarCardData(a, u.Timezone, ""),
		FormError:  formErr,
	}
}

// authorAutoReadData assembles the auto-read card for its auto-save response.
func (s *Server) authorAutoReadData(u store.User, a store.Author, errMsg string) authorsData {
	return authorsData{
		Form:              authorForm{ID: a.ID},
		AutoReadValue:     authorAutoReadValue(a.AutoReadAfterDays),
		AutoReadDefault:   autoReadLabel(u.AutoReadAfterDays),
		AutoDeleteValue:   authorAutoReadValue(a.AutoDeleteAfterDays),
		AutoDeleteDefault: autoReadLabel(u.AutoDeleteAfterDays),
		AutoReadError:     errMsg,
	}
}

// authorCollectionsUpdate saves which user collections the author belongs to.
// Collections group authors, so this is the one place a feed's collection
// membership is edited.
func (s *Server) authorCollectionsUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.store.Authors.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	want := s.collectionIDsFromForm(u.ID, r.Form["collections"])
	existing, _ := s.store.Collections.CollectionIDsForAuthor(u.ID, id)
	has := make(map[int64]bool, len(existing))
	for _, cid := range existing {
		has[cid] = true
	}
	keep := make(map[int64]bool, len(want))
	for _, cid := range want {
		keep[cid] = true
		if !has[cid] {
			if err := s.store.Collections.AddAuthor(u.ID, cid, id); err != nil && err != store.ErrNotFound {
				log.Error("add author to collection", "author_id", id, "collection_id", cid, "err", err)
			}
		}
	}
	for _, cid := range existing {
		if !keep[cid] {
			if err := s.store.Collections.RemoveAuthor(u.ID, cid, id); err != nil && err != store.ErrNotFound {
				log.Error("remove author from collection", "author_id", id, "collection_id", cid, "err", err)
			}
		}
	}
	web.Render(w, r, authorCollectionsCard(s.authorCollectionsData(u, a, "")))
}

// collectionIDsFromForm validates submitted collection ids against the user's
// collections, dropping stale values.
func (s *Server) collectionIDsFromForm(userID int64, raw []string) []int64 {
	collections, _ := s.store.Collections.List(userID)
	allowed := make(map[int64]bool, len(collections))
	for _, c := range collections {
		allowed[c.ID] = true
	}
	out := make([]int64, 0, len(raw))
	seen := make(map[int64]bool, len(raw))
	for _, value := range raw {
		id, err := strconv.ParseInt(strings.TrimSpace(value), 10, 64)
		if err != nil || !allowed[id] || seen[id] {
			continue
		}
		seen[id] = true
		out = append(out, id)
	}
	return out
}

// authorCollectionsData assembles the author collection card.
func (s *Server) authorCollectionsData(u store.User, a store.Author, errMsg string) authorsData {
	all, _ := s.store.Collections.List(u.ID)
	ids, _ := s.store.Collections.CollectionIDsForAuthor(u.ID, a.ID)
	return authorsData{
		Form:              authorForm{ID: a.ID},
		Collections:       all,
		CollectionIDs:     ids,
		CollectionOptions: nonAutoCollections(all),
		CollectionError:   errMsg,
	}
}

// authorFilterData assembles the always-on filter card with its option lists
// and a fresh allowed/blocked preview.
func (s *Server) authorFilterData(u store.User, a store.Author, errMsg string) authorsData {
	rules, _ := s.store.AuthorFilters.List(u.ID, a.ID)
	ruleFilters := s.authorRulesToFilters(u.ID, a.ID, rules)
	tagGroups, feedGroups, authorGroups, _ := ruleFilters.storeGroups()
	preview, _ := s.store.Items.PreviewAuthorFilters(u.ID, a.ID, tagGroups, feedGroups, authorGroups, 5)
	viewsForTags := s.authorStoreViewFilters(u.ID, a.ID, u.Timezone)
	cats, _ := s.store.Items.ListCategoriesFilter(u.ID, store.ItemFilter{AuthorID: a.ID, Views: viewsForTags, UnclaimedOnly: a.IsAggregator})
	feeds, _ := s.store.Feeds.ListByAuthor(u.ID, a.ID)
	feedOpts := make([]comboItem, 0, len(feeds))
	for _, f := range feeds {
		feedOpts = append(feedOpts, comboItem{Value: strconv.FormatInt(f.ID, 10), Label: f.Title})
	}
	return authorsData{
		Form:                authorForm{ID: a.ID},
		Rules:               ruleFilters,
		FilterTagOptions:    tagItems(cats),
		FilterFeedOptions:   feedOpts,
		FilterAuthorOptions: s.authorOptions(u.ID),
		FilterPreview:       preview,
		FilterError:         errMsg,
	}
}

// authorAutoReadUpdate saves the per-author auto-read override and re-renders
// its card on htmx requests.
func (s *Server) authorAutoReadUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.store.Authors.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	// An absent field is invalid rather than "inherit" so a malformed post
	// cannot silently clear an override.
	parseWindow := func(field string, parse func(string) (int, bool)) (*int, bool) {
		value := strings.TrimSpace(r.FormValue(field))
		if value == "inherit" {
			return nil, true
		}
		days, ok := parse(value)
		if !ok {
			return nil, false
		}
		return &days, true
	}
	autoRead, ok := parseWindow("author_auto_read_after_days", parseAutoReadValue)
	if !ok {
		if r.Header.Get("HX-Request") != "" {
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorAutoReadCard(s.authorAutoReadData(u, a, "choose an auto-read option")))
			return
		}
		http.Error(w, "choose an auto-read option", http.StatusBadRequest)
		return
	}
	autoDelete, ok := parseWindow("author_auto_delete_after_days", parseAutoDeleteValue)
	if !ok {
		if r.Header.Get("HX-Request") != "" {
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorAutoReadCard(s.authorAutoReadData(u, a, "choose a delete option")))
			return
		}
		http.Error(w, "choose a delete option", http.StatusBadRequest)
		return
	}
	if err := s.store.Authors.SetAutoReadAfterDays(u.ID, id, autoRead); err != nil {
		log.Error("update author auto-read", "author_id", id, "err", err)
		if r.Header.Get("HX-Request") != "" {
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorAutoReadCard(s.authorAutoReadData(u, a, "could not save this setting")))
			return
		}
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	if err := s.store.Authors.SetAutoDeleteAfterDays(u.ID, id, autoDelete); err != nil {
		log.Error("update author auto-delete", "author_id", id, "err", err)
		if r.Header.Get("HX-Request") != "" {
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorAutoReadCard(s.authorAutoReadData(u, a, "could not save this setting")))
			return
		}
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	// Apply the (possibly newly enabled) windows to this author right away.
	if _, err := s.store.Items.MarkAutoReadForAuthor(u.ID, id); err != nil {
		log.Error("auto-read sweep on author save", "author_id", id, "err", err)
	}
	deleted, keys, err := s.store.Items.DeleteOldReadItemsForAuthor(u.ID, id)
	if err != nil {
		log.Error("delete sweep on author save", "author_id", id, "err", err)
	} else {
		s.purgeObjects(r.Context(), keys)
		if deleted > 0 {
			log.Info("delete sweep on author save removed old read items", "author_id", id, "count", deleted)
		}
	}
	if r.Header.Get("HX-Request") != "" {
		a, err := s.store.Authors.ByID(u.ID, id)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		web.Render(w, r, authorAutoReadCard(s.authorAutoReadData(u, a, "")))
		return
	}
	http.Redirect(w, r, "/authors/"+strconv.FormatInt(id, 10)+"/edit", http.StatusSeeOther)
}

// authorFiltersUpdate persists the always-on filter rows from the card's
// explicit apply button and re-renders the card on htmx requests.
func (s *Server) authorFiltersUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.store.Authors.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := r.ParseForm(); err != nil {
		http.Error(w, "bad form", http.StatusBadRequest)
		return
	}
	rules := s.validateAuthorRules(u.ID, id, filtersFromValues(r.Form))
	if err := s.store.AuthorFilters.Replace(u.ID, id, rules.rules()); err != nil {
		log.Error("save author filters", "author_id", id, "err", err)
		if r.Header.Get("HX-Request") != "" {
			w.WriteHeader(http.StatusBadRequest)
			web.Render(w, r, authorFilterCard(s.authorFilterData(u, a, "could not save these filters")))
			return
		}
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	if _, err := s.store.Claims.RebuildAuthor(u.ID, id); err != nil {
		log.Error("rebuild claims after filter save", "author_id", id, "err", err)
	}
	if r.Header.Get("HX-Request") != "" {
		web.Render(w, r, authorFilterCard(s.authorFilterData(u, a, "")))
		return
	}
	http.Redirect(w, r, "/authors/"+strconv.FormatInt(id, 10)+"/edit", http.StatusSeeOther)
}

func (s *Server) authorDelete(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	a, err := s.store.Authors.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	s.clearAuthorAvatar(r.Context(), a)
	// Feeds that only this author selected disappear with it. Shared feeds stay
	// in the library. Collect them before the delete so pre-existing orphan
	// feeds are not swept up.
	orphans, err := s.store.Feeds.OrphanedByAuthor(u.ID, id)
	if err != nil {
		log.Error("list feeds orphaned by author delete", "author_id", id, "err", err)
	}
	if err := s.store.Authors.Delete(u.ID, id); err != nil {
		log.Error("delete author", "err", err)
		http.Error(w, "delete failed", http.StatusInternalServerError)
		return
	}
	var cacheKeys []string
	for _, f := range orphans {
		keys, err := s.store.Feeds.Delete(u.ID, f.ID)
		if err != nil {
			log.Error("delete orphaned feed", "author_id", id, "feed_id", f.ID, "err", err)
			continue
		}
		cacheKeys = append(cacheKeys, keys...)
	}
	s.purgeObjects(r.Context(), cacheKeys)
	http.Redirect(w, r, "/", http.StatusSeeOther)
}

func (s *Server) authorFormFragment(w http.ResponseWriter, r *http.Request) {
	if r.FormValue("author_id") != "new" {
		// An existing author is selected: clear the new-author fields. An empty
		// 200 (not 204 — htmx doesn't swap on 204) makes htmx empty the target.
		w.WriteHeader(http.StatusOK)
		return
	}
	// When adding a feed, the fragment is asked with the feed's home url so the
	// new author's name/avatar can be derived from it.
	var name, avatar string
	if home := strings.TrimSpace(r.FormValue("home_url")); home != "" {
		if meta, err := s.discoverer.PageMeta(r.Context(), home); err == nil {
			name, avatar = meta.Title, meta.IconURL
		}
	}
	web.Render(w, r, authorCreateFields(authorPreviewForm{
		Name: name, AvatarURL: avatar,
	}))
}

func (s *Server) collections(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	rows := s.collectionRows(u.ID, u.Timezone)
	web.Render(w, r, basePage("collections", u, collectionsPage(u, rows)))
}

// collectionRows returns the collections index's rows: member author counts are
// read live, unread/read come from the per-user counts cache (and may lag by up
// to collectionCountsTTL), then the rows sort most-unread-first.
func (s *Server) collectionRows(userID int64, tz string) []store.CollectionWithCounts {
	rows, _ := s.store.Collections.ListForIndex(userID)
	counts, ok := s.collectionCounts.get(userID, tz)
	if !ok {
		counts = s.computeCollectionCounts(userID, tz)
		s.collectionCounts.set(userID, tz, counts)
	}
	for i := range rows {
		c := counts[rows[i].ID]
		rows[i].Unread, rows[i].Read = c.Unread, c.Read
	}
	sort.SliceStable(rows, func(i, j int) bool {
		if rows[i].Unread != rows[j].Unread {
			return rows[i].Unread > rows[j].Unread
		}
		return rows[i].Name < rows[j].Name
	})
	return rows
}

// computeCollectionCounts builds the collections index's item counts. It starts
// with the member-feed scan, adds the claim-only delta for claiming member
// authors, and falls back to the full per-collection scope only when an
// aggregator member carries a view (aggregators do not claim, so those views are
// not in item_claims).
func (s *Server) computeCollectionCounts(userID int64, tz string) map[int64]store.CollectionCounts {
	counts, err := s.store.Collections.CountsByAuthor(userID)
	if err != nil || counts == nil {
		counts = map[int64]store.CollectionCounts{}
	}
	if claims, err := s.store.Collections.CountsByClaims(userID); err == nil {
		for id, c := range claims {
			base := counts[id]
			base.Unread += c.Unread
			base.Read += c.Read
			counts[id] = base
		}
	}
	byCollection, _ := s.store.SavedViews.ListByCollectionAll(userID)
	if len(byCollection) == 0 {
		return counts
	}
	authors, _ := s.store.Authors.List(userID)
	aggregators := make(map[int64]bool, len(authors))
	for _, a := range authors {
		if a.IsAggregator {
			aggregators[a.ID] = true
		}
	}
	fallback := make(map[int64][]store.SavedView)
	for collectionID, views := range byCollection {
		for _, v := range views {
			if aggregators[v.AuthorID] {
				fallback[collectionID] = views
				break
			}
		}
	}
	if len(fallback) == 0 {
		return counts
	}
	titles := s.savedViewFeedTitles(userID)
	names := s.savedViewAuthorNames(userID)
	scopes := make([]store.CollectionScope, 0, len(fallback))
	for collectionID, views := range fallback {
		predicates := make([]store.ViewFilter, 0, len(views))
		for _, v := range views {
			filters := savedViewFiltersWithTitles(filtersFromParams(v.Filters), titles, names)
			if len(filters) == 0 {
				continue
			}
			predicates = append(predicates, s.storeViewFilterFor(v, filters, tz))
		}
		if len(predicates) == 0 {
			continue
		}
		scopes = append(scopes, store.CollectionScope{CollectionID: collectionID, Views: predicates})
	}
	if len(scopes) == 0 {
		return counts
	}
	if scoped, err := s.store.Collections.CountsByScope(userID, scopes); err == nil {
		for id, c := range scoped {
			counts[id] = c
		}
	}
	return counts
}

func (s *Server) collectionCreate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		writeFormError(w, r, "add-collection-error", "name is required")
		return
	}
	c, err := s.store.Collections.Create(u.ID, name)
	if err != nil {
		log.Error("create collection", "err", err)
		writeFormError(w, r, "add-collection-error", "could not create collection")
		return
	}
	// Creating from the shared add dialog lands on the new collection's page so
	// the user can add authors to it. The row body still renders for non-htmx
	// callers.
	w.Header().Set("HX-Redirect", "/collections/"+strconv.FormatInt(c.ID, 10))
	web.Render(w, r, collectionCreated(store.CollectionWithCounts{Collection: c}))
}

func (s *Server) collectionPage(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	d, err := s.collectionDataFor(u.ID, id, collectionView(r), itemSortOf(r), u.Timezone, filtersFromRequest(r).withoutFeedFilters())
	if err != nil {
		http.NotFound(w, r)
		return
	}
	web.Render(w, r, basePage(d.Collection.Name, u, collectionPage(u, d)))
}

func (s *Server) collectionDataFor(userID, id int64, view string, sort itemSort, tz string, filters listFilters) (collectionData, error) {
	c, err := s.store.Collections.ByID(userID, id)
	if err != nil {
		return collectionData{}, err
	}
	authorIDs, _ := s.store.Collections.AuthorIDs(userID, id)
	members := make(map[int64]bool, len(authorIDs))
	for _, aid := range authorIDs {
		members[aid] = true
	}
	allAuthors := s.authorRows(userID, tz)
	authors := make([]authorRow, 0, len(authorIDs))
	for _, r := range allAuthors {
		if members[r.ID] {
			authors = append(authors, r)
		}
	}
	allOptions := s.authorOptions(userID)
	addable := make([]comboItem, 0, len(allOptions))
	for _, option := range allOptions {
		aid, _ := strconv.ParseInt(option.Value, 10, 64)
		if !members[aid] {
			addable = append(addable, option)
		}
	}
	scoped := s.collectionScopedItems(userID, id, view, sort, tz, filters)
	// The mark-all count is computed from the collection scope rather than the
	// active tab, so it stays correct on the sources tab (which loads no items).
	collectionViews := s.collectionViewFilters(userID, id, tz)
	tagGroups, feedGroups, authorGroups, _ := filters.storeGroups()
	unread, _ := s.store.Items.CountUnreadFiltered(userID, store.ItemFilter{
		CollectionID: id, CollectionViews: collectionViews,
		TagGroups: tagGroups, FeedGroups: feedGroups, AuthorGroups: authorGroups,
		TimeGroups: filters.timeGroups(tz),
	})
	base := "/collections/" + strconv.FormatInt(id, 10)
	return collectionData{
		Collection: c, Authors: authors, AllAuthors: addable,
		MarkAll: markAllReadData{
			Action: filterActionURL(base+"/read-all", filters),
			Unread: unread,
			Label:  "mark all as read",
		},
		Scoped: scoped,
	}, nil
}

// collectionViewRows returns a collection's member views as display rows.
func (s *Server) collectionViewRows(userID, collectionID int64, tz string) []savedViewRow {
	views, _ := s.store.SavedViews.ListByCollection(userID, collectionID)
	return s.savedViewRows(userID, views, tz)
}

// groupFeedsByAuthor groups a user's feeds by author name for author-grouped
// feed pickers, ordering feed titles within each author.
func groupFeedsByAuthor(rows []store.FeedWithUnread) []collectionFeedGroup {
	var groups []collectionFeedGroup
	index := map[string]int{}
	for _, r := range rows {
		name := r.AuthorName
		if name == "" {
			name = "unassigned"
		}
		i, ok := index[name]
		if !ok {
			index[name] = len(groups)
			groups = append(groups, collectionFeedGroup{AuthorName: name})
			i = len(groups) - 1
		}
		groups[i].Feeds = append(groups[i].Feeds, r)
	}
	return groups
}

// collectionScopedItems loads one read/unread item list for a collection plus
// the counts that drive the tabs. The collection scope also gets a "feeds" tab
// listing the collection's member authors as cards; when that view is active no
// items are loaded.
func (s *Server) collectionScopedItems(userID, collectionID int64, view string, sort itemSort, tz string, filters listFilters) scopedItemsData {
	sorts := unreadSorts(view)
	sort = sorts.coerce(sort)
	authorIDs, _ := s.store.Collections.AuthorIDs(userID, collectionID)
	members := make(map[int64]bool, len(authorIDs))
	for _, aid := range authorIDs {
		members[aid] = true
	}
	var authors []authorRow
	for _, r := range s.authorRows(userID, tz) {
		if members[r.ID] {
			authors = append(authors, r)
		}
	}
	collectionViews := s.collectionViewFilters(userID, collectionID, tz)
	base := "/collections/" + strconv.FormatInt(collectionID, 10)
	d := scopedItemsData{
		Path: base, ItemsPath: base + "/items", View: view, Sort: sort, Sorts: sorts,
		FeedsTab: true, FeedCount: len(authors),
		Mode: s.store.ViewPrefs.Mode(userID, base), Filters: filters,
		ScopeCollectionID: collectionID,
	}
	d.AuthorOptions = s.authorOptions(userID)
	if view == "feeds" {
		d.Authors = authors
		return d
	}
	f := scopedFilter(view, sort, 0, 0, collectionID, filters, tz)
	f.CollectionViews = collectionViews
	items, more, _ := s.store.Items.ListPage(userID, f)
	s.annotateCollectionViews(userID, collectionID, tz, items)
	itemsBase := filters.appendFilters(base + "/items?tab=" + view + "&sort=" + sort.param())
	if len(collectionViews) > 0 {
		d.UnreadCount, _ = s.store.Items.CountFiltered(userID, collectionCountFilter(collectionID, collectionViews, "unread", tz))
		d.ReadCount, _ = s.store.Items.CountFiltered(userID, collectionCountFilter(collectionID, collectionViews, "read", tz))
		cats, _ := s.store.Items.ListCategoriesFilter(userID, store.ItemFilter{
			CollectionID: collectionID, CollectionViews: collectionViews,
		})
		d.TagOptions = tagItems(cats)
	} else {
		d.UnreadCount, _ = s.store.Items.CountUnreadCollection(userID, collectionID)
		d.ReadCount, _ = s.store.Items.CountReadCollection(userID, collectionID)
		cats, _ := s.store.Items.ListCategories(userID, store.ItemFilter{CollectionID: collectionID})
		d.TagOptions = tagItems(cats)
	}
	d.Items = withTZ(tz, dedupItems(items))
	d.More = pageCursorFor(itemsBase, items, more, sort, 0)
	if len(filters) > 0 {
		countFilter := scopedFilter(view, sortNewest, 0, 0, collectionID, filters, tz)
		countFilter.CollectionViews = collectionViews
		d.FilteredCount, _ = s.store.Items.CountFiltered(userID, countFilter)
	}
	return d
}

// collectionCountFilter builds a collection tab count that includes member views.
func collectionCountFilter(collectionID int64, views []store.ViewFilter, view string, tz string) store.ItemFilter {
	f := scopedFilter(view, sortNewest, 0, 0, collectionID, nil, tz)
	f.CollectionViews = views
	f.Limit = 0
	return f
}

func (s *Server) collectionItems(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	view := collectionView(r)
	sort := unreadSorts(view).coerce(itemSortOf(r))
	filters := filtersFromRequest(r).withoutFeedFilters()
	if view != "feeds" {
		if cursor := cursorID(r, sort); cursor > 0 {
			f := scopedFilter(view, sort, cursor, 0, id, filters, u.Timezone)
			f.CollectionViews = s.collectionViewFilters(u.ID, id, u.Timezone)
			items, more, err := s.store.Items.ListPage(u.ID, f)
			if err != nil {
				http.Error(w, "internal error", http.StatusInternalServerError)
				return
			}
			base := filters.appendFilters("/collections/" + strconv.FormatInt(id, 10) + "/items?tab=" + view + "&sort=" + sort.param())
			web.Render(w, r, ItemsPage(withTZ(u.Timezone, dedupItems(items)), pageCursorFor(base, items, more, sort, int(cursor)), false, view == "unread"))
			return
		}
	}
	web.Render(w, r, ScopedItems(s.collectionScopedItems(u.ID, id, view, sort, u.Timezone, filters)))
}

// collectionRefresh queues every eligible feed in a collection for an immediate
// poll. It marks the feeds due (next_poll_at = now, marked scheduled) and wakes
// the poller instead of fetching in the request, so the poller keeps owning
// per-host spacing and the shared rate-limit cooldown. Paused feeds and feeds
// still inside a rate-limit window are skipped and reported.
func (s *Server) collectionRefresh(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Collections.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	feeds, _ := s.store.Collections.Feeds(u.ID, id)
	now := db.Now()
	var queued, paused, limited int
	for _, f := range feeds {
		if !f.Enabled {
			paused++
			continue
		}
		// Respect a rate-limit backoff. A scheduled deadline is not a backoff,
		// so a manual collection refresh may override it.
		if cooling(f.NextPollAt) && !f.NextPollScheduled {
			limited++
			continue
		}
		// Mark the deadline as scheduled before making it due: a poller cycle
		// racing this write must not see a past "rate limit" deadline. An
		// explicit next_poll_at also bypasses the per-feed poll floor.
		if err := s.store.Feeds.SetNextPollScheduled(f.ID, true); err != nil {
			log.Error("queue collection refresh", "feed_id", f.ID, "err", err)
			continue
		}
		if err := s.store.Feeds.SetNextPollAt(f.ID, now); err != nil {
			log.Error("queue collection refresh", "feed_id", f.ID, "err", err)
			continue
		}
		queued++
	}
	s.pollFeedNow()
	web.Render(w, r, collectionRefreshNote(queued, paused, limited))
}

func (s *Server) collectionDelete(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Collections.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Collections.Delete(u.ID, id); err != nil {
		log.Error("delete collection", "err", err)
		http.Error(w, "delete failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/collections", http.StatusSeeOther)
}

// collectionEdit renders the collection's edit form (name, authors, delete).
func (s *Server) collectionEdit(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	c, err := s.store.Collections.ByID(u.ID, id)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	web.Render(w, r, basePage("edit "+c.Name, u, collectionEditPage(u, s.collectionAuthorsData(u.ID, id, u.Timezone))))
}

// collectionAuthorsData assembles a collection's member authors and the authors
// still available to add, for the page and edit cards.
func (s *Server) collectionAuthorsData(userID, id int64, tz string) collectionData {
	c, _ := s.store.Collections.ByID(userID, id)
	authorIDs, _ := s.store.Collections.AuthorIDs(userID, id)
	members := make(map[int64]bool, len(authorIDs))
	for _, aid := range authorIDs {
		members[aid] = true
	}
	authors := make([]authorRow, 0, len(authorIDs))
	for _, r := range s.authorRows(userID, tz) {
		if members[r.ID] {
			authors = append(authors, r)
		}
	}
	allOptions := s.authorOptions(userID)
	addable := make([]comboItem, 0, len(allOptions))
	for _, option := range allOptions {
		aid, _ := strconv.ParseInt(option.Value, 10, 64)
		if !members[aid] {
			addable = append(addable, option)
		}
	}
	return collectionData{Collection: c, Authors: authors, AllAuthors: addable}
}

// collectionUpdate renames a collection.
func (s *Server) collectionUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Collections.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	name := strings.TrimSpace(r.FormValue("name"))
	if name == "" {
		http.Redirect(w, r, "/collections/"+strconv.FormatInt(id, 10)+"/edit", http.StatusSeeOther)
		return
	}
	if err := s.store.Collections.Rename(u.ID, id, name); err != nil {
		log.Error("rename collection", "err", err)
		http.Error(w, "update failed", http.StatusInternalServerError)
		return
	}
	http.Redirect(w, r, "/collections/"+strconv.FormatInt(id, 10), http.StatusSeeOther)
}

// collectionReadAll marks every unread item in a collection's scope read:
// member feeds plus member views, honoring the page's active tag/time filters.
// The client reloads the page on success.
func (s *Server) collectionReadAll(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Collections.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	filters := filtersFromRequest(r).withoutFeedFilters()
	tagGroups, feedGroups, authorGroups, _ := filters.storeGroups()
	if _, err := s.store.Items.MarkAllReadFiltered(u.ID, store.ItemFilter{
		CollectionID:    id,
		CollectionViews: s.collectionViewFilters(u.ID, id, u.Timezone),
		TagGroups:       tagGroups,
		FeedGroups:      feedGroups,
		AuthorGroups:    authorGroups,
		TimeGroups:      filters.timeGroups(u.Timezone),
	}); err != nil {
		log.Error("mark collection read", "collection_id", id, "err", err)
		http.Error(w, "internal error", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// collectionAddAuthor adds an author as a collection source.
func (s *Server) collectionAddAuthor(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Collections.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	authorID, _ := strconv.ParseInt(r.FormValue("author_id"), 10, 64)
	if authorID != 0 {
		if _, err := s.store.Authors.ByID(u.ID, authorID); err == nil {
			if err := s.store.Collections.AddAuthor(u.ID, id, authorID); err != nil {
				log.Error("add author to collection", "collection_id", id, "author_id", authorID, "err", err)
			}
		}
	}
	if r.FormValue("edit") == "1" {
		web.Render(w, r, collectionAuthors(s.collectionAuthorsData(u.ID, id, u.Timezone)))
		return
	}
	web.Render(w, r, ScopedItems(s.collectionScopedItems(u.ID, id, normalizeCollectionView(formTab(r)), itemSortOf(r), u.Timezone, filtersFromRequest(r).withoutFeedFilters())))
}

// collectionRemoveAuthor removes an author from a collection.
func (s *Server) collectionRemoveAuthor(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if _, err := s.store.Collections.ByID(u.ID, id); err != nil {
		http.NotFound(w, r)
		return
	}
	authorID, err := strconv.ParseInt(r.PathValue("author_id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Collections.RemoveAuthor(u.ID, id, authorID); err != nil && err != store.ErrNotFound {
		log.Error("remove author from collection", "collection_id", id, "author_id", authorID, "err", err)
		http.Error(w, "remove failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

// tabParam reads the list tab. ?tab= is canonical; a legacy non-numeric ?view=
// is still accepted as a fallback. A numeric ?view= is a saved view id and is
// never a tab.
func tabParam(q url.Values) string {
	if tab := strings.TrimSpace(q.Get("tab")); tab != "" {
		return tab
	}
	raw := strings.TrimSpace(q.Get("view"))
	if _, err := strconv.ParseInt(raw, 10, 64); err == nil {
		return ""
	}
	return raw
}

// formTab reads a tab from a submitted form, accepting the legacy view field.
func formTab(r *http.Request) string {
	if tab := strings.TrimSpace(r.FormValue("tab")); tab != "" {
		return tab
	}
	return r.FormValue("view")
}

// itemsView reads the list tab and normalizes it to "unread" or "read".
func itemsView(r *http.Request) string {
	return normalizeItemsView(tabParam(r.URL.Query()))
}

func normalizeItemsView(v string) string {
	if v == "read" {
		return "read"
	}
	return "unread"
}

// collectionView reads the collection page's tab. It understands the
// collection-only "feeds" tab in addition to the shared unread/read tabs.
func collectionView(r *http.Request) string {
	return normalizeCollectionView(tabParam(r.URL.Query()))
}

func normalizeCollectionView(v string) string {
	if v == "feeds" {
		return "feeds"
	}
	return normalizeItemsView(v)
}

// authorViewState reads the author page's tab and selected saved view. A
// numeric ?view= is a saved view id, with the tab in ?tab= (default unread). A
// legacy non-numeric ?view= keeps its historical tab meaning.
func authorViewState(r *http.Request) (tab string, viewID int64) {
	return authorViewStateValues(r.URL.Query())
}

func authorViewStateValues(q url.Values) (tab string, viewID int64) {
	raw := strings.TrimSpace(q.Get("view"))
	if id, err := strconv.ParseInt(raw, 10, 64); err == nil && id > 0 {
		tab = strings.TrimSpace(q.Get("tab"))
		if tab == "" {
			tab = "unread"
		}
		return normalizeAuthorView(tab), id
	}
	return normalizeAuthorView(tabParam(q)), 0
}

func normalizeAuthorView(v string) string {
	if v == "favorites" {
		return v
	}
	return normalizeItemsView(v)
}

// writeFormError responds to an htmx add-form submit with an out-of-band swap
// that renders msg into the modal's error div without disturbing the form. The
// markup matches the form_error fragment (role="alert" banner).
func writeFormError(w http.ResponseWriter, r *http.Request, target, msg string) {
	w.WriteHeader(http.StatusBadRequest)
	web.Render(w, r, FormErrorOOB(target, msg))
}

// renderError responds to an htmx request whose target is the preview
// container itself with a 400 and a styled error fragment swapped in via the
// normal target swap. The global htmx:beforeSwap listener allows 4xx content
// to render.
func renderError(w http.ResponseWriter, r *http.Request, msg string) {
	w.WriteHeader(http.StatusBadRequest)
	web.Render(w, r, FormError(msg))
}
