# Writing a plugin

A plugin is an out-of-process feed integration: a small executable that
nanoflux runs and talks to over gRPC. Plugins let you add a site-specific
integration (a private API-backed feed, a bespoke scraper) without touching the
nanoflux repo.

Status: **v0.1 implemented.** The API is small and will change before v1.0.0.
This is the authoring guide for the plugin system (host-mediated HTTP,
host-owned rate limiting, why go-plugin).

The default integrations (YouTube, Bluesky, Patreon, Reddit, Kill the
Newsletter, Instagram) are also plugin executables, each in its own module under
`plugins/<name>/`; none are compiled into the host. The generic
`plugins/static-scraper` module is bundled in this repo. `examples/plugin-render` and `examples/plugin-enrich`
are minimal single-capability examples (view-time `Render` and ingest-time
`Enrich`); `examples/plugin-fetch` is the test fixture used by the host's gRPC
tests.

## Where plugins live

nanoflux scans a single directory, `NF_PLUGINS_DIR` (default `./plugins`, or
`/plugins` in the container), for executables. In the container that directory
is bind-mounted from the host, so you drop a compiled binary into `./plugins/`
next to the repo:

```yaml
# docker-compose.yml
volumes:
  - ./plugins:/plugins
```

A plugin is just an executable file — there is no manifest or registration step.
A name like `plugins/nanoflux-plugin-appc` is enough. On a host install, point
`NF_PLUGINS_DIR` at any directory.

## A minimal plugin

A plugin is a normal Go module that imports the `pluginapi` module (a nested
module, `github.com/metruzanca/nanoflux/pluginapi`; see D8 in the architecture
doc) and serves one or more `Fetcher` implementations.

```go
// plugins/nanoflux-plugin-appc/main.go
package main

import (
	"context"
	"net/url"

	goplugin "github.com/hashicorp/go-plugin"
	"github.com/metruzanca/nanoflux/pluginapi"
)

type AppC struct{}

// Meta describes the plugin; the host checks APIVersion before loading.
func (AppC) Meta() pluginapi.Meta {
	return pluginapi.Meta{Name: "appc", APIVersion: pluginapi.APIVersion}
}

// Match decides which URLs (and which capability) this plugin handles.
func (AppC) Match(u *url.URL, cap pluginapi.Capability) bool {
	return cap == pluginapi.Fetch && u.Hostname() == "appc.com"
}

// Fetch returns the feed's items. Use h.Do for every outbound request so the
// host can apply its User-Agent/timeout policy and per-host rate limiting.
func (AppC) Fetch(ctx context.Context, req pluginapi.FetchRequest, h pluginapi.Host) (pluginapi.Result, error) {
	resp, err := h.Do(ctx, pluginapi.HTTPRequest{
		Method: "POST",
		URL:    "https://api.appc.com/list-blog-activity",
		Body:   []byte(`{"blog_name":"example"}`),
	})
	if err != nil {
		return pluginapi.Result{}, err
	}
	_ = resp
	return pluginapi.Result{ /* Feed + Items */ }, nil
}

func main() {
	goplugin.Serve(&goplugin.ServeConfig{
		HandshakeConfig: pluginapi.Handshake,
		Plugins:         pluginapi.PluginSet(&AppC{}), // wraps the Fetcher as a gRPC plugin
		GRPCServer:      goplugin.DefaultGRPCServer,
	})
}
```

Build it like any Go binary and drop it in the directory:

```bash
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o plugins/nanoflux-plugin-appc .
```

Then restart nanoflux. Logs from the plugin (stdout/stderr, or `h.Logf`) are
forwarded to nanoflux's logs prefixed with the plugin name.

## The capabilities

A plugin implements `Fetcher`; it may also implement the optional `Renderer`,
`PlaybackProvider`, `SharedKeyer`, `Categorizer`, `Enricher`, `Decoration`,
`URLPolicy`, `Docser`, `Provisioner`, `FeedAdmin` and `Configurable` interfaces.
`Match` tells the host which URL
shapes (and which capability) each applies to. A plugin may own a site's whole
shape (fetch + discover + shared keys + enrich + render + URL rules) or decorate
a feed it does not fetch at all.

- **`Fetch` (required)** — given a feed URL, return its `Feed` metadata and
  `[]Item`s. Runs in the poller and on manual refresh.
- **`Discover` (optional)** — given a page URL, return `[]Candidate`s (feeds
  found on that page). Runs in the add-feed "find feed" flow. Set
  `Candidate.Derived` when the feed URL follows from the page URL alone, so the
  host skips the validation page fetch.
- **`Render` (optional)** — given an item, resolve view-time media that a
  stored item cannot carry. Runs when the item modal opens.
