package staticscraper

import (
	"context"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/metruzanca/nanoflux/pluginapi"
)

type hostFunc func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error)

func (h hostFunc) Do(ctx context.Context, req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
	return h(ctx, req)
}
func (hostFunc) Now() time.Time      { return time.Now().UTC() }
func (hostFunc) Logf(string, ...any) {}

const listingFixture = `<html><head><title>Example Blog</title></head><body>
<article class="post">
<h2><a href="/posts/one">First post</a></h2>
<time datetime="2026-01-02">Jan 2</time>
<img class="cover" data-src="/img/one.jpg"/>
<div class="post-body"><p>Hello <a href="/about">about</a></p><img src="/inline.png"/></div>
<a class="tag" href="/t/cats">Cats</a><a class="tag" href="/t/dogs">Dogs</a>
</article>
<article class="post">
<h2><a href="/posts/two">Second post</a></h2>
<time datetime="2026-01-03">Jan 3</time>
<div class="post-body"><p>No image here.</p></div>
</article>
</body></html>`

const validConfig = `{
  "sites": [{
    "domain": "example.com",
    "path_prefix": "/blog",
    "item": "article.post",
    "title": "h2 a",
    "link": "h2 a",
    "summary": ".post-body",
    "image": "img.cover",
    "date": "time",
    "categories": [".tag"],
    "headers": {"Cookie": "session=abc123", "Referer": "https://referer.example/"}
  }]
}`

func configured(t *testing.T) *Plugin {
	t.Helper()
	p := New()
	p.Configure(map[string]string{"sites": validConfig})
	return p
}

func fixtureHost(got *pluginapi.HTTPRequest) hostFunc {
	return func(_ context.Context, req pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		if got != nil {
			*got = req
		}
		return pluginapi.HTTPResponse{Status: 200, Body: []byte(listingFixture)}, nil
	}
}

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func TestMatchAndRuleFor(t *testing.T) {
	p := configured(t)
	cases := []struct {
		url  string
		want bool
	}{
		{"https://example.com/blog/list", true},
		{"https://www.example.com/blog/list", true},
		{"https://example.com/blog", true},
		{"https://example.com/blogger", true},
		{"https://example.com/other", false},
		{"https://other.example/blog/list", false},
		{"https://example.com/blog/post/1", true},
	}
	for _, c := range cases {
		u := mustURL(t, c.url)
		for _, cap := range []pluginapi.Capability{pluginapi.CapDiscover, pluginapi.CapFetch, pluginapi.CapDocs} {
			if got := p.Match(u, cap); got != c.want {
				t.Errorf("Match(%s, %d) = %v, want %v", c.url, cap, got, c.want)
			}
		}
	}
	if p.Match(mustURL(t, "https://example.com/blog/list"), pluginapi.CapRender) {
		t.Error("render should not be claimed")
	}
}

func TestFirstMatchingRuleWins(t *testing.T) {
	p := New()
	p.Configure(map[string]string{"sites": `{"sites":[
		{"domain":"example.com","path_prefix":"/special","item":"article","feed_title":"special"},
		{"domain":"example.com","item":"article","feed_title":"general"}
	]}`})
	rule, ok := p.ruleFor(mustURL(t, "https://example.com/special/page"))
	if !ok || rule.FeedTitle != "special" {
		t.Fatalf("special rule = %+v, ok=%v", rule, ok)
	}
	rule, ok = p.ruleFor(mustURL(t, "https://example.com/other"))
	if !ok || rule.FeedTitle != "general" {
		t.Fatalf("general rule = %+v, ok=%v", rule, ok)
	}
}

func TestConfigureRejectsBadRules(t *testing.T) {
	p := New()
	p.Configure(map[string]string{"sites": `{"sites":[{"domain":"","item":"article"}]}`})
	if p.Match(mustURL(t, "https://example.com/"), pluginapi.CapFetch) {
		t.Fatal("a rule without a domain must not match")
	}

	p.Configure(map[string]string{"sites": `{"sites":[{"domain":"example.com"}]}`})
	if p.Match(mustURL(t, "https://example.com/"), pluginapi.CapFetch) {
		t.Fatal("a rule without an item selector must not match")
	}
}

