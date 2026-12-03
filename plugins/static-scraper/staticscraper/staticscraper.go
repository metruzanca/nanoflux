// Package staticscraper serves nanoflux's generic static site integration as an
// out-of-process plugin. It reads a server-rendered listing page with CSS
// selectors and turns each matched row into a feed item.
//
// Site rules are instance-wide plugin settings, not per-feed state: a rule
// claims a domain (plus an optional path prefix) and every feed on that domain
// is scraped with it. The plugin never follows pagination, because it is for a
// page whose data is all present on the first fetch.
package staticscraper

import (
	"bytes"
	"context"
	"crypto/sha1"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"log"
	"net/url"
	"strings"
	"sync"
	"time"

	"github.com/PuerkitoBio/goquery"

	"github.com/metruzanca/nanoflux/pluginapi"
)

// Name is the plugin's stable identifier (stored in feeds.plugin_name).
const Name = "static-scraper"

// readme is the plugin's Markdown documentation, shown in the app's docs modal.
//
//go:embed readme.md
var readme string

// userAgent is a current desktop Chrome identity. A generic static site or a
// lightweight bot check treats a browser agent better than the app default.
// The host owns the User-Agent and does not allow a per-request override.
const userAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"

// siteRule is one configured domain scrape. PathPrefix empty claims every path
// on the domain.
type siteRule struct {
	Domain     string            `json:"domain"`
	PathPrefix string            `json:"path_prefix"`
	Item       string            `json:"item"`
	Title      string            `json:"title"`
	Link       string            `json:"link"`
	Summary    string            `json:"summary"`
	Image      string            `json:"image"`
	Date       string            `json:"date"`
	DateLayout string            `json:"date_layout"`
	FeedTitle  string            `json:"feed_title"`
	HomeURL    string            `json:"home_url"`
	Categories []string          `json:"categories"`
	Headers    map[string]string `json:"headers"`
}

// configFile is the JSON document stored in the plugin's "sites" setting.
type configFile struct {
	Sites []siteRule `json:"sites"`
}

// Plugin is the static-scraper Fetcher.
type Plugin struct {
	mu      sync.RWMutex
	rules   []siteRule
	lastErr string // last configuration parse error, cleared on a valid save
}

var (
	_ pluginapi.Fetcher      = (*Plugin)(nil)
	_ pluginapi.Configurable = (*Plugin)(nil)
)

// New returns an unconfigured plugin. The host pushes the stored rules through
// Configure at load and after every admin save.
func New() *Plugin { return &Plugin{} }

func (*Plugin) Meta() pluginapi.Meta {
	return pluginapi.Meta{
		Name:       Name,
		APIVersion: pluginapi.APIVersion,
		UserAgent:  userAgent,
		Summary:    "Scrape a static listing page with per-domain CSS selectors",
	}
}

// Docs returns this plugin's Markdown documentation.
func (*Plugin) Docs() string { return readme }

// Settings declares the one JSON ruleset the plugin reads.
func (*Plugin) Settings() []pluginapi.SettingField {
	return []pluginapi.SettingField{{
		Name:        "sites",
		Label:       "site rules (JSON)",
		Kind:        "textarea",
		Placeholder: `{"sites":[{"domain":"example.com","item":"article","link":"h2 a"}]}`,
		Help:        "One rule per domain, with optional path_prefix. See the plugin docs for every selector and header field.",
	}}
}

// Configure parses the ruleset. Invalid JSON keeps the previous valid rules and
// records the error so Fetch can explain why a page is not claimed.
func (p *Plugin) Configure(values map[string]string) {
	raw := strings.TrimSpace(values["sites"])
	if raw == "" {
		p.mu.Lock()
		p.rules = nil
		p.lastErr = ""
		p.mu.Unlock()
		return
	}
	rules, err := parseRules([]byte(raw))
	if err != nil {
		log.Printf("static-scraper: invalid sites setting: %v", err)
		p.mu.Lock()
		p.lastErr = "invalid sites setting: " + err.Error()
		p.mu.Unlock()
		return
	}
	p.mu.Lock()
	p.rules = rules
	p.lastErr = ""
	p.mu.Unlock()
}

// Match handles discovery, fetch and docs for any URL a configured rule claims.
func (p *Plugin) Match(u *url.URL, cap pluginapi.Capability) bool {
	switch cap {
	case pluginapi.CapDiscover, pluginapi.CapFetch, pluginapi.CapDocs:
		_, ok := p.ruleFor(u)
		return ok
	default:
		return false
	}
}