- **`SharedKeys` (optional)** — given a feed's freshly parsed items, return each
  item's `SharedKey` (cross-feed identity). Runs at ingest after either fetch
  path.
- **`Categorize` (optional)**: given a feed's freshly parsed items, return extra
  categories (tags) for each. Runs at ingest after either fetch path, matched on
  the feed URL via `CapCategorize`. The host merges them into the item's existing
  categories: a link aggregator can label a post with the domain it points at.
- **`Enrich` (optional)** — given a feed's newly stored items, return an enriched
  body for each (full text, translation, transcript). Runs at ingest on new
  items only, after either fetch path.
- **`Decorate` (optional)** — given a page's stored items, return each item's
  source attribution and card kind. Runs at view time; must not do network I/O.
- **`PlaybackFor` (optional)** — make an item's media resumable. Return a stable
  media `Key` (for example a video id) and a core `Player` adapter name
  (`"youtube"` today). The host stores each user's position server-side and
  restores it when the item opens again; a video seen through two items shares
  one position. Matched on the item's link via `Match(u, CapPlayback)`, pure and
  cheap: it runs while rendering an item and while saving progress.
- **`ClassifyFetchFailure` (optional)**: interpret a failed feed response for a
  permanent, site-specific condition (a deleted profile, a banned community).
  The host calls it on 404/410 with a capped body, matched on the feed URL via
  `Match(u, CapFetchFailure)`. A `Pause` verdict pauses the feed with your
  user-facing `Reason`, clearing the transient error and stopping automatic
  polling; a zero verdict keeps the normal failure handling. Pure: it only reads
  the response the host already fetched.
- **Image caching (capability only, no method)** — if the site serves images
  with short-lived, signed URLs, claim `Match(u, CapImageCache)`. At poll time
  the host then downloads each item's primary image and image-type enclosures
  into its own object storage (under `cache/<plugin>/`) and renders the cached
  copy. It is forced on for those feeds and the user cannot disable it. A user
  may also enable caching per feed without a plugin.
- **Image proxy bypass (capability only, no method)** — if the site's images
  hotlink freely in a browser but refuse the host's server-side `/img` request,
  claim `Match(u, CapBypassProxy)` for those image hosts. Matching URLs then
  load directly. Pure (no network I/O); it runs for every rendered image URL.
- **Embed sandbox (capability only, no method)** — if the site's oEmbed player
  opens a new tab or navigates the top window when the video is clicked, claim
  `Match(u, CapSandboxEmbed)` for the item's link. The host renders that item's
  player iframe with
  `sandbox="allow-scripts allow-same-origin allow-presentation"`, so the player
  still plays but cannot open a popup or leave the app. The item's own external
  link remains the explicit way out. Pure (no network I/O); matched on the item
  link in the modal and the public share page.
- **`Icon` (optional)** — return a built-in source icon (MIME type and bytes)
  for a site URL via `Match(u, CapIcon)`. The host uses it when no cached favicon
  exists. Pure (no network I/O); it runs while serving an icon request.
- **Minimum poll interval (capability + `Meta` field, no method)** — if the
  site's feed is tightly rate-limited, claim `Match(u, CapMinPollInterval)` for
  its feed URLs and set `Meta.MinPollInterval`. The host uses the larger of this
  value and its configured `NF_POLL_MIN_INTERVAL`, so lowering the global default
  cannot poll that site more often than the plugin allows. It is matched on the
  feed URL and must be pure and cheap.
- **`URLPolicy` (optional)** — pure site URL rules: the canonical feed shape
  (`CanonicalizeFeedURL`) and the token a feed URL represents (`FeedToken`).
- **`Docs` (optional)** — return Markdown describing the plugin, shown from the
  admin plugin card and from a feed's edit page. `Match(u, CapDocs)` decides
  which URLs it documents.
- **`Provision` (optional)** — create a feed on a remote service on the user's
  behalf, so a user never leaves nanoflux. Advertised by a non-empty
  `Meta.ProvisionLabel`, which is the nav "add" menu entry; there is no URL to
  match.
- **`FeedAdmin` (optional)** — read a feed's display-only fields and perform
  remote management actions (sync a title, delete the remote feed). `FeedFields`
  is pure (view-time, no network I/O); `Action` may use `Host.Do`. `Match(u,
  CapFeedAdmin)` decides which feed URLs it manages.
- **`Settings` / `Configure` (optional)** — declare admin-editable configuration
  (a service base URL, an API token, session cookies) and receive the stored
  values. The admin panel renders a form from `Settings`; the host pushes values
  through `Configure` at load and on save. Not URL-matched: every configurable
  plugin is configured.