func TestInvalidConfigKeepsPreviousRules(t *testing.T) {
	p := configured(t)
	p.Configure(map[string]string{"sites": `{not json`})
	if !p.Match(mustURL(t, "https://example.com/blog/list"), pluginapi.CapFetch) {
		t.Fatal("a bad save must keep the last valid rules")
	}
	_, err := p.Fetch(context.Background(), pluginapi.FetchRequest{URL: "https://example.com/elsewhere"}, fixtureHost(nil))
	if err == nil || !strings.Contains(err.Error(), "invalid sites setting") {
		t.Fatalf("unmatched fetch error = %v", err)
	}
}

func TestDiscoverDerivesFeedFromPage(t *testing.T) {
	p := configured(t)
	cs, err := p.Discover(context.Background(), "https://example.com/blog/list", fixtureHost(nil))
	if err != nil {
		t.Fatal(err)
	}
	if len(cs) != 1 || cs[0].FeedURL != "https://example.com/blog/list" || !cs[0].Derived {
		t.Fatalf("candidates = %+v", cs)
	}
	if cs[0].HomeURL != "https://example.com" {
		t.Errorf("home = %q", cs[0].HomeURL)
	}
	if cs[0].Title != "example.com" {
		t.Errorf("title = %q", cs[0].Title)
	}
}

func TestFetchBuildsItems(t *testing.T) {
	p := configured(t)
	var got pluginapi.HTTPRequest
	res, err := p.Fetch(context.Background(), pluginapi.FetchRequest{URL: "https://example.com/blog/list"}, fixtureHost(&got))
	if err != nil {
		t.Fatal(err)
	}
	if got.URL != "https://example.com/blog/list" {
		t.Errorf("request url = %q", got.URL)
	}
	if got.Headers["Cookie"] != "session=abc123" {
		t.Errorf("cookie = %q", got.Headers["Cookie"])
	}
	if got.Headers["Referer"] != "https://referer.example/" {
		t.Errorf("referer = %q", got.Headers["Referer"])
	}
	if res.Feed.Title != "Example Blog" {
		t.Errorf("feed title = %q", res.Feed.Title)
	}
	if res.Feed.HomeURL != "https://example.com" {
		t.Errorf("home = %q", res.Feed.HomeURL)
	}
	if len(res.Items) != 2 {
		t.Fatalf("items = %d, want 2", len(res.Items))
	}

	it := res.Items[0]
	if it.Title != "First post" {
		t.Errorf("title = %q", it.Title)
	}
	if it.Link != "https://example.com/posts/one" {
		t.Errorf("link = %q", it.Link)
	}
	if it.Identity != "static:https://example.com/posts/one" || it.GUID != it.Identity {
		t.Errorf("identity = %q guid = %q", it.Identity, it.GUID)
	}
	if it.ImageURL != "https://example.com/img/one.jpg" {
		t.Errorf("image = %q", it.ImageURL)
	}
	if it.PublishedAt != "2026-01-02 00:00:00" {
		t.Errorf("published = %q", it.PublishedAt)
	}
	if !strings.Contains(it.Summary, `href="https://example.com/about"`) ||
		!strings.Contains(it.Summary, `src="https://example.com/inline.png"`) {
		t.Errorf("summary URLs not absolute: %s", it.Summary)
	}
	if len(it.Categories) != 2 || it.Categories[0] != "Cats" || it.Categories[1] != "Dogs" {
		t.Errorf("categories = %v", it.Categories)
	}

	// A row with no image gets no summary image and no broken date.
	second := res.Items[1]
	if second.ImageURL != "" {
		t.Errorf("second image = %q", second.ImageURL)
	}
	if second.PublishedAt != "2026-01-03 00:00:00" {
		t.Errorf("second published = %q", second.PublishedAt)
	}
}

func TestFetchDeduplicatesRows(t *testing.T) {
	p := configured(t)
	body := `<html><body>
<article class="post"><h2><a href="/posts/one">One</a></h2></article>
<article class="post"><h2><a href="/posts/one">One again</a></h2></article>
</body></html>`
	host := func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{Status: 200, Body: []byte(body)}, nil
	}
	res, err := p.Fetch(context.Background(), pluginapi.FetchRequest{URL: "https://example.com/blog/list"}, hostFunc(host))
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Items) != 1 {
		t.Fatalf("items = %d, want 1", len(res.Items))
	}
}