// Discover offers the entered page as the feed itself, with the rule's title
// when it has one. Derived tells the host not to fetch the page just to
// validate it: the page is the feed, and fetching it with generic headers would
// miss a rule's Cookie or Referer.
func (p *Plugin) Discover(_ context.Context, pageURL string, _ pluginapi.Host) ([]pluginapi.Candidate, error) {
	u, err := url.Parse(pageURL)
	if err != nil {
		return nil, pluginapi.ErrUnsupportedCapability
	}
	rule, ok := p.ruleFor(u)
	if !ok {
		return nil, pluginapi.ErrUnsupportedCapability
	}
	title := rule.FeedTitle
	if title == "" {
		title = u.Hostname()
	}
	return []pluginapi.Candidate{{
		FeedURL: pageURL,
		Title:   title,
		HomeURL: homeURL(rule, u),
		Derived: true,
	}}, nil
}

// Fetch reads the page and turns each rule-matched row into an item.
func (p *Plugin) Fetch(ctx context.Context, req pluginapi.FetchRequest, h pluginapi.Host) (pluginapi.Result, error) {
	u, err := url.Parse(req.URL)
	if err != nil {
		return pluginapi.Result{}, err
	}
	rule, ok := p.ruleFor(u)
	if !ok {
		p.mu.RLock()
		configErr := p.lastErr
		p.mu.RUnlock()
		if configErr != "" {
			return pluginapi.Result{}, errors.New("static-scraper: " + configErr)
		}
		return pluginapi.Result{}, errors.New("static-scraper: no site rule matches this URL")
	}

	body, err := p.get(ctx, u, rule, h)
	if err != nil {
		return pluginapi.Result{}, err
	}
	doc, err := goquery.NewDocumentFromReader(bytes.NewReader(body))
	if err != nil {
		return pluginapi.Result{}, fmt.Errorf("static-scraper: parse page: %w", err)
	}

	items := parseItems(doc, u, rule)
	if len(items) == 0 {
		return pluginapi.Result{}, fmt.Errorf("static-scraper: no items matched %q on %s", rule.Item, u.Hostname())
	}

	title := rule.FeedTitle
	if title == "" {
		title = pageTitle(doc)
	}
	if title == "" {
		title = u.Hostname()
	}
	return pluginapi.Result{
		Feed: pluginapi.Feed{
			Title:   title,
			HomeURL: homeURL(rule, u),
		},
		Items: items,
	}, nil
}

// get performs the host-mediated page request with the rule's headers.
func (p *Plugin) get(ctx context.Context, u *url.URL, rule siteRule, h pluginapi.Host) ([]byte, error) {
	headers := map[string]string{
		"Accept": "text/html,application/xhtml+xml,application/xml;q=0.9,*/*;q=0.8",
	}
	for k, v := range rule.Headers {
		headers[k] = v
	}
	if !hasHeader(headers, "Referer") {
		headers["Referer"] = u.String()
	}
	resp, err := h.Do(ctx, pluginapi.HTTPRequest{Method: "GET", URL: u.String(), Headers: headers})
	if err != nil {
		return nil, err
	}
	if resp.RateLimited {
		return nil, &pluginapi.RateLimit{URL: u.String(), Status: resp.Status, RetryAfter: resp.RetryAfter}
	}
	if resp.Status >= 400 {
		return nil, &pluginapi.StatusError{Code: resp.Status, URL: u.String()}
	}
	return resp.Body, nil
}

// ruleFor returns the first configured rule that claims u.
func (p *Plugin) ruleFor(u *url.URL) (siteRule, bool) {
	if u == nil {
		return siteRule{}, false
	}
	host := strings.TrimSuffix(strings.ToLower(u.Hostname()), ".")
	path := u.Path
	if path == "" {
		path = "/"
	}
	p.mu.RLock()
	defer p.mu.RUnlock()
	for _, rule := range p.rules {
		if !domainMatches(host, rule.Domain) {
			continue
		}
		if rule.PathPrefix != "" && !strings.HasPrefix(path, rule.PathPrefix) {
			continue
		}
		return rule, true
	}
	return siteRule{}, false
}