```go
func (AppC) Discover(ctx context.Context, pageURL string, h pluginapi.Host) ([]pluginapi.Candidate, error) {
	return []pluginapi.Candidate{{
		FeedURL: "https://appc.com/example/rss",
		Title:   "Example",
		IconURL: "https://appc.com/avatar.png", // author avatar / site icon
		HomeURL: pageURL,
	}}, nil
}
```

A candidate's `Title`/`IconURL`/`HomeURL` are the **preview metadata** shown in
the add form; when set, they take precedence over nanoflux's generic page
metadata (`PageMeta`). `AuthorName` overrides the new-author prefill when the
site suggests a cleaner name than the feed title. This is how a plugin keeps a
site's real author name and avatar instead of a generic favicon.

### URL rules (`URLPolicy`)

A site whose feed URL has a known shape — and whose endpoints are rate-limited —
should own those rules, so the host never probes the site during discovery.
`Match` returns true for `CapURLPolicy` on the plugin's hosts,
`CanonicalizeFeedURL` rewrites every stored URL to the shape the site answers
without a redirect, `FeedToken` maps a feed URL to the token its items carry, and
`Discover` derives the feed from the page URL with no request
(`Candidate.Derived`).

```go
func (AppC) CanonicalizeFeedURL(raw string) string { /* redirect-free shape */ }
func (AppC) FeedToken(feedURL string) string        { /* "r/cats" | "u/sam" | "" */ }
```

`CanonicalizeFeedURL` runs on feed create/edit and on a startup pass.
`FeedToken` is matched against an item's categories/decoration tokens to link an
item to the user's subscribed feed for it, even before that feed has polled the
item. Both sides are canonicalized the same way as categories (trimmed, leading
slash dropped, lowercase), so return the natural site token and do not rely on
its case.

### Ingest cross-feed keys (`SharedKeys`)

`SharedKeys` runs on a feed's parsed items — whether the plugin fetched them or
the generic parser did — and returns the `SharedKey` for the items it can resolve
(each addressed by index, so items are never reordered or dropped). The host
stores one item per `(user, SharedKey)`, so the same entry seen through two
subscriptions shares read/favorite/list state — a plugin sets the key to the
post's stable fullname. This is separate from `Enrich` (full text, translation): an
`Enricher` produces a body, whereas `SharedKeys` only assigns identity.

### Ingest categories (`Categorize`)

