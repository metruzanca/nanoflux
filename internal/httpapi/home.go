package httpapi

import (
	"encoding/json"
	"net/http"
	"strconv"
	"strings"

	"github.com/charmbracelet/log"

	"github.com/metruzanca/nanoflux/internal/auth"
	"github.com/metruzanca/nanoflux/internal/store"
	"github.com/metruzanca/nanoflux/internal/web"
)

// homeSectionLimit caps how many items a single pinned section shows before
// the "more" link.
const homeSectionLimit = 8

// maxHomeSections bounds how many pinned sections home renders, so a large
// config cannot turn one page load into an arbitrary number of item queries.
const maxHomeSections = 12

// homeSection is one pinned section of the home dashboard, stored as JSON in
// users.home_config. The first cut only renders collections, but the Kind field
// leaves room for more source kinds (unread, favorites, list, author, feed).
// Mode selects how the section renders ("list" or "grid"); an empty value is
// normalized to "list" so older configs keep working.
type homeSection struct {
	Kind  string `json:"kind"`
	RefID int64  `json:"ref_id"`
	Mode  string `json:"mode,omitempty"`
	Sort  string `json:"sort,omitempty"`
}

// homeModeList, homeModeGrid and homeModeCards are the per-section render
// methods.
const (
	homeModeList  = "list"
	homeModeGrid  = "grid"
	homeModeCards = "cards"
)

// normalization of a pinned section's sort.
const (
	homeSortNewest   = "newest"
	homeSortOldest   = "oldest"
	homeSortMagic    = "magic"
	homeSortMomentum = "momentum"
)

// normalizeHomeMode maps any stored/submitted value onto a known render method,
// defaulting to the list view.
func normalizeHomeMode(mode string) string {
	switch strings.TrimSpace(mode) {
	case homeModeGrid:
		return homeModeGrid
	case homeModeCards:
		return homeModeCards
	default:
		return homeModeList
	}
}

// normalizeHomeSort maps any stored/submitted value onto a known sort,
// defaulting to magic (feed taste) — the home screen's default order.
func normalizeHomeSort(sort string) string {
	switch strings.TrimSpace(sort) {
	case homeSortNewest:
		return homeSortNewest
	case homeSortOldest:
		return homeSortOldest
	case homeSortMomentum:
		return homeSortMomentum
	default:
		return homeSortMagic
	}
}

// homeSort maps a normalized home sort onto the itemSort the list query uses.
func homeSort(sort string) itemSort {
	switch normalizeHomeSort(sort) {
	case homeSortNewest:
		return sortNewest
	case homeSortOldest:
		return sortOldest
	case homeSortMomentum:
		return sortMomentum
	default:
		return sortMagic
	}
}

// parseHomeConfig decodes the user's JSON config, dropping anything malformed
// so a corrupt value degrades to the default home instead of erroring.
func parseHomeConfig(raw string) []homeSection {
	if strings.TrimSpace(raw) == "" {
		return nil
	}
	var sections []homeSection
	if err := json.Unmarshal([]byte(raw), &sections); err != nil {
		log.Error("parse home config", "err", err)
		return nil
	}
	out := sections[:0]
	for _, s := range sections {
		if s.Kind == "collection" && s.RefID != 0 {
			s.Mode = normalizeHomeMode(s.Mode)
			s.Sort = normalizeHomeSort(s.Sort)
			out = append(out, s)
		}
	}
	if len(out) > maxHomeSections {
		out = out[:maxHomeSections]
	}
	return out
}

func marshalHomeConfig(sections []homeSection) string {
	if len(sections) == 0 {
		return ""
	}
	b, err := json.Marshal(sections)
	if err != nil {
		return ""
	}
	return string(b)
}

// homeSectionData is one rendered dashboard section: the collection plus its
// unread items (never empty — empty sections are dropped). Mode is the
// collection's chosen render method ("list" or "grid").
type homeSectionData struct {
	Collection store.Collection
	Items      []store.ItemWithFeed
	Mode       string
	Sort       itemSort
}

type dashboardData struct {
	Sections []homeSectionData
}