// parseRules decodes and validates the configured ruleset.
func parseRules(raw []byte) ([]siteRule, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	var cfg configFile
	if err := dec.Decode(&cfg); err != nil {
		return nil, err
	}
	out := make([]siteRule, 0, len(cfg.Sites))
	for i, rule := range cfg.Sites {
		rule.Domain = normalizeDomain(rule.Domain)
		if rule.Domain == "" {
			return nil, fmt.Errorf("rule %d: domain is required", i+1)
		}
		if strings.TrimSpace(rule.Item) == "" {
			return nil, fmt.Errorf("rule %d: item is required", i+1)
		}
		rule.PathPrefix = normalizePathPrefix(rule.PathPrefix)
		out = append(out, rule)
	}
	return out, nil
}

// normalizeDomain accepts a bare host or a full URL and returns a lowercase
// hostname without a port or trailing dot.
func normalizeDomain(raw string) string {
	s := strings.TrimSpace(strings.ToLower(raw))
	if s == "" {
		return ""
	}
	if strings.Contains(s, "://") {
		if u, err := url.Parse(s); err == nil && u.Hostname() != "" {
			return strings.TrimSuffix(u.Hostname(), ".")
		}
	}
	if i := strings.IndexByte(s, '/'); i >= 0 {
		s = s[:i]
	}
	if u, err := url.Parse("//" + s); err == nil && u.Hostname() != "" {
		s = u.Hostname()
	}
	return strings.TrimSuffix(s, ".")
}

// normalizePathPrefix keeps a configured prefix rooted and without a trailing
// slash, so "/blog/" and "/blog" behave the same.
func normalizePathPrefix(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		s = "/" + s
	}
	if s != "/" {
		s = strings.TrimSuffix(s, "/")
	}
	return s
}

// domainMatches reports whether host is domain or one of its subdomains.
func domainMatches(host, domain string) bool {
	return host == domain || strings.HasSuffix(host, "."+domain)
}

func hasHeader(headers map[string]string, name string) bool {
	for k := range headers {
		if strings.EqualFold(k, name) {
			return true
		}
	}
	return false
}

func homeURL(rule siteRule, u *url.URL) string {
	if strings.TrimSpace(rule.HomeURL) != "" {
		return strings.TrimSpace(rule.HomeURL)
	}
	return u.Scheme + "://" + u.Host
}

// pageTitle returns the page's <title>, then its og:title, collapsed to one
// line. It never returns the site name alone from a missing title.
func pageTitle(doc *goquery.Document) string {
	if title := collapse(doc.Find("title").First().Text()); title != "" {
		return title
	}
	if og, ok := doc.Find(`meta[property="og:title"]`).First().Attr("content"); ok {
		return collapse(og)
	}
	return ""
}

// parseItems extracts every row the rule's item selector matches.
func parseItems(doc *goquery.Document, base *url.URL, rule siteRule) []pluginapi.Item {
	out := make([]pluginapi.Item, 0)
	seen := map[string]bool{}
	doc.Find(rule.Item).Each(func(_ int, row *goquery.Selection) {
		it, ok := itemFor(row, base, rule)
		if !ok || seen[it.Identity] {
			return
		}
		seen[it.Identity] = true
		out = append(out, it)
	})
	return out
}

// itemFor builds one item from a row. It only rejects a row that carries no
// usable identity: a title, link, date, or text.
func itemFor(row *goquery.Selection, base *url.URL, rule siteRule) (pluginapi.Item, bool) {
	title := extract(row, rule.Title, modeText)
	if title == "" {
		title = collapse(row.Find("h1, h2, h3").First().Text())
	}
	if title == "" {
		title = collapse(row.Text())
	}
	title = clampRunes(title, 300)

	link := ""
	if rule.Link != "" {
		link = resolveURL(base, extract(row, rule.Link, modeAttrHref))
	}
	if link == "" {
		if href, ok := row.Find("a[href]").First().Attr("href"); ok {
			link = resolveURL(base, href)
		}
	}

	date := extractDate(row, rule.Date, rule.DateLayout)

	summary := extractSummary(row, rule.Summary, base)
	image := extractImage(row, rule.Image, base)
	if summary == "" && image != "" {
		summary = `<img src="` + html.EscapeString(image) + `" alt=""/>`
	}

	identity := ""
	if link != "" {
		identity = "static:" + link
	} else {
		identity = fallbackIdentity(title, date, collapse(row.Text()))
		if title == "" && date == "" && collapse(row.Text()) == "" {
			return pluginapi.Item{}, false
		}
	}

	return pluginapi.Item{
		GUID:        identity,
		Identity:    identity,
		Title:       title,
		Link:        link,
		Summary:     summary,
		ImageURL:    image,
		PublishedAt: date,
		Categories:  extractCategories(row, rule.Categories),
	}, true
}