`Categorize` runs on a feed's parsed items after either fetch path, like
`SharedKeys`, and returns extra labels for the items it can resolve, addressed by
index. The host appends them to the categories the parser already produced
(an entry's `<category>` values and author name), trimming each value and
dropping case-insensitive duplicates, so a plugin only adds labels.

Use it when a site carries context the generic parser cannot see. A link
aggregator is the common case: the post's destination is marked only in its HTML,
so the plugin can extract it and tag the item with the site's domain, giving the
user a `imgur.com` tag they can filter on.

```go
func (Aggregator) Categorize(ctx context.Context, req pluginapi.CategorizeRequest, h pluginapi.Host) ([]pluginapi.ItemCategories, error) {
	var out []pluginapi.ItemCategories
	for i, it := range req.Items {
		if domain := destinationDomain(it.Summary); domain != "" {
			out = append(out, pluginapi.ItemCategories{Index: i, Categories: []string{domain}})
		}
	}
	return out, nil
}
```

A pure function of the parsed items is strongly preferred: it runs on every poll.

### Ingest content enrichment (`Enrich`)

`Enrich` runs on a feed's **newly stored** items — whether the plugin fetched
them or the generic parser did — and returns a body for each item it can resolve
(each addressed by index). It is matched on each item's link via `CapEnrich`, so
a plugin can enrich items from a feed it does not fetch. Use `h.Do` for a live
fetch (the article page, a translation API); the host still owns the User-Agent,
timeout, and rate limiting.

```go
func (AppC) Enrich(ctx context.Context, req pluginapi.EnrichRequest, h pluginapi.Host) ([]pluginapi.Enriched, error) {
	var out []pluginapi.Enriched
	for i, it := range req.Items {
		resp, err := h.Do(ctx, pluginapi.HTTPRequest{Method: "GET", URL: it.Link})
		if err != nil || resp.Status >= 400 {
			continue
		}
		out = append(out, pluginapi.Enriched{Index: i, Content: extract(string(resp.Body))})
	}
	return out, nil
}
```

The host stores the body as `items.content`, **separate from the feed's own
summary**: the summary is refreshed on every poll, so an enriched body stored
there would be clobbered. `content` is written once and left alone; the item
modal renders it instead of the summary. Empty content means "no enrichment".

Enrichment is **best-effort**: it runs only for new items (an item already
carrying content is skipped), a plugin error is logged and skipped rather than
failing the poll, and an item no plugin matches keeps its stored summary. This is
distinct from `SharedKeys`: `SharedKeys` assigns identity, `Enrich` produces a
body. `examples/plugin-enrich` is a minimal reference.

### View-time decoration (`Decoration`)

`Decorate` runs on a page's stored items and returns each item's source
attribution and card kind. The parts carry tokens; the host resolves a token to
the user's subscribed feed (via the same plugin's `FeedToken`) for the internal
link, falling back to the part's URL (the external site). A plugin renders its
own source line this way: the section and the author link internally when
subscribed, else externally. `Kind` picks the row card
(`KindText`/`KindImage`/`KindGallery`/`KindLink`/`KindVideo`/`KindAudio`), and
`ThumbURL` overrides the row thumbnail (a gallery's full-res first image).
`DedupeKey` is an optional view-time content identity: two items seen in
different feeds with the same key collapse into one row, so the same content
reposted under different titles shows once. Derive it from the content (and its
author, so unrelated items that merely share a URL stay apart) using only the
stored fields — `Decorate` must stay pure. A plugin keys it by the author plus
the post's external destination. It applies to cross-feed posts too, which the
title-based fallback deliberately leaves alone; same-feed items are never
merged.

### View-time rendering (`Render`)

Some sites mark an item's real content only in its HTML — an external
destination, an embeddable player, or a multi-image gallery — and enumerating it
needs live lookups the stored `Item` cannot hold. A plugin implements `Renderer`
for those:

```go
func (AppC) Render(ctx context.Context, req pluginapi.RenderRequest, h pluginapi.Host) (pluginapi.Media, error) {
	// req.Link / req.Summary / req.ImageURL describe the stored item. req also
	// carries GUID, Kind, Categories and Enclosures, so a renderer can branch on
	// the stored thumbnail or media without re-fetching it.
	return pluginapi.Media{
		SourceURL: "https://external.example/page", // "source" menu link
		EmbedSrc:  "https://player.example/embed/1", // iframe src
		Gallery:   []string{"https://cdn/1.jpg", "https://cdn/2.jpg"},
	}, nil
}
```

`Match(u, pluginapi.CapRender)` gates it: return true for the item links the
plugin can resolve. Every `Media` field is optional; empty fields leave the
item's stored content in place. Returning `pluginapi.ErrUnsupportedCapability`
(or an empty `Media`) means "nothing extra".

`EmbedSrc` may point at any `http(s)` player: the app's CSP allows framing any
`https:`/`http:` origin, exactly as it does for images and media, so a player
host does not need to be registered ahead of time. Feed and plugin HTML cannot
inject an iframe (the store strips it at ingest), so the only frames are the
ones the core renders — yours and the oEmbed providers it resolves.

### Documentation (`Docs`)

A plugin can document itself in Markdown so its users know what to expect and
which categories it surfaces. Implement `Docser`:

```go
//go:embed readme.md
var readme string

func (AppC) Docs() string { return readme }
```

Two things make `Docs` different from the other optional capabilities:

- **It is keyed on `CapDocs`, not on ownership.** A plugin that does not own a
  feed's fetch can still document it: a site's feed may be plain RSS fetched by
  the generic parser, so `feeds.plugin_name` is empty, yet the plugin documents
  the categories its parser adds. Its `Match` returns true for `CapDocs` on the
  plugin's hosts, so the feed edit page finds it by URL:

  ```go
  func (*Plugin) Match(u *url.URL, cap pluginapi.Capability) bool {
      switch cap {
      case pluginapi.CapRender, pluginapi.CapDocs:
          return isSiteHost(u.Hostname())
      }
      return false
  }
  ```

- **It must not do network I/O.** The host calls `Docs()` while rendering a
  modal, so return Markdown from an embedded string. Raw HTML in it is escaped
  by the renderer, so a readme cannot inject markup.

`Meta().Summary` is a separate one-line description shown on the plugin's card;
keep it short.

### Creating a feed server-side (`Provision`)

Some services let you create the thing you subscribe to: a newsletter inbox, a
search feed, a monitored page. `Provisioner` creates it for the user so they
never visit the site:

```go
func (AppC) Provision(ctx context.Context, req pluginapi.ProvisionRequest, h pluginapi.Host) (pluginapi.Provisioned, error) {
	resp, err := h.Do(ctx, pluginapi.HTTPRequest{
		Method:  "POST",
		URL:     "https://appc.com/feeds",
		Headers: map[string]string{"Content-Type": "application/x-www-form-urlencoded"},
		Body:    []byte("title=" + url.QueryEscape(req.Title)),
	})
	if err != nil {
		return pluginapi.Provisioned{}, err
	}
	return pluginapi.Provisioned{
		FeedURL: "https://appc.com/feeds/abc.xml",
		Title:   req.Title,
		HomeURL: "https://appc.com/feeds/abc",
		// Display-only values to show the user after creation, each read-only
		// with a copy control (the inbox address, an API token, ...).
		Fields: []pluginapi.Field{{Name: "email", Label: "subscribe this address", Value: "abc@appc.com", Kind: "email"}},
	}, nil
}
```

A plugin that implements `Provisioner` is offered in the nav "add" menu's caret
dropdown only when `Meta().ProvisionLabel` is non-empty; set it to the menu entry
(`"newsletter"`, rendered as "Add a newsletter"). The create form opens in a
shared dialog, and a created feed gets its own author named after the feed title.
The host stores the returned `FeedURL` and polls it with the generic parser, so a
plugin that does not also claim `CapFetch` needs no fetch code.

`FeedURL` is the only required field; the host normalizes it and rejects a
duplicate. Return a `RateLimit` (or a `StatusError`) to have the create failure
surfaced with the same message as a fetch failure.

### Managing an existing feed (`FeedAdmin`)

A `FeedAdmin` plugin manages a feed the user already subscribed to: it surfaces
the feed's remote identity (an inbox address) and can sync or delete the remote
feed.

```go
func (AppC) FeedFields(feedURL string) []pluginapi.Field {
	return []pluginapi.Field{{Name: "email", Label: "subscribe this address", Value: "abc@appc.com", Kind: "email"}}
}

func (AppC) Action(ctx context.Context, req pluginapi.FeedActionRequest, h pluginapi.Host) (pluginapi.FeedActionResult, error) {
	switch req.Action {
	case "save":
		// req.Fields has the host's current title/icon; push them to the site.
	case "delete":
		return pluginapi.FeedActionResult{Message: "feed deleted on AppC", Deleted: true}, nil
	}
	return pluginapi.FeedActionResult{}, nil
}
```

`FeedFields` is **pure** (no network I/O): the host calls it while rendering the
feed's **edit** page (the "managed feed" card, which also offers a title-sync
action). `Action` runs on an explicit user request. The host sends `"save"` with
`Fields{"title", "icon"}` and `"delete"`; a plugin may define more actions and
read them from `req.Action`. Return `Deleted: true` when the remote feed no
longer exists, and the host removes the local feed too.

