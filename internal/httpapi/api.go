package httpapi

import (
	"encoding/json"
	"github.com/charmbracelet/log"
	"net/http"
	"strconv"

	"github.com/metruzanca/nanoflux/internal/auth"
	"github.com/metruzanca/nanoflux/internal/discover"
	"github.com/metruzanca/nanoflux/internal/feedparse"
	"github.com/metruzanca/nanoflux/internal/store"
)

type apiItem struct {
	ID          int64  `json:"id"`
	FeedID      int64  `json:"feed_id"`
	GUID        string `json:"guid"`
	Title       string `json:"title"`
	Link        string `json:"link"`
	Summary     string `json:"summary"`
	ImageURL    string `json:"image_url,omitempty"`
	PublishedAt string `json:"published_at,omitempty"`
	Read        bool   `json:"read"`
	FeedTitle   string `json:"feed_title"`
	FeedURL     string `json:"feed_url"`
	AuthorID    int64  `json:"author_id"`
	AuthorName  string `json:"author_name"`
}

type apiFeed struct {
	ID         int64  `json:"id"`
	Title      string `json:"title"`
	FeedURL    string `json:"feed_url"`
	HomeURL    string `json:"home_url,omitempty"`
	AuthorID   int64  `json:"author_id"`
	AuthorName string `json:"author_name"`
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		log.Error("write json", "err", err)
	}
}

// maxJSONBody caps a JSON request body. JSON payloads in this API are small,
// and /api/login is unauthenticated.
const maxJSONBody = 1 << 20

func readJSON(w http.ResponseWriter, r *http.Request, v any) error {
	defer r.Body.Close()
	r.Body = http.MaxBytesReader(w, r.Body, maxJSONBody)
	return json.NewDecoder(r.Body).Decode(v)
}

func (s *Server) apiLogin(w http.ResponseWriter, r *http.Request) {
	ip := clientIP(r, s.cfg.TrustProxy)
	if s.loginLimiter.blocked(ip) {
		writeJSON(w, http.StatusTooManyRequests, map[string]string{"error": "too many attempts — try again later"})
		return
	}
	var req struct {
		Username string `json:"username"`
		Password string `json:"password"`
	}
	if err := readJSON(w, r, &req); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid json"})
		return
	}
	u, err := s.store.Users.ByUsername(req.Username)
	if err != nil {
		auth.CheckDummyPassword(req.Password)
		s.loginLimiter.fail(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	if !auth.CheckPassword(u.PasswordHash, req.Password) {
		s.loginLimiter.fail(ip)
		writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "invalid credentials"})
		return
	}
	s.loginLimiter.success(ip)
	token, err := s.auth.CreateSession(u.ID)
	if err != nil {
		log.Error("create session", "err", err)
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	s.auth.SetCookie(w, r, token) // convenience for same-origin web use
	writeJSON(w, http.StatusOK, map[string]any{
		"token":    token,
		"user_id":  u.ID,
		"username": u.Username,
	})
}

func (s *Server) apiUnreadCount(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	n, err := s.store.Items.CountFiltered(u.ID, store.ItemFilter{UnreadOnly: true, InboxOnly: true})
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	library, _ := s.store.Items.CountUnread(u.ID, 0)
	writeJSON(w, http.StatusOK, map[string]int{"count": n, "library_count": library})
}

func (s *Server) apiItems(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	q := r.URL.Query()
	filter := store.ItemFilter{
		UnreadOnly: q.Get("unread") == "1" || q.Get("unread") == "true",
	}
	filter.FeedID, _ = strconv.ParseInt(q.Get("feed"), 10, 64)
	filter.AuthorID, _ = strconv.ParseInt(q.Get("author"), 10, 64)
	filter.CollectionID, _ = strconv.ParseInt(q.Get("collection"), 10, 64)
	if filter.CollectionID != 0 {
		filter.CollectionViews = s.collectionViewFilters(u.ID, filter.CollectionID, u.Timezone)
	}
	filter.BeforeID, _ = strconv.ParseInt(q.Get("before"), 10, 64)
	filter.Limit, _ = strconv.Atoi(q.Get("limit"))

	items, err := s.store.Items.List(u.ID, filter)
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "internal error"})
		return
	}
	out := make([]apiItem, 0, len(items))
	for _, it := range items {
		out = append(out, apiItem{
			ID: it.ID, FeedID: it.FeedID, GUID: it.GUID, Title: it.DisplayTitle(), Link: it.Link,
			Summary: it.Summary, ImageURL: it.ImageURL, PublishedAt: it.PublishedAt, Read: it.Read,
			FeedTitle: it.FeedTitle, FeedURL: it.FeedURL, AuthorID: it.AuthorID, AuthorName: it.AuthorName,
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"items": out})
}