// fallbackIdentity hashes the row's visible content for a page with no links.
func fallbackIdentity(title, date, text string) string {
	sum := sha1.Sum([]byte(title + "\x00" + date + "\x00" + text))
	return "static:" + hex.EncodeToString(sum[:])
}

// extraction modes for a selector suffix.
const (
	modeDefault = iota
	modeText
	modeHTML
	modeAttrHref
)

// selector is a parsed selector with its optional ::suffix.
type selector struct {
	css  string
	mode int
	attr string
}

// parseSelector splits a selector from its ::text, ::html, or ::attr(name)
// suffix. A malformed suffix is left as part of the CSS selector.
func parseSelector(raw string) selector {
	raw = strings.TrimSpace(raw)
	i := strings.LastIndex(raw, "::")
	if i < 0 {
		return selector{css: raw, mode: modeDefault}
	}
	css := strings.TrimSpace(raw[:i])
	suffix := strings.TrimSpace(raw[i+2:])
	switch {
	case suffix == "text":
		return selector{css: css, mode: modeText}
	case suffix == "html":
		return selector{css: css, mode: modeHTML}
	case strings.HasPrefix(suffix, "attr(") && strings.HasSuffix(suffix, ")"):
		return selector{css: css, mode: modeAttrHref, attr: strings.TrimSpace(suffix[5 : len(suffix)-1])}
	default:
		return selector{css: raw, mode: modeDefault}
	}
}

// extract returns a field by selector and default mode.
func extract(row *goquery.Selection, raw string, def int) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	spec := parseSelector(raw)
	if spec.css == "" {
		return ""
	}
	node := findFirst(row, spec.css)
	if node == nil {
		return ""
	}
	mode := spec.mode
	if mode == modeDefault {
		mode = def
	}
	switch mode {
	case modeText:
		return collapse(node.Text())
	case modeHTML:
		inner, _ := node.Html()
		return strings.TrimSpace(inner)
	case modeAttrHref:
		attr := spec.attr
		if attr == "" {
			attr = "href"
		}
		v, _ := node.Attr(attr)
		return strings.TrimSpace(v)
	default:
		return collapse(node.Text())
	}
}

// extractSummary returns a row's body. Inner HTML is the default, with relative
// URLs resolved so the stored body still works later.
func extractSummary(row *goquery.Selection, raw string, base *url.URL) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	spec := parseSelector(raw)
	node := findFirst(row, spec.css)
	if node == nil {
		return ""
	}
	switch spec.mode {
	case modeText:
		text := collapse(node.Text())
		if text == "" {
			return ""
		}
		return "<p>" + html.EscapeString(text) + "</p>"
	case modeAttrHref:
		attr := spec.attr
		if attr == "" {
			attr = "html"
		}
		v, _ := node.Attr(attr)
		return strings.TrimSpace(v)
	}
	clone := node.Clone()
	absolutize(clone, base)
	body, _ := clone.Html()
	body = strings.TrimSpace(body)
	if body != "" {
		return body
	}
	text := collapse(node.Text())
	if text == "" {
		return ""
	}
	return "<p>" + html.EscapeString(text) + "</p>"
}

// extractImage returns a thumbnail URL. It falls back to the lazy-load
// attributes common on static sites.
func extractImage(row *goquery.Selection, raw string, base *url.URL) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	spec := parseSelector(raw)
	node := findFirst(row, spec.css)
	if node == nil {
		return ""
	}
	if spec.mode == modeAttrHref && spec.attr != "" {
		v, _ := node.Attr(spec.attr)
		return resolveURL(base, strings.TrimSpace(v))
	}
	for _, attr := range []string{"src", "data-src", "data-original"} {
		if v, ok := node.Attr(attr); ok && strings.TrimSpace(v) != "" {
			return resolveURL(base, strings.TrimSpace(v))
		}
	}
	return ""
}

// extractDate parses a row's date, preferring a time element's datetime
// attribute, then its text. An explicit ::attr(name) uses only that attribute.
func extractDate(row *goquery.Selection, raw, layout string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	spec := parseSelector(raw)
	node := findFirst(row, spec.css)
	if node == nil {
		return ""
	}
	value := ""
	switch spec.mode {
	case modeAttrHref:
		attr := spec.attr
		if attr == "" {
			attr = "datetime"
		}
		value, _ = node.Attr(attr)
		value = strings.TrimSpace(value)
	case modeText, modeHTML:
		value = collapse(node.Text())
	default:
		if dt, ok := node.Attr("datetime"); ok && strings.TrimSpace(dt) != "" {
			value = strings.TrimSpace(dt)
		} else {
			value = collapse(node.Text())
		}
	}
	return parseDate(value, layout)
}