func TestFetchNoMatches(t *testing.T) {
	p := configured(t)
	host := func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{Status: 200, Body: []byte(`<html><body>nothing</body></html>`)}, nil
	}
	_, err := p.Fetch(context.Background(), pluginapi.FetchRequest{URL: "https://example.com/blog/list"}, hostFunc(host))
	if err == nil || !strings.Contains(err.Error(), "no items matched") {
		t.Fatalf("error = %v", err)
	}
}

func TestFetchRateLimitAndStatus(t *testing.T) {
	p := configured(t)
	rate := func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{Status: 429, RateLimited: true, RetryAfter: time.Minute}, nil
	}
	if _, err := p.Fetch(context.Background(), pluginapi.FetchRequest{URL: "https://example.com/blog/list"}, hostFunc(rate)); err == nil {
		t.Fatal("rate limit should be an error")
	} else if _, ok := err.(*pluginapi.RateLimit); !ok {
		t.Fatalf("error type = %T", err)
	}

	missing := func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{Status: 404}, nil
	}
	if _, err := p.Fetch(context.Background(), pluginapi.FetchRequest{URL: "https://example.com/blog/list"}, hostFunc(missing)); err == nil {
		t.Fatal("404 should be an error")
	} else if _, ok := err.(*pluginapi.StatusError); !ok {
		t.Fatalf("error type = %T", err)
	}
}

func TestSelectorSuffixes(t *testing.T) {
	p := New()
	p.Configure(map[string]string{"sites": `{"sites":[{
		"domain":"example.com",
		"item":"article",
		"title":"h2::attr(data-title)",
		"link":"h2 a::attr(href)",
		"summary":".body::text",
		"date":"time::attr(data-date)"
	}]}`})
	body := `<html><body><article>
<h2 data-title="Attr title"><a href="/p">Visible</a></h2>
<time data-date="2026-05-06">wrong</time>
<div class="body">Plain <b>text</b></div>
</article></body></html>`
	host := func(context.Context, pluginapi.HTTPRequest) (pluginapi.HTTPResponse, error) {
		return pluginapi.HTTPResponse{Status: 200, Body: []byte(body)}, nil
	}
	res, err := p.Fetch(context.Background(), pluginapi.FetchRequest{URL: "https://example.com/"}, hostFunc(host))
	if err != nil {
		t.Fatal(err)
	}
	it := res.Items[0]
	if it.Title != "Attr title" {
		t.Errorf("title = %q", it.Title)
	}
	if it.Link != "https://example.com/p" {
		t.Errorf("link = %q", it.Link)
	}
	if it.Summary != "<p>Plain text</p>" {
		t.Errorf("summary = %q", it.Summary)
	}
	if it.PublishedAt != "2026-05-06 00:00:00" {
		t.Errorf("published = %q", it.PublishedAt)
	}
}

func TestParseDate(t *testing.T) {
	cases := []struct {
		raw, layout, want string
	}{
		{"2026-01-02", "", "2026-01-02 00:00:00"},
		{"2026-01-02T03:04:05Z", "", "2026-01-02 03:04:05"},
		{"Jan 2, 2026", "", "2026-01-02 00:00:00"},
		{"02.01.2026", "02.01.2006", "2026-01-02 00:00:00"},
		{"not a date", "", ""},
		{"2026-01-02", "2006-01-02", "2026-01-02 00:00:00"},
	}
	for _, c := range cases {
		if got := parseDate(c.raw, c.layout); got != c.want {
			t.Errorf("parseDate(%q, %q) = %q, want %q", c.raw, c.layout, got, c.want)
		}
	}
}

func TestNormalizeDomain(t *testing.T) {
	cases := map[string]string{
		"example.com":              "example.com",
		"Example.COM":              "example.com",
		"https://example.com/blog": "example.com",
		"example.com/path":         "example.com",
		"https://www.example.com":  "www.example.com",
		"example.com:8443":         "example.com",
	}
	for raw, want := range cases {
		if got := normalizeDomain(raw); got != want {
			t.Errorf("normalizeDomain(%q) = %q, want %q", raw, got, want)
		}
	}
}