Feed management is **opt-in**: implementing `FeedAdmin` is the opt-in, and the
host only honors a genuine implementation. Your plugin is reached as the gRPC
client, which satisfies every optional interface unconditionally, so the host
uses the capability your plugin reports on the wire (`Meta.HasFeedAdmin`,
computed by the gRPC server from your implementation) rather than a type
assertion. A plugin that does not implement `FeedAdmin` never shows the card, so
its `Match` may safely ignore `CapFeedAdmin`.

### Configuration (`Settings` / `Configure`)

A plugin that needs admin-editable configuration — a service base URL, an API
token, a session cookie — implements `Configurable` instead of reading env vars
or a sidecar file. The host passes only a minimal environment to the plugin
(`PATH`, `HOME`, `TMPDIR`, `LANG`/`LC_*`, `TZ`, proxy variables, and
`SSL_CERT_FILE`/`SSL_CERT_DIR`); server secrets such as `NF_S3_*` and
`NF_BACKUP_*` are not visible. The host renders a form in the admin panel and
pushes the stored values back:

```go
func (AppC) Settings() []pluginapi.SettingField {
	return []pluginapi.SettingField{{
		Name: "base_url", Label: "instance url", Kind: "url",
		Placeholder: "https://appc.com",
		Help: "Leave empty for the public instance.",
	}}
}

func (p *AppC) Configure(values map[string]string) {
	p.mu.Lock()
	defer p.mu.Unlock()
	p.base = strings.TrimSuffix(values["base_url"], "/")
}
```

`Kind` is `text` (default), `textarea`, `url`, `password`, or `bool`. A
`textarea` renders a multi-line box for a long or structured value such as a
JSON ruleset. A `password` value is
a write-only secret (an API token or session cookie): the admin form shows only
whether a value is set (never the value), and a blank submit leaves the stored
one unchanged, so a secret survives a save. It renders as a plain token input
with password-manager opt-outs, not an HTML password field, so a manager never
offers to fill or save it. A `bool` renders as a checkbox and reaches
`Configure` as `"1"` (on) or `"0"` (off). `Required` rejects an empty value on
save.