// extractCategories collects the text of every node matched by each selector.
func extractCategories(row *goquery.Selection, selectors []string) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		v := collapse(raw)
		if v == "" || seen[strings.ToLower(v)] {
			return
		}
		seen[strings.ToLower(v)] = true
		out = append(out, v)
	}
	for _, raw := range selectors {
		spec := parseSelector(raw)
		if spec.css == "" {
			continue
		}
		findAll(row, spec.css).Each(func(_ int, node *goquery.Selection) {
			switch spec.mode {
			case modeAttrHref:
				attr := spec.attr
				if attr == "" {
					attr = "href"
				}
				v, _ := node.Attr(attr)
				add(v)
			default:
				add(node.Text())
			}
		})
	}
	return out
}

// findFirst returns the first node matching css inside row, including row
// itself. It returns nil for no match.
func findFirst(row *goquery.Selection, css string) *goquery.Selection {
	if row.Is(css) {
		return row
	}
	node := row.Find(css).First()
	if node.Length() == 0 {
		return nil
	}
	return node
}

// findAll returns every node matching css inside row, including row itself.
func findAll(row *goquery.Selection, css string) *goquery.Selection {
	if row.Is(css) {
		return row
	}
	return row.Find(css)
}

// absolutize resolves href, src, and srcset inside sel against base.
func absolutize(sel *goquery.Selection, base *url.URL) {
	if base == nil {
		return
	}
	nodes := sel
	if sel.Find("*").Length() > 0 {
		nodes = nodes.AddSelection(sel.Find("*"))
	}
	nodes.Each(func(_ int, node *goquery.Selection) {
		for _, attr := range []string{"href", "src"} {
			if v, ok := node.Attr(attr); ok {
				node.SetAttr(attr, resolveURL(base, strings.TrimSpace(v)))
			}
		}
		if v, ok := node.Attr("srcset"); ok {
			node.SetAttr("srcset", resolveSrcset(base, v))
		}
	})
}

// resolveSrcset resolves every candidate URL in a srcset attribute.
func resolveSrcset(base *url.URL, raw string) string {
	parts := strings.Split(raw, ",")
	for i, part := range parts {
		fields := strings.Fields(strings.TrimSpace(part))
		if len(fields) == 0 {
			continue
		}
		fields[0] = resolveURL(base, fields[0])
		parts[i] = strings.Join(fields, " ")
	}
	return strings.Join(parts, ", ")
}

// resolveURL resolves raw against base and leaves an unparseable value alone.
func resolveURL(base *url.URL, raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" || base == nil {
		return raw
	}
	ref, err := url.Parse(raw)
	if err != nil {
		return raw
	}
	return base.ResolveReference(ref).String()
}

// collapse trims and collapses internal whitespace to one space.
func collapse(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

// clampRunes limits s to n runes without splitting a multi-byte character.
func clampRunes(s string, n int) string {
	if n <= 0 {
		return ""
	}
	runes := []rune(s)
	if len(runes) <= n {
		return s
	}
	return strings.TrimSpace(string(runes[:n]))
}

// dateLayouts are tried in order when a rule does not declare a layout.
var dateLayouts = []string{
	time.RFC3339,
	time.RFC3339Nano,
	time.RFC1123Z,
	time.RFC1123,
	time.RFC822Z,
	time.RFC822,
	"2006-01-02T15:04:05",
	"2006-01-02 15:04:05",
	"2006-01-02",
	"02 Jan 2006",
	"2 Jan 2006",
	"Jan 2, 2006",
	"January 2, 2006",
	"01/02/2006",
	"02/01/2006",
}

// parseDate normalizes a date to the host's UTC storage format.
func parseDate(raw, layout string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if layout != "" {
		if t, err := time.Parse(layout, raw); err == nil {
			return t.UTC().Format("2006-01-02 15:04:05")
		}
		return ""
	}
	for _, candidate := range dateLayouts {
		if t, err := time.Parse(candidate, raw); err == nil {
			return t.UTC().Format("2006-01-02 15:04:05")
		}
	}
	return ""
}
