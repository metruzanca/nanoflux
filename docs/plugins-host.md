# Host-side plugins

How the core discovers, configures and calls plugins, and which behaviour belongs in a plugin instead of the core. `docs/writing-plugins.md` is the author guide; this file is the host contract.

## Plugins own site-specific behavior

Site-specific logic lives in a plugin, not the core, through URL-matched
capabilities (`pluginapi.Capability`, added additively over the single `Fetcher`
gRPC service and `APIVersion`-gated). A site whose feed URL shape is known and
rate-limited owns its rules in its plugin while its feed is still fetched by the
generic parser, so `feeds.plugin_name` stays empty.

When a site-specific need appears, the default is a plugin, not core. Reach for
a new `pluginapi.Capability` (URL-matched when the behavior is keyed to a URL) or
an optional interface advertised by a `Meta` flag, and wire the core
to call the registry at one chokepoint. Keep anything that runs per render pure
and cheap (a Match-only capability needs the plugin's `Match` to be
capability-aware; see the invariant below). All plugins are external
executables loaded from `NF_PLUGINS_DIR`.

- **`URLPolicy`** (`CapURLPolicy`): `CanonicalizeFeedURL(raw)` returns the
  redirect-free stored shape, and `FeedToken(feedURL)` the `r/<sub>` / `u/<name>`
  token its items carry. `cmd/server/main.go` installs the registry's
  `StoreURLPolicy` on the store (`Store.SetURLPolicy`); `FeedStore` create/edit
  and `CanonicalizeFeedURLs` call it, and the preview form's `stripWWW` is
  skipped for a URL a plugin owns (`Server.urlPolicyOwned`). A plugin with a
  URL policy holds the former `store.CanonicalFeedURL` logic (`urlpolicy.go`).
- **`Discover` derived candidates** (`Candidate.Derived`): the plugin derives the
  feed from the page URL with no request. The add/discovery flows return it
  without fetching the page (`Server.derivedCandidate`, `preview.go`), replacing
  the deleted `discover.Derive`. A plugin-owned page also skips the icon/avatar
  page fetch (`pageIconURL`, `createFeed`, `Server.urlPolicyOwned`).
- **`SharedKeyer`** (`CapSharedKey`): `SharedKeys` assigns a feed's freshly
  parsed items a cross-feed `SharedKey` after either fetch path (index-addressed
  entries). `feedparse.FetchFeed` runs it via `runSharedKeys`; `poller.ingest`
  copies `SharedKey` into `store.Item.SharedKey`, and `Upsert` stores it as
  `cross_key` (`crossFeedKey` now just trims the plugin-supplied key); the
  plugin decides the key's shape. `MergeCrossFeedDuplicates` merges rows that
  already share one.
- **`Categorizer`** (`CapCategorize`): `Categorize` adds categories (tags) to a
  feed's freshly parsed items after either fetch path (index-addressed entries).
  `feedparse.FetchFeed` runs it via `runIngestPasses`, after `SharedKeys`, and
  merges the result into each item's existing categories (trimmed,
  case-insensitively deduped, existing spelling wins). The generic parser's
  `<category>` and author labels are never removed, so a categorizer only adds
  labels. A plugin uses it to surface context the parser cannot see, such as the
  destination domain of an aggregator's link post.
- **`Decoration`** (`CapDecorate`): `Decorate` returns each item's source
  attribution parts (with tokens) and card `Kind`. It is view-time and pure (no
  network). `cmd/server/main.go` installs the registry's `StoreDecorator`
  (`Store.SetItemDecorator`); the store's `attachSources` calls `decorate`,
  resolving each token to the user's subscribed feed via the URL policy's
  `FeedToken` (internal link) or the part's URL (external). This replaces the
  deleted `httpapi.attribution.go` and the store's old link helpers.
  `Decorated.DedupeKey` is an optional view-time content identity: the store
  copies it onto `ItemWithFeed.DedupeKey`, and `httpapi.dedupItems` collapses two
  cross-feed items that share it into one row (survivor + `Sources`) even when
  their titles differ. A plugin keys it by the content plus its author, so the
  same content reposted in several places under different titles shows once. It
  is matched **before** the
  fuzzy-title path and, unlike title matching, applies to cross-feed posts
  (which carry a `CrossKey`). Same-feed items are still never merged.