// collectionComboItems maps the user's collections to combo items for the home
// "pin a collection" picker.
func collectionComboItems(cs []store.Collection) []comboItem {
	out := make([]comboItem, 0, len(cs))
	for _, c := range cs {
		out = append(out, comboItem{Value: strconv.FormatInt(c.ID, 10), Label: c.Name})
	}
	return out
}

// firstCollectionValue is the default selection for the pin picker: the first
// collection's id, or "" when there are none.
func firstCollectionValue(cs []store.Collection) string {
	if len(cs) == 0 {
		return ""
	}
	return strconv.FormatInt(cs[0].ID, 10)
}

// home is the landing page: the user's pinned collection sections, each showing
// recent unread items. With no config (or when every pinned section is empty) it
// falls back to the plain unread list, so behavior is unchanged until the user
// customizes their home.
func (s *Server) home(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	sections := parseHomeConfig(u.HomeConfig)

	var rendered []homeSectionData
	for _, sec := range sections {
		if d, ok := s.homeSectionData(u, sec); ok {
			rendered = append(rendered, d)
		}
	}

	if len(rendered) == 0 {
		// No config, or everything pinned is quiet: show the unread list.
		s.renderUnread(w, r)
		return
	}
	web.Render(w, r, basePage("home", u, dashboardPage(dashboardData{Sections: rendered})))
}

// homeSectionData builds one rendered dashboard section from a pinned config
// entry, or ok=false when the collection is gone or has no unread items (empty
// sections are hidden).
func (s *Server) homeSectionData(u store.User, sec homeSection) (homeSectionData, bool) {
	c, err := s.store.Collections.ByID(u.ID, sec.RefID)
	if err != nil {
		return homeSectionData{}, false // collection deleted since it was pinned
	}
	sort := homeSort(sec.Sort)
	filter := store.ItemFilter{
		CollectionID: c.ID, UnreadOnly: true, Limit: homeSectionLimit,
		CollectionViews: s.collectionViewFilters(u.ID, c.ID, u.Timezone),
	}
	switch sort {
	case sortOldest:
		filter.Ascending = true
	case sortMagic:
		filter.Magic = true
	case sortMomentum:
		filter.Momentum = true
	}
	items, _, err := s.store.Items.ListPage(u.ID, filter)
	if err != nil {
		log.Error("home section", "collection_id", c.ID, "err", err)
		return homeSectionData{}, false
	}
	if len(items) == 0 {
		return homeSectionData{}, false // hide sections with no unread
	}
	s.annotateCollectionViews(u.ID, c.ID, u.Timezone, items)
	return homeSectionData{Collection: c, Items: withTZ(u.Timezone, items), Mode: normalizeHomeMode(sec.Mode), Sort: sort}, true
}