Delivery is a **push**: the host calls `Configure` once at load with the stored
values (so `Match` can rely on configuration — it receives no `Host`) and again
whenever an admin saves. `Configure` must tolerate an incomplete map: missing
fields arrive as empty strings, so a plugin can start unconfigured and report
what is missing when it is used. The host re-pushes the stored values when a
reaped plugin subprocess is respawned, so a long-idle plugin starts configured
again.

For example, the Kill the Newsletter plugin (`plugins/killthenewsletter`)
implements all three capabilities: it provisions, manages and takes its instance
base URL from a setting.

### Item identity (`Identity`)

The host deduplicates a feed's items on `Item.Identity` when you set it, and on
`Item.GUID` when you do not. **Set it whenever your `GUID` may change shape for
the same entry over time.** `GUID` is the display/feed identity and you are free
to regenerate it; `Identity` is the durable key and must never change for the
same entry:

```go
it := pluginapi.Item{
	GUID:     "appc:" + post.ID,   // display identity, may evolve
	Identity: "appc:" + post.ID,   // durable: the site's stable post id
	// ...
}
```

The failure this prevents: a plugin that once emitted a post URL as `GUID` and
later switched to `"scheme:id"` gets the same post stored **twice** — the host
cannot know the two GUIDs mean one entry. Derive `Identity` from the site's own
immutable identifier (a numeric post/gallery id), never from a URL or a
timestamp. A common real change is a plugin whose `GUID` starts as the post URL
and later becomes `"scheme:<id>"`; setting `Identity` to `"scheme:<id>"` from the
start keeps the identity stable across that change.

If you shipped a plugin before setting `Identity` and it split entries, the
duplicates can be merged with `nanoflux item dedup --apply` (see below). The host
also keeps a one-time fallback: when `Identity` is empty it uses `GUID`, so a
plugin that never sets it behaves exactly as before the field existed.

Adding `Identity` to an existing plugin needs a repair pass: the host backfills
existing rows' dedup key from their GUID, so a row already stored under the old
GUID scheme does not match the new `Identity` until the split is merged. After
updating the plugin, run `nanoflux item dedup --apply`. It is idempotent and
safe to re-run; a pair that only appears after the feed's next poll merges on the
following run. The repair keys on link + published time, not GUID, so it does not
matter whether the new identity has been polled yet.

### Media duration (`DurationSec`)