- **`Enricher`** (`CapEnrich`): `Enrich` produces an item body (full text,
  translation, transcript), matched per item link. It runs in the poller on
  **newly stored** items only (`poller.enrichStored`, wired via
  `Poller.SetItemEnricher` to the `Dispatcher`), best-effort: an error logs and
  skips rather than failing the poll, and an item already carrying content is not
  re-enriched. The body is stored as `items.content` (schemaV41), separate from
  `items.summary` because `UpdateItemSnapshotByID` refreshes the summary every
  poll; `httpapi.itemBody` renders content when present, else the summary.
  `examples/plugin-enrich` is the reference.
- **`CapBypassProxy`** (URL-matched capability): a plugin whose image hosts
  hotlink freely but refuse the host's server-side `/img` request claims this
  capability for those image hosts. `plugin.Registry.BypassesProxy` matches the
  URL, and any true answer makes `web.ProxiedImageURL` return the raw URL.
  `httpapi.Server.SetPlugins` installs the predicate into `web`
  (`web.SetProxyBypass`) once at startup. Pure; a plugin lists the media hosts
  that hotlink freely.
- **`CapSandboxEmbed`** (URL-matched capability, item link): a plugin whose
  site's oEmbed player opens a new tab or navigates the top window when the
  video is clicked claims this for the item's link. `Registry.SandboxesEmbed`
  matches the link; both the authenticated modal and the public share page then
  render that item's player iframe with
  `sandbox="allow-scripts allow-same-origin allow-presentation"`. The player
  still plays, but it cannot open a popup or leave the app; only the item's own
  `open live` link does. Pure and cheap.
- **`CapIcon`** (URL-matched capability): a plugin may supply a built-in source
  icon for its site when no cached favicon exists. `Registry.Icon` matches the
  URL and calls `IconProvider.Icon`, and `httpapi` uses it before the generic
  globe fallback. Pure and cheap; it runs while serving an icon request.
- **`FetchFailureClassifier`** (`CapFetchFailure`): classifies a failed feed
  fetch so a permanent, site-specific condition pauses the feed instead of
  retrying it forever. `feedparse` reads a capped body only for 404/410 and
  calls the matching plugin's pure `ClassifyFetchFailure`; a `Pause` verdict
  becomes a typed `feedparse.PermanentError` with a user-facing reason.
  `poller.PollOne` maps that to `FeedStore.Pause`, which sets `enabled = 0`,
  `disabled_reason`, and clears `last_error` and the poll deadlines. The paused
  feed is excluded by `ListFeedsDue`, so it stops spending the host's request
  budget; a manual refresh still performs one request, and enabling the feed
  clears the reason.

`Match` **must honour the capability it is asked about**: return false for any
capability the plugin does not claim. A plugin that ignores it (an early
`func Match(u, _ Capability) bool { return isSiteURL(u) }`) spuriously claims
URL-matched capabilities the registry asks about. For example, a Match-only
image-cache capability broke for feeds whose plugin ignored the capability until
its `Match` was made capability-aware. Optional capabilities that pair `Match`
with a type assertion are tolerant (a non-implementer is skipped; the external
gRPC client's unsupported RPC is handled), but Match-only ones are not.

A plugin that owns URL-matched capabilities is the reference for all of
these: `Match` returns true only for the
capabilities it claims (`CapSharedKey`, `CapCategorize`, `CapDecorate`,
`CapURLPolicy`, `CapDiscover`, `CapRender`, `CapDocs`, `CapFetchFailure`) on its
hosts; it does
**not** claim
`CapFetch` when the generic parser reads its feeds. A URL that is not a feed is a
case where the plugin returns false for the URL-matched capabilities that would
misread it (otherwise discovery would read it as a feed shape and the URL policy
would rewrite it to the feed origin), leaving those to a plugin that owns it. The
item-link capabilities (`CapRender`, `CapDecorate`, `CapSandboxEmbed`) and any
capability matched on the item's URL still apply, so results cross-dedupe with
subscribed feeds and
render the plugin's attribution. `ItemWithFeed.Kind` drives the row card (`KindText` default,
`KindImage`, `KindGallery`, `KindLink`, `KindVideo`, `KindAudio`); a generic
single-image baseline (`web.IsSingleImagePost`) still applies when no plugin
classified the item, and `ThumbURL` overrides the row thumbnail.