// homeSectionUpdate changes one pinned section's render mode or sort from the
// dashboard header and re-renders just that section (the picker's htmx target).
// The mutation is the same home_config write the settings card performs, so the
// two stay in sync.
func (s *Server) homeSectionUpdate(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := parseID(r)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	full, err := s.store.Users.ByID(u.ID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sections := parseHomeConfig(full.HomeConfig)

	found := false
	var updated homeSection
	for i := range sections {
		if sections[i].RefID != id {
			continue
		}
		switch r.FormValue("action") {
		case "mode":
			sections[i].Mode = normalizeHomeMode(r.FormValue("mode"))
		case "sort":
			sections[i].Sort = normalizeHomeSort(r.FormValue("sort"))
		default:
			http.Error(w, "invalid action", http.StatusBadRequest)
			return
		}
		updated = sections[i]
		found = true
		break
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	if err := s.store.Users.SetHomeConfig(u.ID, marshalHomeConfig(sections)); err != nil {
		log.Error("set home config", "err", err)
		http.Error(w, "could not save home screen", http.StatusInternalServerError)
		return
	}
	sec, ok := s.homeSectionData(full, updated)
	if !ok {
		// The section lost all its unread items: an empty outerHTML response
		// makes htmx remove it from the dashboard.
		w.WriteHeader(http.StatusOK)
		return
	}
	web.Render(w, r, homeSectionBlock(sec))
}

// unread is the canonical unread page (moved off "/" now that home is a
// dashboard).
func (s *Server) unread(w http.ResponseWriter, r *http.Request) {
	s.renderUnread(w, r)
}

// renderUnread renders the full unread list used by both "/" (fallback) and
// "/unread".
func (s *Server) renderUnread(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	sort := sortsUnread.coerce(itemSortOf(r))
	filters := filtersFromRequest(r)
	listFilter := scopedFilter("unread", sort, cursorID(r, sort), 0, 0, filters, u.Timezone)
	listFilter.InboxOnly = true
	items, more, _ := s.store.Items.ListPage(u.ID, listFilter)
	unread, _ := s.store.Items.CountFiltered(u.ID, store.ItemFilter{UnreadOnly: true, InboxOnly: true})
	base := filters.appendFilters("/items?sort=" + sort.param())
	// /unread is the global filter view, so its pickers span every feed. Tags
	// are the user's unread tags, most-used first; the combobox filters the full
	// list client-side as the user types.
	cats, _ := s.store.Items.ListCategoriesFilter(u.ID, store.ItemFilter{UnreadOnly: true, InboxOnly: true})
	feeds, _ := s.store.Feeds.ListWithUnread(u.ID)
	titles := make(map[int64]string, len(feeds))
	for _, f := range feeds {
		titles[f.Feed.ID] = f.Feed.Title
	}
	authors := s.authorOptions(u.ID)
	authorNames := make(map[int64]string, len(authors))
	for _, a := range authors {
		id, _ := strconv.ParseInt(a.Value, 10, 64)
		authorNames[id] = a.Label
	}
	filters = filterAuthorNames(filterFeedTitles(filters, titles), authorNames)
	filtered := 0
	if len(filters) > 0 {
		filteredFilter := scopedFilter("unread", sortNewest, 0, 0, 0, filters, u.Timezone)
		filteredFilter.InboxOnly = true
		filtered, _ = s.store.Items.CountFiltered(u.ID, filteredFilter)
	}
	web.Render(w, r, basePage("unread", u, homePage(homeData{
		Unread: withTZ(u.Timezone, items), UnreadCount: unread, Sort: sort,
		More:    pageCursorFor(base, items, more, sort, int(cursorID(r, sort))),
		Mode:    s.store.ViewPrefs.Mode(u.ID, "/unread"),
		Filters: filters, FilteredCount: filtered,
		TagOptions:    mergeActiveTags(tagItems(cats), filters),
		FeedOptions:   groupedFeedItems(groupFeedsByAuthor(feeds)),
		AuthorOptions: authors,
	})))
}

// settingsHomeRow is one pinned collection in the settings card, with its
// chosen render method and sort.
type settingsHomeRow struct {
	Collection store.Collection
	Mode       string
	Sort       string
}

// settingsHomeData is the home-screen settings card's data.
type settingsHomeData struct {
	Rows           []settingsHomeRow
	Collections    []store.Collection // the user's collections (auto included), for the add picker
	GridMaxColumns int
	Error          string
}

func (s *Server) settingsHomeData(userID int64, errMsg string) settingsHomeData {
	u, err := s.store.Users.ByID(userID)
	if err != nil {
		return settingsHomeData{Error: errMsg}
	}
	all, _ := s.store.Collections.List(userID)
	byID := make(map[int64]store.Collection, len(all))
	selectable := make([]store.Collection, 0, len(all))
	for _, c := range all {
		byID[c.ID] = c
		selectable = append(selectable, c)
	}
	var rows []settingsHomeRow
	for _, sec := range parseHomeConfig(u.HomeConfig) {
		if c, ok := byID[sec.RefID]; ok {
			rows = append(rows, settingsHomeRow{Collection: c, Mode: normalizeHomeMode(sec.Mode), Sort: normalizeHomeSort(sec.Sort)})
		}
	}
	return settingsHomeData{Rows: rows, Collections: selectable, GridMaxColumns: store.ClampGridColumns(u.GridMaxColumns), Error: errMsg}
}

// settingsHome applies one home-screen card action (add / up / down / remove)
// and re-renders the card. Ordering is handled server-side so no client JS is
// needed to move rows.
func (s *Server) settingsHome(w http.ResponseWriter, r *http.Request) {
	current, _ := auth.UserFrom(r)
	u, err := s.store.Users.ByID(current.ID)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	sections := parseHomeConfig(u.HomeConfig)

	action := r.FormValue("action")
	id, _ := strconv.ParseInt(r.FormValue("collection_id"), 10, 64)

	// Verify ownership of the collection being acted on.
	owned := func(colID int64) bool {
		if colID == 0 {
			return false
		}
		_, err := s.store.Collections.ByID(u.ID, colID)
		return err == nil
	}

	switch action {
	case "add":
		addID, _ := strconv.ParseInt(r.FormValue("add_collection"), 10, 64)
		if owned(addID) && !homeHasSection(sections, addID) && len(sections) < maxHomeSections {
			sections = append(sections, homeSection{Kind: "collection", RefID: addID})
		}
	case "reorder":
		// Drag-and-drop reorder: the client posts the full ordered list of
		// pinned collection ids. Keep only ids that are still pinned and
		// owned; append any section the client omitted so nothing is lost.
		sections = reorderSections(sections, r.Form["order"], owned)
	case "remove":
		sections = removeSection(sections, id)
	case "mode":
		// Set one pinned section's render method (list/grid).
		mode := normalizeHomeMode(r.FormValue("mode"))
		for i := range sections {
			if sections[i].RefID == id {
				sections[i].Mode = mode
			}
		}
	case "sort":
		// Set one pinned section's item sort (newest/oldest/magic).
		sort := normalizeHomeSort(r.FormValue("sort"))
		for i := range sections {
			if sections[i].RefID == id {
				sections[i].Sort = sort
			}
		}
	}

	if err := s.store.Users.SetHomeConfig(u.ID, marshalHomeConfig(sections)); err != nil {
		log.Error("set home config", "err", err)
		renderSettingsHome(w, r, s.settingsHomeData(u.ID, "could not save home screen"))
		return
	}
	web.Render(w, r, settingsHomeCard(s.settingsHomeData(u.ID, "")))
}

// settingsHomeReset clears the home config, restoring the default unread home.
func (s *Server) settingsHomeReset(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	if err := s.store.Users.SetHomeConfig(u.ID, ""); err != nil {
		log.Error("reset home config", "err", err)
		renderSettingsHome(w, r, s.settingsHomeData(u.ID, "could not reset home screen"))
		return
	}
	web.Render(w, r, settingsHomeCard(s.settingsHomeData(u.ID, "")))
}

func renderSettingsHome(w http.ResponseWriter, r *http.Request, d settingsHomeData) {
	w.WriteHeader(http.StatusBadRequest)
	web.Render(w, r, settingsHomeCard(d))
}

func homeHasSection(sections []homeSection, id int64) bool {
	for _, s := range sections {
		if s.RefID == id {
			return true
		}
	}
	return false
}

// reorderSections applies a drag-and-drop reorder: order is the client's full
// list of pinned collection ids, newest-first. Ids that are not owned or not
// currently pinned are dropped, and any pinned section the client omitted is
// appended so a stale client can never lose a pin.
func reorderSections(sections []homeSection, order []string, owned func(int64) bool) []homeSection {
	pinned := make(map[int64]bool, len(sections))
	for _, s := range sections {
		pinned[s.RefID] = true
	}
	seen := make(map[int64]bool, len(order))
	out := make([]homeSection, 0, len(sections))
	for _, raw := range order {
		n, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || seen[n] || !pinned[n] || !owned(n) {
			continue
		}
		seen[n] = true
		out = append(out, homeSection{Kind: "collection", RefID: n, Mode: modeOf(sections, n), Sort: sortOf(sections, n)})
	}
	for _, s := range sections {
		if !seen[s.RefID] {
			out = append(out, s)
		}
	}
	return out
}

// modeOf returns a pinned section's render mode, or "" when it is not pinned.
func modeOf(sections []homeSection, id int64) string {
	for _, s := range sections {
		if s.RefID == id {
			return s.Mode
		}
	}
	return ""
}

// sortOf returns a pinned section's sort, or "" when it is not pinned.
func sortOf(sections []homeSection, id int64) string {
	for _, s := range sections {
		if s.RefID == id {
			return s.Sort
		}
	}
	return ""
}

func removeSection(sections []homeSection, id int64) []homeSection {
	out := sections[:0]
	for _, s := range sections {
		if s.RefID != id {
			out = append(out, s)
		}
	}
	return out
}