func (s *Server) apiItemRead(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "bad id"})
		return
	}
	read := true
	if body := struct {
		Read *bool `json:"read"`
	}{}; r.ContentLength != 0 {
		_ = readJSON(w, r, &body)
		if body.Read != nil {
			read = *body.Read
		}
	}
	if err := s.store.Items.SetRead(u.ID, id, read); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "item not found"})
		return
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true, "read": read})
}

func (s *Server) apiDiscover(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)
	var req struct {
		URL string `json:"url"`
	}
	if err := readJSON(w, r, &req); err != nil || req.URL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "url required"})
		return
	}
	pageURL := normalizeURL(req.URL)
	if msg := invalidURL(pageURL); msg != "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": msg})
		return
	}
	// Use the same plugin-first discovery as the web add-feed flow: a plugin
	// derives some feeds from the page URL with no request, and the generic
	// crawler alone would report "no feeds" for them.
	candidates, err := s.discoverCandidates(r.Context(), pageURL)
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": feedPreviewError(err)})
		return
	}
	saved := s.savedFeedsFor(u.ID)
	type apiCandidate struct {
		discover.Candidate
		Saved         bool   `json:"saved"`
		SavedFeedID   int64  `json:"saved_feed_id,omitempty"`
		SavedAuthorID int64  `json:"saved_author_id,omitempty"`
		SavedURL      string `json:"saved_url,omitempty"`
	}
	out := make([]apiCandidate, 0, len(candidates))
	for _, c := range candidates {
		ref := saved.saved(c.FeedURL)
		out = append(out, apiCandidate{
			Candidate:     c,
			Saved:         ref.FeedID != 0,
			SavedFeedID:   ref.FeedID,
			SavedAuthorID: ref.AuthorID,
			SavedURL:      authorFeedURL(ref.AuthorID, ref.FeedID),
		})
	}
	writeJSON(w, http.StatusOK, map[string]any{"url": pageURL, "accent": u.AccentColor, "candidates": out})
}