## Plugins

- `feeds.plugin_name` (schemaV31) records which plugin currently owns a feed;
  empty means the generic parser. Set on create via
  `FeedStore.CreateWithPlugin` (callers use `Server.pluginNameFor`). Ownership
  is **derived, never locked**: `plugin.ReconcileFeeds` re-matches every feed's
  URL at startup, writes the winning plugin's name (or clears it when none
  matches) and never parks a feed just because a plugin is missing. A feed whose
  plugin disappeared therefore falls back to the generic parser. Feeds parked by
  older builds (`feeds.disabled_reason = 'plugin not loaded: <name>'`) are
  re-enabled once (`store.IsPluginMissingReason`/`ReenableAutoDisabled`); a
  **user-paused** feed (no reason) is never resumed.
- There is no reset action: `POST /admin/plugins/reset` and the
  "plugin-owned domains" card section are gone. The plugins card shows, per
  loaded plugin, the domains and distinct feed URLs it currently matches, which
  is the debug view for ownership, including plugins that match only part of a
  shared domain. Routing at fetch time was already by URL match, so the stored
  name is display/bookkeeping only.
- See `docs/fetching.md` (how fetching works) and
  `docs/writing-plugins.md` (author guide).

### Plugin control plane (create and manage remote feeds)

The plugin API is not only pull: a plugin can create a feed on a remote service
and manage one the user already subscribed to. Both are URL-matched capabilities
(`pluginapi.CapProvision`, `CapFeedAdmin`), added in APIVersion 0.4.

- **`Provisioner`** (`CapProvision`) creates a remote feed. There is no URL to
  match, so the host advertises the plugin only when `Meta.ProvisionLabel` is
  non-empty; the label is the topbar add-menu ("#add-menu-pop") entry, rendered
  as "Add a {label}". The returned `Provisioned.FeedURL` is stored and polled by
  the generic parser unless the plugin also claims `CapFetch`.
  `Provisioned.Fields` are display-only values (the inbox address) rendered
  read-only with a copy control. The create form lives in the shared
  `#provision-dialog` (`GET /fragments/provision-form?plugin=`,
  `openProvisionForm` in `app.js`), and a created feed gets its own author named
  after the feed title.
- **`FeedAdmin`** (`CapFeedAdmin`) manages an existing feed: `FeedFields(feedURL)`
  is **pure** (view-time, no network I/O) and returns the display-only fields;
  `Action` performs `"save"` (the host passes the current `title`/`icon`) and
  `"delete"` (`Deleted: true` drops the local feed too). (Named `FeedFields`, not
  `Settings`, so a plugin can also implement `Configurable`.)
  **Feed management is opt-in**: `Registry.MatchFeedAdmin` checks a *genuine*
  implementation, never a bare type assertion. A plugin is reached as the gRPC
  client, which satisfies every optional interface, so the host trusts the
  capability the plugin reported (`Meta.HasFeedAdmin`, computed by the plugin's
  gRPC server from its implementation). Only a plugin that reports this
  capability shows the UI.
- Host wiring: `Registry.Provisioners()` / `ProvisionerByName(name)` and
  `Registry.MatchFeedAdmin(u)` / `FeedAdminSettings(feedURL)`. `Info` gained
  `ProvisionLabel` and `CanManageFeeds` (plugin-reported for the latter, with
  `HasDocs`).
- UI: `GET /fragments/provision-form?plugin=` and `POST /feeds/provision` (add
  flow, `views_pluginprovision.templ`), and `POST /feeds/{id}/plugin-admin` for
  the title-sync action. The "managed feed" card (`feedPluginPanel`) lives on a
  feed's **edit** page, not its regular page; remote deletion is the delete
  form's opt-in "also delete it on the remote service" checkbox (`feedDelete`),
  so the card itself has no destructive action.