Set `Item.DurationSec` to a media entry's runtime in **seconds** when the site
reports one (a video's length). The host stores it (as `items.duration_sec`) and
renders it as a pill on the item card. Leave it `0` when unknown: a live stream,
a text post, a site that does not expose it. It is part of the item snapshot, so
a later re-poll can fill it in on an existing row without changing identity or
read state.

For example, the YouTube plugin (`plugins/youtube`) reads the runtime from its
browse API because the channel RSS carries no duration.

### Categories (`Categories`)

Set `Item.Categories` to feed-provided labels when the site carries context
worth surfacing: a section, an author, a post kind. The host stores them
(`items.categories`) and exposes them to the in-feed tag filter, so a user can
narrow a list to (or exclude) a label such as a section or an author without any
site-specific host code.

The generic RSS/Atom parser fills the equivalent from an entry's `<category>`
values and author names (a section and a username). A plugin that reads a site's
own API sets the slice directly. The host canonicalizes every value through
`internal/tagnorm` (Unicode NFC, trimmed, no leading slash, collapsed
whitespace, lowercase, case-insensitive dedupe), so `R/Cats` and `r/cats` are
one tag; you do not need to pre-lowercase. A tag derived from a URL should
still be canonicalized first (lowercase the host and strip tracking), because
the tag is a label now, not a URL. Leave the slice `nil` when the site offers
nothing to surface.

#### Recommended conventions

Two labels are worth adding whenever the site has the data, because they make
the feed searchable and filterable in the app without any host-side special
cases:

- **Site tags.** Map a post's tags into `Categories`. Trim each tag, collapse
  internal whitespace, drop blanks, and de-duplicate while preserving order.
  The resulting tags become the item's chips and the values the tag filter
  matches, so do not also repeat them as `#tag` links in `Summary`.
- **Reblogs and self-reblogs.** A repost of another author's post and a repost
  of the same author's own earlier post are different things. Add the exact
  category `reblog` for the former and `self-reblog` for the latter. A post must
  carry at most one of them, so hiding `reblog` does not also hide a site's
  self-reposts. Derive the answer from the site's origin author, preferring an
  id over a display name, not merely from a "this is a repost" flag.
- **Media types.** The host already adds `type:image`, `type:video`,
  `type:audio` and `type:text` at ingest from enclosures, media elements in the
  item's content, a direct media link and the visible text length. Add the same
  labels (`pluginapi.CategoryType*`) when you know media the host cannot see:
  an embed you only resolve at view time through `Render`, or a gallery whose
  cover is the only image the host stores, or a single-image post whose image is
  the item thumbnail and therefore invisible to the ingest pass. A post may
  carry more than one, so a video with a long description can be both
  `type:video` and `type:text`. A site's own `<category>image</category>` post
  type is folded onto `type:image` by the host, so use the reserved
  `pluginapi.CategoryType*` values rather than bare words.

```go
// postCategories returns the site's tags plus a reblog marker.
func postCategories(p *post) []string {
	var out []string
	seen := map[string]bool{}
	add := func(raw string) {
		c := strings.Join(strings.Fields(raw), " ")
		if c == "" || seen[c] {
			return
		}
		seen[c] = true
		out = append(out, c)
	}
	for _, t := range p.Tags {
		add(t)
	}
	switch {
	case p.IsSelfReblog:
		add("self-reblog")
	case p.IsReblog:
		add("reblog")
	}
	return out
}
```

### Media and enclosures (`Enclosures`, `ImageURL`)

`Item.Enclosures` attaches media to an entry; set `Enclosures` for anything the
reader can play or open (images, audio, video). The host stores them per item and
renders images inline, audio/video in a player, and other files as download
links. `Item.ImageURL` is the listing thumbnail. Because enclosure storage is
refreshed on every poll (not only on insert), a plugin that starts returning
enclosures later fills them in on an existing feed without an identity change.

Each `pluginapi.Enclosure` carries:

- `URL` (required), `MIMEType`, `Length`.
- `Kind` — how the host should render it. Leave it empty (`EnclosureKindAuto`)
  and the host infers from `MIMEType`, then from the URL extension. Set it
  explicitly when neither is decisive. Values: `EnclosureKindImage`,
  `EnclosureKindAudio`, `EnclosureKindVideo`, `EnclosureKindHLS`,
  `EnclosureKindLink`.
- `Title` — a label (download link text, media title).
- `Poster` — a poster frame URL for a video/HLS enclosure; when empty the item's
  `ImageURL` is used.

The host ships the players, so a plugin only describes the media:

- `image` renders inline (also cached; see below).
- `video` (`video/*`, `.mp4`, …) plays with `<video controls src>`.
- `hls` (an `application/vnd.apple.mpegurl` `.m3u8` manifest) plays with a
  lazily-loaded hls.js; the host marks it `data-hls`, so a plugin never ships
  its own player. Declare `Kind: pluginapi.EnclosureKindHLS` for a manifest whose
  type is `application/octet-stream` or whose URL has no `.m3u8` extension.
- `audio` plays with `<audio controls src>`.
- anything else, or `link`, becomes a download link.

Because the core resolves the kind, a directly playable file (e.g. an `mp4`)
still works, but an HLS manifest is now fully supported. For example, the Bluesky
plugin (`plugins/bluesky`) reconstructs media from a site's own records: its
profile RSS carries no media, so it reads `app.bsky.feed.post` records and
resolves each blob to a full-size image, or attaches an HLS enclosure for a
video (with the video thumbnail as the item's `ImageURL`).

### Repairing duplicate items

A GUID-scheme change stores the same entry under two rows. The host provides a
conservative repair:

```bash
nanoflux item dedup            # report the groups that would merge
nanoflux item dedup --apply    # merge them
```

It groups only rows in the **same feed with the same link and same published
time** — a triple a GUID change leaves untouched, so distinct posts are never
merged. The row most recently confirmed by the feed (the current scheme, which
future polls will match) is kept; the others' read/favorite state, enclosures,
list memberships and share links carry over. Run it inside the container
(`make shell`) or on the host against the same `NF_DB`.

### Cross-feed items (`SharedKey` across feeds)

Identity dedup is per feed: two subscriptions that both see the same post store
two rows even when `Identity` matches. A plugin's `SharedKeyer` can collapse a
post seen through a user's feeds by returning an `ItemSharedKey` (addressed by
index) whose `SharedKey` the feeds share. Set it to the post's stable fullname,
identical in every feed that carries it, so the host stores one row both feeds
are members of (shared read/favorite/list/share state).

`SharedKey` is the plugin-owned generalization of the old core "cross-feed key":
the plugin decides what a shared identity is, and the host only deduplicates on
it. `nanoflux item cross-dedup` reports/merges any rows stored before this (and
the server runs the same merge at startup). See the "Cross-feed items" note in
`AGENTS.md`.

`Render` runs in the item-view path with a 4-second timeout, once per modal
open. Use `h.Do` for any lookup (oEmbed discovery, an embed page) so the host
still paces and inspects the requests. `Decorate` is view-time and pure: it must
not use `h.Do`. The default plugins under `plugins/` are the reference
implementations for all of these.

## HTTP: `Host.Do` vs `RawNetwork`

By default (`RawNetwork == false`) the plugin must make every outbound request
through `h.Do`:

```go
type Host interface {
	Do(ctx context.Context, req HTTPRequest) (HTTPResponse, error)
	Now() time.Time
	Logf(format string, args ...any)
}
type HTTPRequest struct {
	Method, URL string
	Headers     map[string]string
	Body        []byte
	NoRedirect  bool // return a 3xx instead of following it
}
type HTTPResponse struct {
	Status      int
	Headers     map[string]string
	Body        []byte
	RateLimited bool
	RetryAfter  time.Duration
	SetCookies  []string // every Set-Cookie value (Headers keeps only the first)
}
```

This is what keeps nanoflux the source of truth for:

- **User-Agent and timeouts** — applied by the host, not the plugin.
- **Per-host rate limiting** — the host inspects every response for `429` (or
  `503` with a retry hint) and `Retry-After` / `x-ratelimit-reset`, and cools
  the **actual request host** (e.g. `api.appc.com`, not `appc.com`). A cooled
  host is not hit again until its window passes.

`h.Do` returns the raw status, headers, and body so the plugin still owns its
logic: it can inspect a 404 and try another endpoint, or serve from its own
cache. `NoRedirect` and `SetCookies` exist for login-form flows, where the
session cookie is set on an intermediate 3xx response. When the host rate-limits a request it cools the host **and** returns the
response normally with `RateLimited: true` (not as an error) so the plugin can
recover from its own cache. A plugin that cannot avoid the limit returns a
`RateLimit` so nanoflux parks the feed; a plugin that recovered from its cache
returns its result as usual.

```go
resp, _ := h.Do(ctx, pluginapi.HTTPRequest{Method: "GET", URL: url})
if resp.RateLimited {
	return pluginapi.Result{}, &pluginapi.RateLimit{URL: url, Status: resp.Status, RetryAfter: resp.RetryAfter}
}
```

A plugin that sets `RawNetwork: true` in `Meta` uses its own HTTP client
instead, and must surface rate limits itself (return a `RateLimit`). Reserve
this for plugins that need a specialized HTTP stack.

### Multi-step fetches and caching

Plugins may make several calls and keep state between polls. The host keeps the
plugin subprocess alive across polls, so in-memory caches persist:

```go
type AppC struct {
	blogID  string    // cached ~1h
	meta    Metadata  // cached ~24h
	metaExp time.Time
}
```

A cold `Fetch` might resolve an ID, then fetch metadata + activity; subsequent
polls hit the cache and make only the uncached call. A plugin that cannot avoid
a limit returns `RateLimit{RetryAfter: d}` so nanoflux parks the feed and cools
the host, exactly like the default plugins.

## How nanoflux loads a plugin

At startup, and only when `NF_PLUGINS_DIR` exists:

1. **Scan** the directory for executables.
2. **Handshake** each one: nanoflux starts the subprocess and verifies the
   shared magic cookie and protocol version. A mismatch or crash is logged and
   that plugin is **skipped** — a broken plugin cannot crash nanoflux.
3. **Dispense** the `Fetcher` over gRPC, and keep the subprocess alive across
   polls.
4. **Register** it with the registry.

At **add time**, `Discover` runs for matching plugins to propose feeds. At
**poll time**, the poller asks the registry which plugin matches the feed URL;
the first registered match fetches it, otherwise the generic feed parser runs.
Plugins load in filename order, so that order is stable.

## Versioning

The host and plugin share `pluginapi.Handshake` — a magic cookie plus a protocol
version — and every plugin reports `Meta().APIVersion`. A mismatch makes the host
refuse the plugin with a clear message rather than speaking a stale protocol.
Until v1.0.0, expect the API to change and bump `APIVersion`; rebuild your plugin
against the matching `pluginapi` release when you upgrade nanoflux.

## Notes and limits (v0.1)

- **Restart to load.** There is no hot reload yet.
- **Toolchain and module versions do not need to match** the host — the gRPC
  boundary decouples them (unlike Go's `plugin` package, which needs cgo and
  exact-version builds; nanoflux deliberately does not use it).
- **View-time rendering is opt-in.** A plugin may resolve an item's view-time
  media through the optional `Render` capability (see above); a plugin that
  does not implement it still just provides data, and nanoflux renders the item.
  The player chrome (a URL a plugin returns) is core; the embed URL itself comes
  from the plugin.
- The plugin API is intended to be iterated on; breaking changes are expected
  until v1.0.0.