func (s *Server) apiSave(w http.ResponseWriter, r *http.Request) {
	u, _ := auth.UserFrom(r)

	var req struct {
		FeedURL  string `json:"feed_url"`
		Title    string `json:"title,omitempty"`
		HomeURL  string `json:"home_url,omitempty"`
		AuthorID int64  `json:"author_id"`
		Author   *struct {
			Name string `json:"name"`
		} `json:"author,omitempty"`
		CollectionID int64 `json:"collection_id"`
	}
	if err := readJSON(w, r, &req); err != nil || req.FeedURL == "" {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "feed_url required"})
		return
	}

	// Confirm the URL is a real feed before saving, unless a plugin derives it
	// from the URL shape alone, whose feed sits behind a tight anonymous rate
	// limit — the candidate supplies the metadata without spending a request.
	title := req.Title
	homeURL := req.HomeURL
	var derivedAuthor string
	if c, ok := s.derivedCandidate(r.Context(), req.FeedURL); ok {
		req.FeedURL = c.FeedURL
		derivedAuthor = c.AuthorName
		if homeURL == "" {
			homeURL = c.HomeURL
		}
		if title == "" {
			title = c.Title
		}
	} else {
		client := s.client
		res, err := feedparse.Fetch(r.Context(), req.FeedURL, client, "", "")
		if err != nil {
			log.Warn("api save: not a feed", "url", req.FeedURL, "err", err)
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "could not read a feed at that url"})
			return
		}
		// The entered page URL wins over the feed's own advertised home (for
		// example, a site's handle page rather than its canonical feed URL).
		if homeURL == "" {
			homeURL = res.Feed.HomeURL
		}
		if title == "" {
			title = res.Feed.Title
		}
	}
	if title == "" {
		title = req.FeedURL
	}

	// A URL already in the library is the same feed. With no explicit author in
	// the request, return the existing feed and its primary author instead of
	// auto-creating a duplicate author.
	if req.AuthorID == 0 && req.Author == nil {
		if existing, ok := s.store.Feeds.FindByURL(u.ID, req.FeedURL); ok {
			name := existing.Title
			if existing.AuthorID != 0 {
				if a, err := s.store.Authors.ByID(u.ID, existing.AuthorID); err == nil {
					name = a.Name
				}
			}
			writeJSON(w, http.StatusOK, apiFeed{
				ID: existing.ID, Title: existing.Title, FeedURL: existing.FeedURL, HomeURL: existing.HomeURL,
				AuthorID: existing.AuthorID, AuthorName: name,
			})
			return
		}
	}
	// Resolve the author: an existing id, one created from the provided object,
	// or (every feed needs an author) one auto-created from the feed itself.
	authorID := req.AuthorID
	if authorID == 0 && req.Author != nil {
		if req.Author.Name == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "author name required"})
			return
		}
		a, err := s.store.Authors.Create(u.ID, req.Author.Name, "", "")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create author failed"})
			return
		}
		authorID = a.ID
	}
	if authorID == 0 {
		newName := title
		if derivedAuthor != "" {
			newName = derivedAuthor
		}
		a, err := s.store.Authors.Create(u.ID, newName, "", "")
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create author failed"})
			return
		}
		authorID = a.ID
	} else if _, err := s.store.Authors.ByID(u.ID, authorID); err != nil {
		writeJSON(w, http.StatusNotFound, map[string]string{"error": "author not found"})
		return
	}

	if existing, ok := s.store.Feeds.FindByURL(u.ID, req.FeedURL); ok {
		if err := s.store.Feeds.AddAuthor(u.ID, existing.ID, authorID); err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "attach feed failed"})
			return
		}
		if _, err := s.store.Claims.RebuildAuthor(u.ID, authorID); err != nil {
			log.Error("rebuild claims after api attach", "author_id", authorID, "err", err)
		}
		if req.CollectionID != 0 {
			if err := s.store.Collections.AddAuthor(u.ID, req.CollectionID, authorID); err != nil {
				log.Error("add to collection", "collection_id", req.CollectionID, "err", err)
			}
		}
		s.pollFeedNow()
		author, _ := s.store.Authors.ByID(u.ID, authorID)
		writeJSON(w, http.StatusOK, apiFeed{
			ID: existing.ID, Title: existing.Title, FeedURL: existing.FeedURL, HomeURL: existing.HomeURL,
			AuthorID: authorID, AuthorName: author.Name,
		})
		return
	}
	f, err := s.store.Feeds.CreateWithPlugin(u.ID, authorID, title, req.FeedURL, homeURL, "", s.pluginNameFor(req.FeedURL), s.defaultPollIntervalSec(req.FeedURL))
	if err != nil {
		writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "create feed failed"})
		return
	}
	if _, err := s.store.Claims.RebuildAuthor(u.ID, authorID); err != nil {
		log.Error("rebuild claims after api feed", "author_id", authorID, "err", err)
	}
	if req.CollectionID != 0 {
		if err := s.store.Collections.AddAuthor(u.ID, req.CollectionID, authorID); err != nil {
			log.Error("add to collection", "collection_id", req.CollectionID, "err", err)
		}
	}
	s.pollFeedNow()

	author, _ := s.store.Authors.ByID(u.ID, authorID)
	writeJSON(w, http.StatusOK, apiFeed{
		ID: f.ID, Title: f.Title, FeedURL: f.FeedURL, HomeURL: f.HomeURL,
		AuthorID: authorID, AuthorName: author.Name,
	})
}