- A plugin may implement the control plane without claiming `CapFetch` when its
  feeds are read by the generic parser, so `feeds.plugin_name` stays empty and
  `ReconcileFeeds` is untouched. Such a plugin's service instance is normally a
  plugin setting (see below).

### Plugin settings

A plugin can declare admin-editable configuration (a service base URL, API
tokens, session cookies) instead of reading env vars or a sidecar config file.

- `pluginapi.Configurable` (`Settings() []SettingField`, `Configure(values)`),
  advertised by `Meta.HasSettings`. `SettingField.Kind` is `text`, `textarea`
  (a multi-line box), `password` (write-only), `url`, or `bool` (a checkbox,
  delivered to `Configure` as `"1"`/`"0"`). Added in APIVersion 0.5; `bool` and
  `textarea` are later additive kinds.
- **Delivery is a push.** `plugin.ConfigureAll` (called in `Setup`, before
  `ReconcileFeeds`) reads each configurable plugin's stored values and calls
  `Configure`, and the admin save handler re-pushes after a write. Push is what
  lets `Match` honor configuration: `Match` receives no Host, so a plugin that
  matches URLs by a configured host caches the value in `Configure`.
- **Storage** reuses the global `settings` table, keyed `plugin.<name>.<field>`
  (`SettingStore.PluginSettings`/`SetPluginSettings`). No migration.
- **UI**: the admin plugins card renders a settings form per configurable plugin
  (`POST /admin/plugins/{name}/settings`); a `password` field shows only whether
  a value is set and offers a "clear" checkbox, so a secret is never rendered
  back. It is a **token** field, not a login credential: render it as
  `type="text"` with `autocomplete="off"` and the password managers' ignore
  attributes (`data-1p-ignore`, `data-lpignore`, `data-bwignore`,
  `data-form-type="other"`; `pluginSettingAttrs` in `views_admin.templ`), never
  `type="password"`, so a manager does not offer to fill or save a session
  cookie or API token. Saving stores, calls `Configure`, and re-renders the card.
- A plugin whose service base URL is configurable updates what `Match`
  recognizes and what `Provision`/`Action` call when `Configure` pushes a new
  value. Plugin-specific settings belong in that plugin's own repository docs.

### Plugin docs

- A plugin may implement `pluginapi.Docser` (`Docs() string`, Markdown) to
  document itself; `Meta.Summary` is its one-line admin-card description.
  `HasDocs` on `Meta` is filled by the plugin's gRPC server from its
  implementation, not authored.
- Docs are matched on `CapDocs`, **not** on feed ownership, so a plugin that
  does not own a feed's fetch can still document it: a feed fetched by the
  generic parser (`plugin_name` empty) can still be documented by the plugin
  that knows its URL and the categories its parser adds. The same URL-matched
  pattern carries `CapSharedKey`, `CapDecorate`, `CapURLPolicy` and
  `CapDiscover` (see "Plugins own site-specific behavior").
- `Registry.Docs(name)` / `Registry.MatchDocs(url)` / `Registry.ByName(name)`
  back it; `Registry.ErrNotFound` distinguishes "no such plugin" from
  "plugin has no docs" (`pluginapi.ErrUnsupportedCapability`).
- `Registry.Docs` is called lazily by `GET /fragments/plugin-docs?plugin=<name>`
  (auth-only, **not** admin-only: the feed editor offers the same docs next
  to the feed title). The readme must not do network I/O.
- The docs modal is the shared `#plugin-docs-dialog` in `views_layout.templ`,
  filled by `openPluginDocs(name)` in `app.js`. Entry points: the admin plugin
  card and the feed editor's "plugin docs" button.
- Markdown is rendered by `web.Markdown` (goldmark, raw HTML disabled; anchors
  get `class="external"` + `target/rel`). goldmark is a root-module dep only;
  `pluginapi` stays dependency-free.
- Plugin readmes live beside their plugin code (`readme.md`, `//go:embed`):
  `plugins/<name>`. The readme is user-facing and rendered in the docs modal;
  implementation notes and site-specific invariants belong in the plugin
  repository's own `AGENTS.md`.
