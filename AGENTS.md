## Project Rules

- Commit messages must follow the Conventional Commits spec.
- When a change is the result of a plan then build, commit it. Do not leave a
  built plan uncommitted.
- Document all environment variables in `.env.example`.
- App links are internal by default, ↗ on every external link.
- mise is for development, make is for selfhosting an instance
- Do not mention any external plugins in internal code, comments or docs
- In tests and code examples, always use made-up usernames and handles for
  sites. Do not copy real account names or usage data into the repository.
- Prefer extending `pluginapi` over site-specific core changes. When a request
  concerns one site and the direct fix would add a special case to the core app,
  stop and extend `pluginapi` instead, then have the core call into a plugin.
  Core should not accumulate per-site edge cases. (See "Plugins own
  site-specific behavior".)
- Do not run `make` or `podman` or `docker` commands without user's approval. The container is likely the user's production deployment. Use go to run the app locally instead e.g. go run cmd/server/main.go which runs on 8080. You may kill port 8080 if necessary.
- we're pre v1 so breaking changes are allowed/expected if they make v1 better.

# Notes

## Feed membership (schemaV71)

`feeds.author_id` is gone. Feeds are library rows, and authors select them
through `author_feeds(author_id, feed_id)`. The same feed can serve several
authors, each with its own rules, views, auto-read and auto-delete windows.

- An author page's scope is its **member feeds** (with that author's rules)
  OR its **saved views**. `authorScopeClause` and `authorScopeClauseWith` build
  it; `UnclaimedOnly` adds the aggregator claim subtraction.
- The global `visible_items` view is the union of every author's member-feed
  slice plus items on feeds no author selected. Saved views do not widen it.
- `feeds.author_id`, owner-author joins, `SetFeedAuthor` and the old
  "move the feed" semantics are removed. Use `author_feeds`, `AddAuthor`,
  `RemoveAuthor`, `SetAuthors` or `SetAuthorFeeds`.
- `authors.is_aggregator` (default 0) marks an aggregator: it does not claim its
  items and hides items claimed by other authors. `item_claims` is derived and
  rebuildable (`nanoflux claims rebuild`).
- **Two read scopes.** `visible_items` is the library: member-feed slices plus
  feeds no author selected. Favorites, bookmarks, history, custom lists and
  `/feeds` use it. `inbox_items` (schemaV72) is the author inbox: member-feed
  slices plus claiming authors' `item_claims`, without the orphan-feed
  residual. The topbar unread badge and `/unread` use it through
  `ItemFilter.InboxOnly`; `/search` stays the library browser.
- `/authors` shows one unique inbox unread total in its header. Per-author rows
  are per-slice and can sum to a different number; do not treat the row sum as
  the global total.
- **Author delete deletes feeds no other author selects**, through
  `FeedStore.Delete`, so cross-feed items are re-homed and cached media is
  purged. Shared feeds stay. Pre-existing orphan feeds are left in the library;
  do not sweep them up on an unrelated author delete.
- Any text below that still describes a feed "owner author" or tells you to join
  `feeds.author_id` predates schemaV71; use membership instead.

htmx 2.x does not swap `4xx`/`5xx` response bodies by default. `app.js`
(loaded by `views_layout.templ`) installs a global `htmx:beforeSwap` listener
that sets `shouldSwap = true` for any `status >= 400`, so error fragments
actually render. Do not remove or narrow that listener; every form/fragment
handler below relies on it.

`event.detail.successful` remains `false` on `4xx`/`5xx`, so `hx-on::after-request`
handlers that close dialogs on success (`if (event.detail.successful) ...`)
leave the dialog open on error — which is what lets the user read the message.

## Row thumbnails fall back cleanly

A stored `ImageURL` is not guaranteed to load: a site can delete the object
behind a URL it still advertises, or the signed URL can outlive its object. Rows
do not assume the image works:

- Every row thumbnail `<img>` carries `data-hide-on-error`, and `app.js`'s
  document-level `error` listener adds `thumb-broken` to the enclosing `.thumb`.
  `app.css` hides the image (revealing the video `▶` placeholder, which is
  always rendered for a video card) and drops the empty frame on any other card.
- Do not remove that fallback or replace it with assumptions about
  `ImageURL`, `ThumbURL`, or a cache key. Plugins may verify a thumbnail before
  storing it, but the renderer must stay safe when one dies later between polls.

## Rate limiting

Some hosts (their anonymous feed endpoints allow only ~1 request/IP/minute)
reject polling with 429. The app treats this as pacing, not failure:

- `feedparse` returns a typed `RateLimitError` for 429 / 503-with-hint,
  deriving the window from `Retry-After` / `x-ratelimit-reset`.
- `feeds.next_poll_at` (schemaV29) stores that deadline. `ListFeedsDue` gates on
  it **independently of `poll_interval_sec`** — a passed backoff makes a feed due
  even inside a 1-day interval, so the host's real window is honored instead of
  being masked. Do not recombine those conditions with `AND`.
- `poller.pollDue` groups feeds by registrable host and keeps a **persistent FIFO
  queue per host** (`poller.queues`, in memory, rebuilt on restart). An empty
  queue is seeded most-overdue-first by `dueDeadline` (`next_poll_at` when set,
  otherwise last poll or creation plus the effective interval). While a queue is
  non-empty, newly due feeds are appended to the tail, even if they are already
  overdue. `reconcileQueues` drops IDs that are no longer due (polled, disabled,
  deleted, floor-held, rate-limited into the future, or moved host). Hosts are
  serviced in queue-head deadline order. A host that 429s keeps its queue intact
  and resumes when the learned window (`hostWindow`/`hostNextHit`) clears.
  `Run` wakes at the earliest of the base interval, a host's next-hit time, a
  `next_poll_at`, or a floor deadline (floored at `minWake`).
- Even a host that never rate-limits is spaced: after one fetch the queue stops
  and wakes after `hostSpacing` (`NF_POLL_HOST_SPACING`, default 60s; learned
  window overrides when larger; 0 disables). `pollHost` only stops early when
  the queue still has another item, so the last queued feed is never delayed.
  The default spacing is poller-only and must not pace plugin `Host.Do` calls.
- The poller and plugin host share **one** `plugin.Cooldown` (wired in
  `cmd/server/main.go`, poller holds it via the local `hostCooler` interface):
  a limit seen by either paces both. Do not give `plugin.Setup` or `poller.New`
  their own instance.
- The manual refresh button and `feedRefresh` respect `next_poll_at`: a cooling
  feed shows a "rate limited · retry in …" badge with the button disabled, and a
  click during the window is a no-op.
- A collection's **refresh all** (`POST /collections/{id}/refresh`) is a queue,
  not a fetch: it marks each eligible member feed due (`next_poll_at = now` with
  `next_poll_scheduled = 1`, so no false "rate limited" badge), skips paused
  feeds and feeds inside a rate-limit window, and calls `poller.Wake()`. The
  poller then owns per-host spacing and the shared cooldown. Do not turn it into
  a synchronous `PollOne` loop in the request: an auto collection can hold many
  feeds from one site, which is exactly the burst the queue exists to prevent.
- `discover` surfaces the host's fetch error when a rule's probe fails, so
  adding a feed at limit says "rate-limiting requests (HTTP 429)" rather than a
  bare "no feed found".

## Poll interval floor

A feed also has a minimum automatic interval, not only a cadence:

- `NF_POLL_MIN_INTERVAL` (default 1h) is the global floor. A plugin can raise it
  for feeds it claims with the URL-matched `CapMinPollInterval`, via
  `Meta.MinPollInterval`; `Registry.MinPollInterval` takes the maximum and
  memoizes it per URL. The host uses the larger of the two everywhere.
- `poller.SetMinPollInterval` receives the composed resolver. `feedFloorSec` is
  the floor for every feed, and `adaptiveFloorSec` is
  `max(adaptiveFloor (900), feedFloorSec)`, used by `adaptiveInterval`. Do not
  hardcode 900 for the adaptive floor again.
- Retroactive enforcement is at due time, not a rewrite: `pollDue` runs
  `applyPollFloor`, dropping a feed whose stored interval elapsed but whose floor
  has not, and advances the wake to its floor deadline. A feed due by an explicit
  `next_poll_at` (rate-limit retry or clock-aligned schedule) is never held back.
  Do not add a startup or cadence rewrite of `poll_interval_sec` to the floor:
  that would make lowering `NF_POLL_MIN_INTERVAL` ineffective for existing feeds.
  The feed editor shows the effective interval and clamps on save.
- `httpapi.Server.pollFloorSec` composes the same values for create/edit, the
  feed form's minimum, and the admin card. Every create path uses
  `defaultPollIntervalSec`, and `applyFeedForm` uses `clampPollIntervalSec`; do
  not reintroduce a bare 900.
- `buildAdminPoll` measures demand and behind-ness at
  `max(poll_interval_sec, floor)`, so the card matches what the poller will do.
  A feed whose last poll failed is not "behind": it is counted as **failing**, or
  as **cooling** when the failure was a rate limit, and is excluded from the
  behind count, the oldest-behind line and the per-host clear estimate. It still
  counts toward demand. The admin feed-errors card groups the same feeds by
  `feedparse.ClassifyFailureText` over the stored `last_error` (the typed error
  is not persisted), so do not fold failures back into behind.
- A manual refresh and "load older items" are explicit user actions and stay
  exempt. The rate-limit `next_poll_at` remains authoritative.
- The floor does **not** replace per-host spacing. `NF_POLL_HOST_SPACING`
  (default 60s) still paces any two fetches to the same registrable host through
  `pollGroup`/`hostNextHit`; `applyPollFloor` runs before grouping. Keep both:
  the floor protects one feed, the spacing protects the host (which is what keeps
  many reddit feeds from tripping a rate limit together).

## Time-of-day polling

A feed's adaptive interval measures *how often* it posts, not *when*, so a daily
poster first polled at 10am would stay on 10am and its 3pm post would be seen up
to a day late. `poller.scheduleNextPoll` fixes that by planning the next fetch
just after the author's typical posting time, stored in the existing
`feeds.next_poll_at` "do not poll before" gate:

- Detection (`preferredFetchTime`, `internal/poller/interval.go`): circular mean
  of the newest ~20 item times of day **in UTC** (an author's absolute rhythm; no
  user-timezone plumbing). Requires at least `scheduleMinSamples` (6) posts and a
  circular resultant of at least `scheduleMinStrength` (0.5), so only a clear
  single-slot rhythm is scheduled. Spread-out or bimodal feeds keep pure interval
  polling.
- Target: next occurrence of the preferred time + `scheduleBuffer` (5m) + a
  deterministic per-feed jitter (`feedID mod scheduleJitter`, 10m) so feeds that
  share an hour don't all fetch at once. Per-host spacing and fair rotation still
  enforce the hard minimum.
- The target is `min(next occurrence, last_polled + poll_interval_sec)`: a
  schedule only ever brings a fetch **forward**, never delays it beyond the
  interval, and it is clamped up to `last_polled + poll floor` so it cannot
  undercut the per-feed minimum. Only adaptive (`poll_interval_auto`) and
  non-stale feeds are scheduled.
- It runs on every successful poll, **including `304`**, recomputing from the
  actual poll time so wake jitter cannot drift the alignment. A non-rate-limit
  error clears the schedule so the feed retries on its normal interval.
- `feeds.next_poll_scheduled` (schemaV54) marks the deadline as a schedule rather
  than a rate-limit backoff. `feedRow.Cooling()` and the `feedRefresh` guard must
  treat a scheduled deadline as **not** cooling: no "rate limited" badge, and a
  manual refresh may override it. `ListFeedsDue` itself is unchanged; the rate
  limit invariant above still holds.
- `FeedStore.EarliestNextPollAt` seeds `pollDue`'s wake so a scheduled fetch is
  hit near its target instead of on the next base tick.
- Constants (`scheduleBuffer`, `scheduleJitter`, `scheduleMinSamples`,
  `scheduleMinStrength`) are in `internal/poller/interval.go`; see
  `docs/fetching.md` ("Scheduled to the author's time of day").

## Plugins own site-specific behavior

Site-specific logic lives in a plugin, not the core, through URL-matched
capabilities (`pluginapi.Capability`, added additively over the single `Fetcher`
gRPC service and `APIVersion`-gated). A site whose feed URL shape is known and
rate-limited owns its rules in its plugin while its feed is still fetched by the
generic parser, so `feeds.plugin_name` stays empty:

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

## Image caching (short-lived image URLs)

Some sites sign their image URLs with a lifetime shorter than the poll interval,
so a stored remote URL is broken by the time the card renders. A plugin whose
site does this claims `Match(u, CapImageCache)` (appended capability; no
interface method, no new RPC — it rides the existing `Match` capability int).
The host then caches that feed's images itself.

- The feature is opt-in: a feed with no plugin starts with caching off and the
  user can turn it on from the feed's edit page (`feeds.cache_images`,
  schemaV45). A plugin that claims `CapImageCache` **forces** it on and the user
  cannot turn it off (`plugin.Registry.CachesImages`, `Server.imageCacheForced`;
  `feedUpdate`/`createFeed` OR the stored flag with the forced value).
- At poll time `poller.ingest` (`cacheImages` on the feed) calls
  `imagecache.Cacher.Cache` for the item's `ImageURL` and each image-typed
  enclosure. It is best-effort: a failure logs and leaves that URL remote, and
  it never fails a poll. Downloads are size-capped and concurrent within an item.
- Cache keys are `cache/<folder>/<itemID>/<slot>.<ext>`, where folder is the
  plugin name (`plugin.Registry.ImageCacheFolder`; `feeds` when no plugin
  matches). The stable item id makes a key survive a re-poll even though the
  signed remote URL rotates. A blob already at the slot is reused via
  `filestore.Store.Exists` (no re-download); the primary image is cached first
  and an enclosure that is the same URL (the generic parser mirrors an image
  enclosure into `ImageURL`) reuses its key.
- Keys are stored on `items.image_cache_key` (schemaV45, written by
  `ItemStore.SetItemImageCacheKey`, deliberately **not** touched by the poll
  snapshot refresh) and `item_enclosures.cache_key`. Their byte sizes live on
  `items.image_cache_size` / `item_enclosures.cache_size` (schemaV50), written
  on a fresh download; a reused blob reports size 0 and the store keeps the
  recorded size (a re-poll never zeroes it). `ReplaceEnclosures` carries a
  slot's previous key and size forward when the incoming enclosure has none, so
  turning caching off keeps already-cached images showing; it only stops new
  downloads.
- Render: `web.CachedImageURL(key, remote)` builds `/cache/<key>?u=<remote>`.
  `itemViewData.cachedImageSrc`/`enclosureSrc` use it only for the item's own
  image (not a body image) and only when the view may use the authenticated
  route; `rowThumb` uses it for list cards. `GET /cache/{key...}` (auth-only,
  like `/img`) serves the bytes, or proxies `?u=` when the blob is gone (purged
  cache), so a removed folder degrades to the remote URL instead of a broken
  image.
- Sizes drive the author feed cards and author stats ("cached media",
  `web.FormatBytes`), summed from the DB via `ItemStore.StorageByFeed`/
  `StorageByAuthor` (membership-scoped). The `.ct` sidecars are disk-store
  metadata; `List`/`Stat` ignore them.
- Purge: deleting a user (`Users.ListObjectKeys` includes the item/enclosure
  cache keys) or a feed (`FeedStore.Delete` returns the keys of the items it
  actually removes; re-homed cross-feed items keep theirs) deletes those blobs
  best-effort. `filestore.Store.List` backs `nanoflux storage report` (bytes by
  kind and cache plugin, plus orphaned cached media), `nanoflux storage gc
  --apply` (delete cached blobs no row references) and `nanoflux storage
  backfill` (fill sizes for media cached before schemaV50). Backups exclude the
  whole `cache/` subtree (`backup.excludedFileStoreDirs`), so cached media never
  bloats a snapshot; avatars and icons are still archived.
- A plugin claims the capability with a single `Match` case, so no interface or
  wire change is needed.

## Item categories

Feeds carry context that surfaces without any site-specific code: a feed may tag
every entry with a section (`<category label="..."/>`) and its author
(`<name>/...</name>`). One feed gives the poster as the item author; another
gives the destination section as the category.

- `feedparse.normalizeItem` maps an entry's `<category>` values plus its author
  name(s) into `Item.Categories`. This is the generic parser path. Plugin-fetched
  items set `pluginapi.Item.Categories` directly; `plugin/dispatch.go` copies
  them into `feedparse.Item`, so both paths reach the same store (a plugin can
  mark a post kind, e.g. a reblog or self-reblog, with a single label).
- Every category is canonicalized through `internal/tagnorm`: Unicode NFC,
  trimmed, leading `/` stripped, internal whitespace collapsed, and lowercased,
  with case-insensitive dedupe. A tag is an identifier, never display text, so
  `R/Cats`, ` r/cats ` and `/r/cats` are one value. The normalization runs at
  ingest (`itemCategories`, `mergeCategories`) and again at the storage
  chokepoint (`joinCategories`/`splitCategories`), so a plugin cannot store a
  second spelling.
- Plugins that know a post's origin use the conventional labels `reblog` (the
  item reposts another author's post) and `self-reblog` (it reposts the same
  author's earlier post). They are mutually exclusive: never apply both, and
  prefer the site's origin author id over a display name when deciding.
- Core applies a reserved **media-type** convention at ingest: `type:image`,
  `type:video`, `type:audio` and `type:text`. `feedparse.applyMediaTypeCategories`
  runs in `runIngestPasses` for both the generic and plugin fetch paths, before
  the plugin Categorize pass, and merges through tagnorm (so a plugin-supplied
  label dedupes). It derives the labels from enclosure kinds
  (`ResolveEnclosureKind`), summary `<img>`/`<picture>`/`<video>`/`<audio>`/
  `<iframe>` (an iframe counts as video: stored iframes are stripped at ingest,
  so a raw feed iframe is an embedded-player hint), a direct media item link,
  and visible summary text length (`mediaTextMinRunes`, 1200) for `type:text`.
  `ImageURL` alone never produces `type:image` (it is often a video poster or a
  link-preview thumbnail). A post may carry several labels. A plugin that knows
  media the host cannot see (an embed only it resolves at view time, a gallery
  whose cover is the sole stored image, an image post whose only image is the
  item thumbnail) should add the same labels through
  `Categories`/`CapCategorize`; `pluginapi.CategoryType*` mirrors the values.
  A feed that publishes its post type as a category (`<category>image</category>`
  on imaglr and BDSMLR RSS) is folded by `tagnorm.FoldMediaTypeAliases` onto the
  matching `type:*` label, so the bare word is never stored alongside it.
- `items.categories` (schemaV36) stores them newline-joined (denormalized);
  `Upsert`/`UpdateItemSnapshot` write them, so an already-stored item gains
  categories on re-poll without a re-fetch. `poller.ingest` copies them through.
- Categories feed the tag filter (below) and are available to plugins via
  `pluginapi.Item.Categories`. The former ingest filter-rule system was removed
  for a clean reimplementation; no per-feed rule table remains.

### Tags (normalized category table)

Categories are also normalized for tag browsing and list filtering.

- `item_categories(item_id, category)` (schemaV48, PK + index on `category`,
  FK `ON DELETE CASCADE`) is one row per tag. `ItemStore.Upsert` replaces an
  item's rows via `syncItemCategories` (same newline codec as the column);
  `mergeDedupGroup` folds a loser's tags into the survivor;
  `BackfillItemCategories` (run at startup in `cmd/server/main.go`) fills
  rows for items stored before the migration, and is a no-op once populated.
- `Store.NormalizeData` (startup, after migrations and before the cross-feed
  merge) is the one-time pass for older rows: it lowercases and dedupes
  `items.categories`, rebuilds canonical `item_categories` rows, lowercases
  tag-kind `author_filter_values`, folds bare media words onto `type:*`,
  canonicalizes usernames, display labels and author-link URLs, then writes the
  `data.normalization_v2` settings marker. A username collision after
  lowercasing is a fatal startup error, not a silent rename.
- Filter values use the same normalizer: `store.NormalizeFilterRules` /
  `FilterGroups`, the HTTP `newFilter`/`normalizeFilters` parser (so saved-view
  params are canonical on read), and the final SQL bind points all normalize
  tag values. `visible_items` compares `author_filter_values` to
  `item_categories` by exact `=`, which is why the stored values must be
  lowercase too.
- `ItemStore.ListCategories(userID, ItemFilter{FeedID|AuthorID|CollectionID})`
  returns each distinct tag with its item count, most-used first.
  `ItemStore.ListUserCategories(userID, unreadOnly)` is the global variant for
  `/unread`: every distinct tag across the user's feeds (through
  `visible_items`, so author block rules apply), optionally counted over unread
  items only. It is deliberately not capped; the filter combobox narrows the
  full list client-side as the user types.
- `ItemFilter.Tags` filters a list to items carrying **every** listed tag (AND).
  `ItemFilter.ExcludeTags` hides items carrying any listed tag, and
  `ItemFilter.ExcludeFeedID` hides items seen through one feed. Per-row filters
  use `ItemFilter.TagGroups` / `FeedGroups` / `TimeGroups`: each group has its
  own values and `All` (AND vs OR) and `Exclude` flags; a `TimeGroup` carries
  inclusive `After`/`Before` UTC bounds over `COALESCE(published_at,
  fetched_at)`. The generated `ListItems*` queries are fixed-shape, so any
  tag/group/negative/time filter uses the hand-written
  `ItemStore.listPageTagged` (dynamic `EXISTS`/`NOT EXISTS`; supports
  newest/oldest/magic and all scopes), as a hand-written query alongside the
  generated ones.
  `unreadFilteredQuery` (mark-all/count) applies the same predicates, so a
  filtered mark-all marks exactly the shown items.
- HTTP filters are transient query state (`internal/httpapi/filters.go`): each
  applied row has a kind (`tag`/`feed`/`author`/`time`), action (`show`/`hide`),
  combine (`any`/`all`) and one or more values. A single value uses the legacy
  URL shape `?f=tag:show:r/golang`; multi-value rows use
  `?f=tag:show:any:["r/golang","r/rust"]`; a time row uses
  `?f=time:show:["between","2026-01-01","2026-01-31"]` with values
  `[mode, start, end]` (`before`/`after`/`between`). An author row has no
  combine segment: `?f=author:show:["7","8"]` always ORs. Legacy `?tags=`/`?feed=`
  still parse as show/all filters. Rows are ANDed together for `show` and ORed
  for `hide` (any matching hide row excludes). The modal form submits one
  `filter_row` token per row plus repeated `filter_value_<token>` values (and
  `filter_time_*_<token>` for a time row). Tags are capped at `maxTagFilters`.
  `filterRow` takes a name prefix for cloned/namespaced editors; the author
  edit page's view panels and filter card use the unprefixed fields. The hidden
  token input carries `data-filter-row-token`, which is what `app.js` rewrites
  when it clones a row. Tab, sort, chip and pagination links carry the filters
  with `listFilters.appendFilters`.
- Time rows are resolved at query time in the user's timezone and converted to
  the canonical UTC storage format: a date-only lower bound means start of day,
  a date-only upper bound means the last second of that day, and a supplied
  time makes the bound exact. `/search` is the global all-feeds item browser
  (unread/read/favorites tabs plus sort and filters), and `/unread` remains the
  global unread-only page; both span every feed. Favorites, bookmarks, history
  and custom lists also accept the same filters: history keeps its
  `read_at` order through `ListReadHistoryFiltered`, and a custom list keeps
  its membership order through `ListStore.ItemList`'s filtered path. Author
  settings never persist time rules: `listFilters.rules()` skips time rows and
  `validateAuthorRules` drops them.
- UI: the item modal shows its tags as clickable chips (linking to
  `/authors/{id}?tags=`); a scoped feed/author/collection list, `/unread`,
  `/search`, favorites, bookmarks, history and a custom list
  get a filter dialog with one editable row per applied filter (`show`/`hide`
  action, `tag`/`feed`/`time` kind, `any`/`all` combine, multi-select values)
  plus x (remove) and + (insert another row) controls; a persistent "add
  filter" button keeps an empty row list recoverable. The kind select is shown
  when more than one kind is available; with one feed the feed kind is dropped
  and feed filters are ignored. A time row replaces the value combo with a
  mode select and date plus optional time inputs; its any/all select is hidden
  because it has no meaning there. Each row's kind change swaps its value
  options client-side (`data-filter-row-template`, `data-filter-rows`,
  `data-add-filter-row`, `data-filter-kind`, `data-filter-time-mode` in
  `app.js`). Active-filter chips drop one row; a hidden filter's chip uses the
  `chip-hide` style. The dialog is filter-only. Once the filtered list is shown,
  a `save as view` chip beside `clear all` opens the prefilled create form
  (`filterPanelData.saveViewURL`, canonical `?f=` rows plus `author_id`), so a
  view is only created after the user has previewed the results. The chip is
  shown only where a saved view can express the page's scope (author,
  collection, `/unread`, `/search`), not on favorites, bookmarks, history or a
  custom list, and it is hidden when a saved view is already selected, because
  the page's filters are then only the transient overlay on that view's own
  recipe.
  Author-page feed rows are validated against the author before use
  (`authorFilters`).

## Author filters (always-on allow/block)

Authors can carry persistent filter rules that apply everywhere, configured in
the author settings card. They reuse the transient filter system rather than a
parallel implementation.

- **Same rule shape.** `store.FilterRule` (`kind`, `action`, `combine`, `values`)
  is the canonical row. The HTTP layer's `listFilter` adds labels and URL
  serialization; `store.FilterGroups` is the one conversion to `TagGroup` /
  `FeedGroup` / `AuthorGroup`, used by transient filters, author rules, and the
  preview. Actions are `show`/`hide` internally; the author card labels them
  **allow**/**block**.
- **Author rows.** `kind: author` selects authors; it has no combine control and
  always ORs, like the feed kind but one level up. It matches an item seen
  through any feed **selected by** a selected author (`author_feeds`), which is
  what makes it useful on an author page for cross-feed posts. Values are validated against every author the user owns. Author rows
  are offered when the user has more than one author, on the author card, the
  transient dialog and the saved-view editor.
- **Semantics.** Every allow row must match (like show rows); any matching block
  row excludes (like hide rows). An author with no allow rows allows everything
  not blocked. Matching keys on the author the rule set belongs to: the scoped
  author for that author's page and the assigned author for a saved view (see
  "Saved views"). Global reads use the union view. Feed rules match through
  `author_feeds` membership for the rule's author.
- **Storage (schemaV55, view recreated by schemaV67).** `author_filter_rules` +
  `author_filter_values`, owned by `AuthorFilterStore` (`store.AuthorFilters`).
  `POST /authors/{id}/edit` replaces them when the form carries
  `author_filters_present`; a partial save without the card leaves them alone.
  Feed delete removes its id from `kind='feed'` rows only (a numeric feed id must
  not collide with an author id) and drops any rule left empty; author delete
  removes that id from other authors' `kind='author'` rows the same way.
- **One read path.** `visible_items` (schemaV71) is the global union: an item is
  visible when at least one author's member-feed slice includes it, or when its
  feed has no member author. Item lists, counts, badges, read history, list
  items, and public shared lists select from it. Item detail (`GetItem*`) and
  shared-item fetch stay on raw `items`, so a blocked item is still reachable by
  direct link. The feed library page (`/feeds/{id}`) reads raw items through
  `ItemFilter.Library`, because the library shows a feed's full item set.
  An author scope (`AuthorID != 0` or `Views`) reads raw `items` and applies
  `authorScopeClauseWith`, including the aggregator claim subtraction
  (`UnclaimedOnly`). A collection scope uses `collectionScopeClause`, which
  applies each member author's rules. `authorRulesVisibleSQL` is the per-author
  form of the rule expression; `TestAuthorRulesVisibleSQLMatchesView` guards the
  duplication.
  `visible_items` is `SELECT i.*`, so a future migration that adds an `items`
  column must recreate the view in the same migration.
- **Writes respect it too.** Mark-all read/unread and the scoped filtered mark
  gate on the same predicates as the list (`visible_items`, or an author/view
  branch's own rule check), so hidden items keep their state.
- **Preview.** `POST /authors/{id}/filters/preview` evaluates the submitted
  (draft) rows against raw items scoped to the author's member feeds: allowed is
  the normal group predicate, blocked is its complement. It never persists and
  never double-applies saved rules. The author card re-posts on change
  (`hx-include="#author-filter-fields"`) and on `authorfilterschanged` from
  `app.js`.
- **Transient filters still work.** The funnel dialog remains; its show/hide
  rows intersect with the always-on rules. `app.js` scopes row cloning to the
  nearest `[data-filter-rows]` / `[data-filter-row-template]` and value options
  to the nearest `[data-tag-items]` container, so the dialog and the author card
  share the same component.

## Feeds are a library; author pages show selected feeds

`/feeds` is the library index and `/feeds/{id}` a feed's own item list. An
author's selected feeds also render as cards inside the `details.author-feeds`
section of `/authors/{id}` (`FeedRow`), carrying refresh
(`POST /feeds/{id}/refresh`), an edit link (`GET /feeds/{id}/edit`), the
external home/feed link, the last-polled line and the cached-media stat. The
feed page and the feed editor both carry a history card with "load older items"
(`POST /feeds/{id}/older`); a page request carries the list's tab, sort and
filters and OOB-swaps `#scoped-items` so the loaded entries appear, while an
editor request only refreshes the card.
A feed with no member authors appears only in the library, `/domains` and the global
lists, and `FeedRow` links its title to `/feeds/{id}`.

The feed-scoped list (`/authors/{id}?feed=`) and the feed card's unread badge
use the same author-scoped predicate (`CountFiltered` with `AuthorID` +
`FeedID`), so a cross-feed post reachable through this author's selected feed is
filtered and counted by this author's rules.

The author edit page is a set of independent sections. The profile card (headed
`profile`) auto-saves to `POST /authors/{id}/edit` (name, description, avatar,
links), while the collapsible auto-read card saves from its explicit `apply`
button to `POST /authors/{id}/auto-read`, and the always-on filters card saves
only from its explicit `apply` button to `POST /authors/{id}/filters`. The
delete button names the author it removes. Feeds and views share one `sources`
accordion, and each panel is its own auto-saving form (`POST /feeds/{id}/edit`,
`POST /views/{id}/edit`) that re-renders the whole `<details>` so its summary
title and badges stay current. There is no page-level save button.
`feedEditorPanel`/`viewEditorPanel` supply the form, and
`feedEditorBody`/`viewEditorBody` stay form-less; the lazy fragment routes
(`GET /feeds/{id}/edit-fragment`, `GET /views/{id}/edit-fragment`) return the
form-wrapped panel. `applyFeedForm` is the per-feed writer. The feed delete
control is a `type="button"` action (`data-post-action="/feeds/{id}/delete"`,
`data-confirm`, `data-include="delete_remote_<id>"`) handled by `postAction` in
`app.js`, never a submit button, so pressing Enter saves instead of deleting,
and its label names the feed. The remote opt-in is `delete_remote_<id>`, and the
plugin panel's sync is an htmx button (`hx-params="action"`, `hx-vals`) rather
than a form. Every delete control
(feed, author, list, collection, saved view) follows the same rule: a
`type="button"` explicit action, never a submit button. No destructive control
uses the browser's `confirm()`: `data-confirm` opens the shared in-app
`#confirm-dialog` (via `confirmDialog` in `app.js`) and `hx-confirm` is bridged
to it through `htmx:confirm`, because browsers can silently suppress a native
dialog while the page is not the focused document. htmx-in-panel actions
(refetch, refresh now, load older) use `hx-params="none"` so clicking them does
not post the panel form. Removing an author link or view filter row fires the
enclosing auto-save form's `change` event from `app.js`.

A feed's expanded panel's "author" group is an inline link-style button in the
sentence "add this feed to another author". The button (`data-change-author`)
loads `GET /fragments/change-author` into the shared `#change-author-dialog` (a
topbar dialog, outside the panel form, so its own `<form>` is valid) and
`POST /feeds/{id}/author` adds membership through `FeedStore.AddAuthor`; it never
removes an existing author. The picker excludes authors already on the feed, and
a successful save returns an empty `200` so the dialog closes.

A feed is a library row. It has **no member authors** when `author_feeds` has no
row for it: it still polls, appears in `/feeds`, `/domains`, its own
`/feeds/{id}` page, favorites, bookmarks, history and lists, but it does not
count in the topbar or `/unread` and is on no author page or collection.
Deleting an author deletes the feeds no other author selects; feeds shared with
another author survive. Existing orphan feeds are left alone.

- `GET /feeds` is the feed library, `GET /feeds/{id}` its item list, and
  `GET /feeds/{id}/edit` the standalone editor (the author edit page embeds the
  same editor for its own feeds). `GET /feeds/{id}/items` is the list fragment.
- A feed with member authors still has an author-scoped list at
  `/authors/{id}?feed={id}`; `authorScopedItems` sets `ItemFilter.FeedID` after
  checking the author selects the feed. `FeedRow` links to the author list when
  the feed has a primary member and to `/feeds/{id}` otherwise.
- `ListByAuthor` / `ListByAuthorWithUnread` return nothing for `authorID == 0`,
  so a sentinel can never leak onto an author page. Guard any new
  author-scoped query the same way.
- The add-feed form offers `author_id=none` ("unassigned, library only"); the
  other paths (`/api/save`, extension, plugin provisioning, OPML) still create
  an author.
- Item cards prefer a claiming author, then the earliest member author; author
  pages show the page author and `/feeds/{id}` shows the feed. Tag chips on a
  feed-library row are plain text because there is no single author.

## Author index unread counts are cached

`/authors` is allowed to show approximate unread numbers. The count path uses
the derived `item_claims` table, not one scoped query per view-bearing author.

- `httpapi.authorUnreadCache` (`internal/httpapi/authorcounts.go`) memoizes the
  per-author unread map per user for `authorUnreadTTL` (60s). Like
  `navCountsCache` it is **TTL-only**: there are no invalidation hooks on read
  toggles, mark-all, feed deletes or view edits. The accepted staleness is the
  point; do not add them.
- The entry stores the timezone it was computed under, because a saved view may
  carry a time filter.
- `authorRows` keeps the structural fields live (`ListAuthorsWithFeedCount`,
  `savedViewCountsByAuthor`), so feed counts, view counts, avatars and the taste
  signal never lag. Only `Unread` comes from the cache.
- `computeAuthorUnread` reuses the per-author map the nav-count middleware just
  computed (`navCountsCache.byAuthor`) instead of running
  `UnreadCountsByAuthor` twice in one request. It **clones** that map before
  merging counts; writing into it would corrupt the nav badge, which uses
  `len(map)`.
- It then overrides every claiming author with `UnreadCountsByClaims`, a grouped
  count over `item_claims`. A claim already covers the author's member feeds,
  rules and views, so the index no longer evaluates each saved view per request.
  Aggregators have no claims and keep their member-feed count. This is why
  `item_claims` must stay current.
- `savedViewCountsByAuthor` only validates views and counts them per author. It
  loads the feed title and author name maps once; it does not compile item
  predicates.
- Tests that mutate items and re-render `/authors` must expire both caches
  (`s.authorUnread.ttl = 0; s.navCounts.ttl = 0`).

## Collections index counts are cached

`/collections` is allowed to show approximate unread/read numbers: computing them
costs a scan per collection scope, plus a scoped query per view-bearing
collection.

Collections group **authors** (schemaV68), not feeds. A collection's item scope
is the union of its member authors' pages: their member feeds plus their views.
Auto collections and the synthetic no-collection are gone; `/domains` groups the
feed library by registrable domain as a derived page.

- `httpapi.collectionCountsCache` (`internal/httpapi/collectioncounts.go`)
  memoizes `map[collectionID]store.CollectionCounts` per user for
  `collectionCountsTTL` (60s), with member views' scopes already merged. It is
  TTL-only like the other index caches; do not add invalidation hooks.
- The entry stores the timezone it was computed under, because a member view may
  carry a time filter.
- `collectionRows` keeps the structural fields live (`ListForIndex`: name,
  author count), so only `Unread`/`Read` lag.
- `computeCollectionCounts` is the slow path: `CountsByAuthor` (one grouped
  `visible_items` scan through `collection_authors`), then
  `ListByCollectionAll` + `CountsByScope` (one `UNION ALL`, one branch per
  view-bearing collection) merged on top.
- Rendering is write-free: `/domains` derives its groups from
  `Feeds.ListWithUnread`, and there is no auto/no-collection sync to run.
- Tests that mutate items or membership and re-render `/collections` must expire
  the cache (`s.collectionCounts.ttl = 0`).

## Author link icons

Author links with no label used to fall back to the domain text. They now use a
Simple Icons glyph when one exists.

- Stored author-link URLs are canonicalized through `internal/urlcanon.Link`:
  trimmed, given an `https://` scheme when missing, and with the scheme and host
  lowercased. A default port (`http:80`, `https:443`) is dropped; any other
  port, single-label MagicDNS host (for example `http://nixos:8090/`), IPv6
  literal, and the path/query/fragment are preserved exactly. Both HTTP input
  and `AuthorLinkStore.Create/Update` apply it, and `Store.NormalizeData`
  rewrites older rows.
- `link_icons` (schemaV63) is a **global** domain -> glyph cache: `domain` is
  the normalized host (`www.` removed), `slug` the Simple Icons slug, `paths`
  the newline-joined SVG path data, `found` 0/1. A confirmed 404 is stored as
  `found = 0`, so a domain is looked up at most once. A transient network error
  is never cached; the next author-page render retries it after a 5-minute
  in-memory cooldown. The admin card's recheck is the way to refetch a wrong or
  stale mapping.
- `httpapi.linkIconSlugs` derives the slug from the domain (aliases such
  as `twitter.com -> x`, `youtu.be -> youtube`, `bsky.app -> bluesky` first,
  then the host labels). Slugs are validated with `linkIconSlugRe`, so neither a
  derived nor an admin-supplied slug can escape the Simple Icons path.
- Lookup runs lazily in `authorPage` (`authorLinkIcons`), bounded and concurrent,
  so the redirect after adding a link resolves it immediately. `web.LinkIcon`
  inlines the stored path data with `fill="currentColor"`; only `<path d>` is
  extracted from the fetched SVG (`parseLinkIconSVG` rejects scripts, foreign
  objects and any non-path drawing element), so the remote document never
  reaches the page as markup.
- Rendering: a labeled link shows the glyph before its label; an unlabeled link
  with a glyph is icon-only (the domain stays its `aria-label`/`title`); an
  unlabeled link without a glyph keeps the domain text. Do not switch this to an
  `<img>`: an inline SVG keeps `currentColor` theming and the `↗` external
  marker.
- `/admin` has a **link icons** card listing every association with a preview,
  slug, status and checked time. Admins can recheck a row or delete it so the
  next page render derives it again.

## Saved views

A saved view is a private, named filter recipe that acts as a **source** on an
author page. It never polls, has no URL, and is absent from OPML/plugin/poller
code.

- The entity lives in `saved_views` (schemaV57; schemaV60 removed its scope
  columns and schemaV61 its tab/sort), separate from `feeds`.
- A view stores its title, assigned author and the canonical `?f=` filter
  params. It always matches **all feeds**; limiting it is expressed through its
  own filter rows. The tab and sort are page state, not saved on the view.
- Views reach a collection through their author. Collections group authors
  (`collection_authors`, schemaV68), so a collection's source set is its member
  authors' member feeds plus those authors' views. `ItemFilter.CollectionViews`
  still feeds `collectionScopeClause`, but the predicates are resolved from the
  member authors (`SavedViewStore.ListByCollection`); every collection read
  (list, counts, tag options, home sections, the JSON API) must pass them. A
  view has no collection picker of its own.
- A collection item reached only through a member view (its owner feed and
  cross-feed memberships are outside the collection's feeds) carries
  `ItemWithFeed.ViewSources`, and the card shows the view's **author** (a link to
  `/authors/<authorID>`), never the view's title. On a card that author link
  **replaces** the feed/author attribution, which stays in the item details; the
  modal links the view's author too, without surfacing the view.
  `annotateCollectionViews` computes this with `ItemStore.MatchingViews`, which
  reuses `viewFilterClause`; `ItemViewSource` carries the view's `AuthorID` and
  `AuthorName`. `dedupItems` unions the view sources of merged rows, and
  `viewSourceAuthorList` collapses them to distinct authors for rendering.
  `ItemWithFeed.CollectionID` carries the collection through row toggles so the
  author survives a swapped row.
- A view follows its assigned author's collection memberships
  (`SavedViewStore.CollectionIDs`, `ListByCollection`, `CollectionsByView`).
  Collections are edited on the author edit page's collections card
  (`POST /authors/{id}/collections`).
- `author_id` is required (schemaV65) and is the author the view feeds, exactly
  like a feed. An author page's scope is `member feeds OR every assigned
  view`, so a subreddit feed plus a view such as `tag=u/example-poster` can
  replace a per-user profile feed. There are no unassigned views: the migration
  assigns each legacy unassigned view to an author named after the view.
- A view must have at least one filter row. An unfiltered view would pull every
  post into the author, so `savedViewFormFromRequest` rejects one and
  `authorStoreViewFilters` skips any legacy blank view.
- `?view=<id>` on an author page selects a saved view; `?tab=unread|read|favorites`
  selects the tab (default unread). `tab` is the canonical tab param on every
  scoped list (author, collection, list, saved view); a legacy non-numeric
  `?view=unread|read` is still accepted as a tab fallback. The shared tab, sort,
  filter-chip, filter-dialog and pagination helpers carry both values through
  `scopedViewQueryFor` and `scopedViewSep`.
- The store scope is `store.ViewFilter` + `ItemFilter.Views`. `authorScopeClause`
  builds the OR of the author's member feeds and each view predicate; `viewFilterClause`
  applies the view's tag/feed groups and time windows. `listPageTagged` is forced
  whenever `Views` or `CollectionViews` is non-empty, and `unreadFilteredQuery`
  delegates to the same predicate builder so mark-all and unread counts include
  views.
- Author stats, posting frequency, tag options and `/authors` unread counts use
  the same union (`StatsFilter`, `RecentTimesFilter`, `ListCategoriesFilter`).
  Collection index counts and tag options use it too when the collection has
  views (`applyCollectionViewCounts`, `ListCategoriesFilter`).
- A saved view follows the always-on rules of the author it is assigned to, not
  the rules of the author who owns the feed its items come from. This is what
  lets one aggregator feed serve several authors: each author's views are sliced
  by that author's allow/block rules while the feed owner's rules keep applying
  to the owner's own feed. The view predicate carries `AuthorID`
  (`store.ViewFilter`); `viewFilterClause` applies `authorRulesVisibleSQL` for
  it.
- There is no `/views` index and no standalone view or edit page. A view is
  opened as `/authors/{id}?view={viewID}` and edited like a feed, in the author
  edit page's `sources` accordion. The routes that remain are `GET /views/new`,
  `POST /views`, `GET /views/{id}/edit-fragment`, `POST /views/{id}/edit` and
  `POST /views/{id}/delete`. Deletion returns to the view's author edit page.
- Feed filter values are validated on save and load against the user's feeds, so
  deleting a feed degrades the view rather than breaking it.
- Creation happens from the inline `save as view` chip beside `clear all`,
  after the results are previewed; it sends the draft filter rows to
  `/views/new`. The topbar add-caret menu also links to a blank form. The
  create page seeds its title from those filters (`savedViewTitleFromFilters`):
  one value is used as-is, and a larger recipe joins each row's label with `, `,
  parenthesizes multi-value rows and prefixes hide rows with `not `. The title
  is clamped to `maxSavedViewTitle` bytes and stays editable. The create form
  uses the same author picker as the feed form
  (`authorPicker`/`authorCreateFields`): `author_id=new` shows the embedded
  create-author fields, so a view cannot be saved without an author. The form
  reuses `filterRow`; a view-scoped author page reuses `scopedItemsData` with
  its `ViewID` set.
- An author page has one collapsible `sources (N)` section combining its feeds
  and views; the page itself has no add-feed/add-view controls. The collection
  page's `sources` tab renders a view as a source card matching its feed cards:
  the bookmark glyph plus its linked name, the author, and its unread count, with
  no edit action; the tab, the collection edit page and the home dashboard's
  pinned collection sections include view-sourced items.
- The author edit page inlines views in the same auto-saving `sources` accordion
  as feeds. Each view panel is its own form (`POST /views/{id}/edit`) that
  re-renders the whole `<details>`; the lazy fragment route is
  `GET /views/{id}/edit-fragment`. Changing the panel's author moves the view:
  the handler replies with `HX-Redirect` (or a normal redirect) to the new
  author's edit page instead of leaving a stale panel behind. Inline delete is a
  `type=button` `data-post-action` to `/views/{id}/delete`.

## Stats page

`GET /stats` is the private viewing-statistics page (linked from the user menu).
It is computed per request and deliberately not precached: a personal reader's
dataset is small, and the page may be a little slow.

- **Signals.** There is no per-item view/open event. The only engagement signals
  are `items.read`/`read_at`, `favorite`, `bookmark`, `item_progress`, and
  `shared_items`. Popularity therefore means "most read / highest read rate /
  most favorited", not "most clicked". `read_at` is the only timestamped state;
  `favorite` and `bookmark` are booleans with no timestamp, so those charts are
  current totals, never trends. Legacy `read = 1 AND read_at IS NULL` rows are
  excluded from the time-series charts (they have no place on a timeline) but
  still count in the totals.
- **Scoping.** `internal/store/stats.go` reads from `visible_items` for every
  item aggregate (`StatsOverview`, `StatsReadSeries`, `StatsTopSources`,
  `StatsTags`, `StatsUnreadAging`, `StatsReadLag`, `StatsMedia`), so the
  always-on author allow/block rules apply exactly as in the lists. Source
  counts are grouped by the feed's primary member author, so a cross-feed post is
  attributed once. The hidden system feed (saved pages) is excluded.
- **Period.** `?period=30d|90d|1y|all` (default `90d`, via `statsPeriodOf`).
  Activity series filter on `read_at`; source/tag aggregates filter on item time
  (`COALESCE(published_at, fetched_at)`), so "top sources in the last 30 days"
  means posts that appeared in that window. Unread aging is present-tense and
  ignores the period.
- **Timezone.** Per-day bucketing, the weekday/hour heatmap and streaks happen in
  Go via `web.Location(u.Timezone)`, not SQLite date math, because SQLite does
  not honour the user's IANA timezone across DST boundaries. Streak adjacency is
  compared by calendar day (`AddDate`), not elapsed 24h.
- **Chart granularity.** Daily bars for 30/90 days, weekly for a year, monthly
  for all time (`buildActivityBars`), so a long range never collapses into
  unreadable slivers.
- **Rendering.** `views_stats.templ` renders plain server markup (CSS bars, a CSS
  heatmap grid, tables and list bars). There is no JS chart library and no inline
  JS, so everything works under the CSP. Styles live under the "Stats page"
  section of `app.css`.

## Appearance

Per-user display preferences live in the settings "appearance" card and are
stored on `users` (schemaV43), rendered server-side into the topbar and
`<html>`:

- `users.hide_unread_counts` hides the numeric unread/authors badges in the
  topbar. `basePage` adds `class="hide-counts"` to `<body>` when set (CSS hides
  `.nav-count`), and `app.js`'s `refreshNavCounts` no-ops while that class is
  present so the client badge refresh cannot recreate a hidden badge.
  `settingsAppearanceUnreadCounts` (`POST /settings/appearance/unread-counts`).
- `users.hide_unread_nav` moves the `unread` nav item into the user menu.
  Because that changes shared topbar markup rather than a settings fragment,
  `settingsAppearanceUnreadNav` (`POST /settings/appearance/unread-nav`)
  responds with `HX-Refresh: true` so htmx reloads the page.
- `users.grid_max_columns` (2..6, default 2) caps grid display columns. It is
  emitted on `<html>` as `--grid-columns` (both via `basePage`); app.css uses
  `repeat(var(--grid-columns, 2), ...)`. `store.ClampGridColumns` is the
  canonical clamp. `settingsAppearanceGridColumns`
  (`POST /settings/appearance/grid-columns`) rejects out-of-range values.
- `users.show_tag_cloud` (schemaV66, default off) enables the collapsible tag
  cloud on author pages. `settingsAppearanceTagCloud`
  (`POST /settings/appearance/tag-cloud`) toggles it. The cloud reuses the
  author's existing tag-count query, drops reserved `type:*` media labels, and
  links each tag to the current author list with a `show`/`all` tag row.
- Theme and accent color (`users.theme`, `users.accent_color`) were re-homed
  into the same appearance card but keep their existing routes
  (`POST /settings/theme`, `POST /settings/accent`); their handlers render the
  card's per-control sub-fragments (`appearanceTheme`/`appearanceAccent`).
  `views_settings.templ` no longer has standalone theme/accent cards.

## Auto-read

- `users.auto_read_after_days` (schemaV32) is a per-user retention window:
  unread items older than it (by `COALESCE(published_at, fetched_at)`) are
  marked read. `0` = off; default 30. Set via the settings auto-read card
  (`POST /settings/auto-read`, options 3/7/30/60/off).
- `authors.auto_read_after_days` (schemaV59, nullable) overrides that window
  per author: `NULL` inherits the account window, `0` is off for that author,
  and a positive value is its own window. It is set on the author edit page's
  card (`POST /authors/{id}/auto-read`, options inherit/3/7/30/60/off) and
  rendered by `authorAutoReadCard`. Scope is the author's **displayed slice**:
  member feeds with the author's rules, plus (for a claiming author) claimed
  items. An aggregator also excludes claimed items.
- `ItemStore.MarkAutoRead(userID)` is the sweep,
  `MarkAutoReadForAuthor(userID, authorID)` its single-author form. It loops the
  authors with an effective window > 0 and notes the item's `read` flag, so
  shared read state means one author's sweep marks the item read everywhere.
  An item on a feed with member authors is never touched by the account-wide
  residual pass, so an author with auto-read off is protected. Feeds with no
  member authors use the account window.
- `maintenance.Sweeper` runs `MarkAutoRead` at startup and every 24h
  (`maintenance.DefaultInterval`), started in `cmd/server/main.go`. It runs for
  every user, because an author override may be on while the account window is
  off. The settings handler and the author edit handler also sweep immediately
  after a save, scoped to the changed author when one is involved.
- The sweep only flips `read`/`read_at` — nothing is deleted, so it is
  reversible with "mark all unread". Deletion is the separate opt-in sweep
  below.

## Delete old read items

A second, optional window deletes read items. It is independent of auto-read:
with the read window off it still cleans items the user marked read manually.

- `users.auto_delete_after_days` (schemaV70, default 0/off) is the account
  window; `authors.auto_delete_after_days` (nullable: NULL inherits, 0 off)
  overrides it per author. Options are 7/30/90/180/365/off. For a shared item the
  effective window is the **maximum** across its member authors and claiming
  authors; any of those with `0` blocks deletion. Feeds with no member authors
  use the account window.
- The clock is `items.read_at`, not item time: an item becomes eligible only
  after it has been read for the window. Legacy `read = 1 AND read_at IS NULL`
  rows are never deleted.
- `items.unprotected_at` (schemaV70) restarts the window when an item leaves
  its last list, favorite or bookmark. `SetFavorite(false)`,
  `SetBookmark(false)`, `ListStore.RemoveItem` and `ListStore.Delete` stamp it;
  favoriting, bookmarking or adding to a list clears it. Deletion also requires
  `unprotected_at` to be older than the same window, so an accidental removal
  gets one full window to be restored. A stamp while the item is still
  protected is harmless because the final removal stamps it again.
- Never deleted: unread items, items in any `list_items` row, favorites,
  bookmarks, and items owned by the hidden system feed (saved pages).
- `ItemStore.DeleteOldReadItems(userID)` / `DeleteOldReadItemsForAuthor` select
  and delete in bounded 500-row write transactions (so the eligibility check
  cannot race a favorite or list add) and return the deleted count plus the
  cached-media keys (`items.image_cache_key` and
  `item_enclosures.cache_key`) to purge. The FK cascade removes memberships,
  enclosures, categories, list rows and shares.
- `maintenance.Sweeper` runs the delete pass after the auto-read pass and purges
  the returned blobs through `SetFileStore` (wired in `cmd/server/main.go`).
  The settings and author save handlers also run it immediately. The eligibility
  CTE unions member-author and claiming-author windows; there is no
  `feeds.author_id` join.

## Bookmarks and favorites

Two native per-item lists, each a boolean column plus a `users.*_share_token`
(mirroring each other), with distinct meanings:

- **Bookmarks** (`items.bookmark`, schemaV42) are save-for-later: the extension
  and the in-app "save url for later" dialog default to them. `POST
  /bookmarks/share`, public `GET /b/{token}`, pinned on `/lists`, and a tab on
  author pages. No backfill: bookmarks start empty.
- **Favorites** (`items.favorite`) are the taste signal for the magic sort below.
  `users.favorites_share_token`, public `GET /f/{token}`.

Both are toggled from the item row/modal (`favToggle`/`bookmarkToggle`) and the
add-to-list picker (`listsCombo` pseudo-values `favorites`/`bookmarks`).

## Magic sort

Item lists can sort by feed taste instead of time. `ItemFilter.Magic` dispatches
to `ListItemsMagic` (offset-paged, no keyset cursor; `?sort=magic`). The taste
sorts are offered only where a list spans authors: the global unread page,
`/search`, a collection's item list, and a pinned home section (a collection
unread list). An author page, favorites, bookmarks and a custom list offer
newest/oldest only. `scopedItemsData.Sorts` (a `sortSet`) is what the picker
renders, and `sortSet.coerce` maps a sort the scope or tab does not offer onto
`newest` in both the page and the load-more handler, so the picker and the
actual order cannot disagree.

- Ranking is hard-tiered and transparent: the manual rank dominates, then the
  feed's favorite count, then item time. `CASE WHEN f.rank > 0 THEN 0
  WHEN f.rank < 0 THEN 2 ELSE 1 END`, then `fav_count DESC`, then
  `COALESCE(published_at, fetched_at) DESC`.
- `feeds.rank` (schemaV42) is the per-feed manual lever: -1 lowered, 0 neutral,
  +1 raised. `FeedStore.SetRank` clamps to that range.
- `GET /settings/algorithm` is the editor (`favoritesAlgorithmPage`): feeds
  listed by favorite count with a three-state `rankControl`; `POST
  /feeds/{id}/rank` swaps the control. `FeedStore.ListWithFavorites` backs it.
  The settings page's magic sort card summarizes it (feed, favorite, raised and
  lowered counts) and links to it; the lists page no longer links to the editor.
- The sort picker (`SortControl`/`SimpleSortControl`) replaces the old two-way
  `?dir=` control on every item list. `itemSortOf` still reads legacy `?dir=asc`
  as `oldest`.

## Momentum sort

`?sort=momentum` (`ItemFilter.Momentum`) is a second sort for the unread list:
it groups items into contiguous **feed** blocks, ordered by the feed's unread
count in the same filtered set ascending, then by feed title and id, and orders
inside a block newest first. It groups by feed because a shared feed has no
single owner author.

- It is unread-only and offset-paged like magic. It is offered on the global
  unread page, `/search`'s unread tab, a collection's unread tab, and a pinned
  home section; a read/favorites tab, an author page and a native list do not
  offer it, and a request that arrives with `?sort=momentum` there coerces to
  newest (see `sortSet.coerce` and `unreadSorts`).
- It always uses the hand-written `listPageTaggedFrom` path (never a generated
  query), because the backlog is a `COUNT(*) OVER (PARTITION BY f.id)` window
  over the filtered rows. The window is projected away in an outer select so
  `scanItemList` still sees the fixed row shape. Filters, collection views and
  the always-on author rules therefore shape the backlog exactly as they shape
  the list.
- Attribution prefers a claiming author, then the earliest member author, so a
  shared feed's post is credited to a real page.
- Because the backlog is live, marking items read shifts later offsets; the same
  caveat magic has. Mark-page-read reloads the list, so the common flow is
  unaffected. The active sort shows an "authors with the fewest unread first"
  hint.

## Saved pages

The extension can save an arbitrary page ("watch later") when the current page
has no feed. A saved page is a normal `items` row under a hidden per-user system
feed, so lists, favorites, bookmarks and share pages all work
unchanged.

- `authors.is_system` / `feeds.is_system` (schemaV34) mark the hidden pair.
  `Store.EnsureSystemFeed`/`EnsureSystemAuthor` create them lazily;
  `Store.SavePage` upserts by `guid` (`page:<normalized-url>`, so re-saving is
  idempotent) and adds list membership (a `listID` of 0 skips membership).
- The system feed is `enabled = 0`, never polled, and excluded from every feed
  and author listing (`ListFeeds*`, `ListAuthors*`, `ListAllFeeds`, collections,
  OPML, plugin reconcile). `FeedStore.ByID`/`AuthorStore.ByID` return
  `ErrNotFound` for them, so their pages 404 instead of rendering.
- Saved pages surface **only** in lists, favorites and bookmarks. The
  `ListItems` queries keep them out of the unread/read/feed/author/collection
  streams (`AND (f.is_system = 0 OR favorites = 1 OR bookmarks = 1)`);
  `CountUnread`/`MarkAllItemsRead`/`MarkAllItemsUnread` exclude them. They stay
  favoriteable, bookmarket and subject to the auto-read sweep.
- `ItemWithFeed.FeedIsSystem` drives rendering: the row/modal show "saved" as
  plain text (no link to the hidden feed/author) and `dedupItems` never merges a
  saved page into a feed item.
- The extension/in-app save defaults to the native **bookmarks** list
  (`saveTargetBookmarks`), creating no user list; the picker can pick a real list
  or type a new name. Routes: `POST /api/ext/page-form` and
  `POST /api/ext/page-save`.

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
  advertised by `Meta.HasSettings`. `SettingField.Kind` is `text`,
  `password` (write-only), `url`, or `bool` (a checkbox, delivered to `Configure`
  as `"1"`/`"0"`). Added in APIVersion 0.5; `bool` is a later additive kind.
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

### Resume playback position

Watching is resumable per user, server-side: a partially watched video reopens at
the saved position from any login or device. Nothing uses localStorage.

- `item_progress` (schemaV56) is keyed `(user_id, progress_key)`. The key is the
  media identity, not the item: a plugin can supply one (for example a YouTube
  video id) so the same video stored through two items shares a position, and a
  normal enclosure falls back to `item:<id>`. `item_id` is informational and is
  deliberately **not** a foreign key, so deleting the item that carried the media
  keeps a position another item can still resume.
- A plugin makes media resumable with the pure `PlaybackProvider` capability
  (`CapPlayback`, matched on the item's link): `PlaybackFor(link)` returns the
  media key and a core player adapter name. The registry prefixes the key with
  the plugin name (`plugin:<name>:<key>`) and memoizes the answer per link, since
  it runs on every render and every progress write. Core owns the adapters:
  `native` (a `<video>`/`<audio>` element, including hls.js) and `youtube`
  (`web.ResumeEmbedSrc` adds `start`/`enablejsapi`/`origin`; `media-progress.js`
  drives it over postMessage, so no third-party script is added to `script-src`).
- `loadProgress` attaches `itemProgress` to the authenticated item view only; the
  public share page has no user, so it never resumes or writes.
- `POST /items/{id}/progress` upserts. Restoration is seamless: the modal renders
  no "resume at" label or reset control, and a user who wants to start over does
  so in the player itself. A write under 10s clears the row and a finish (within
  20s or the last 5%) deletes it, so a completed video starts over. Every write
  trims the user to `MaxProgressPerUser` (200) rows.
- `maintenance.Sweeper` also deletes rows older than `NF_PROGRESS_RETENTION`
  (default 90 days; 0 disables the sweep).

### Item media duration

- `items.duration_sec` (schemaV37) is a media item's runtime in seconds, NULL
  when unknown. `pluginapi.Item.DurationSec` carries it across the gRPC plugin
  boundary; `store.Item.DurationSec` and `poller.ingest` pass it through.
- It is part of the upsert snapshot, so re-polling refreshes it on an existing
  row (`UpdateItemSnapshot`). Cards show it as a bottom-right pill
  (`web.FormatDuration`); 0/unknown renders nothing.

### Enclosure render kinds (core-owned players)

A plugin declares *what* an enclosure is; the core owns *how* it renders, so no
plugin ships a player. This replaces the old "a manifest needs a frontend we do
not have" limitation.

- `pluginapi.Enclosure` gained `Kind`, `Poster` and `Title` (APIVersion stays
  `0.5`; additive). `Kind` is a string: `""` (auto), `image`, `audio`, `video`,
  `hls`, `link`, with `pluginapi.EnclosureKind*` constants.
- One resolver is the source of truth: `feedparse.ResolveEnclosureKind(kind,
  rawurl, mime)`. A declared kind wins; otherwise MIME, then URL extension
  (`.m3u8` → `hls`). `web.EnclosureKind` (render) and `imagecache.isImage`
  (cache) both delegate to it, so a generic-parser `.m3u8` is `hls` too.
- The `pluginapi` and `feedparse` constant sets are duplicated by necessity
  (`pluginapi` cannot import `internal/feedparse`); keep them in sync.
- `views_items.templ` dispatches on the resolved kind: `hls` → `<video
  data-hls poster>` played by the lazily-loaded hls.js (`static/hls-video.js`);
  `video`/`audio` → native `<video>`/`<audio controls>`; `image` inline; else a
  download link. The poster is the enclosure's `Poster`, else the item's
  thumbnail (`itemViewData.enclosurePoster`).
- Storage: `item_enclosures.kind`/`poster` (schemaV46); `poller.storeEnclosures`
  and `store.ReplaceEnclosures`/`Enclosures` carry them.
- `RenderRequest` also gained `GUID`, `Kind`, `Categories` and `Enclosures`, so a
  view-time renderer sees the stored media instead of only
  link/summary/imageURL.
- Plugin-shipped assets and arbitrary custom renderers (a plugin bundling its
  own JS/CSS) are **not** supported; that would be a separate capability. Any
  media a site can express through these kinds should use them.

### Item identity and dedup

- Items are deduplicated on `(feed_id, dedup_key)` (schemaV35). `dedup_key` is
  the plugin's `Item.Identity` when set, else its `GUID` (`store.dedupKey`). The
  legacy `UNIQUE(feed_id, guid)` remains but is no longer the conflict target.
- `Identity` exists so a plugin whose `GUID` changes shape for the same entry
  (e.g. a post URL → `"scheme:<id>"`) does not store it twice. Existing rows
  were backfilled `dedup_key = guid`. New plugins should set `Identity` from the
  site's immutable id; the generic parser leaves it empty (identity == GUID).
- A GUID-scheme change already split rows can be repaired with `nanoflux item
  dedup` (report) / `--apply` (merge). `ItemStore.FindDedupGroups` /
  `DeduplicateItems` group only same-feed + same-link + same-published-time rows
  (conservative), keep the most recently fetched row (the current scheme), and
  carry over read/favorite state, enclosures, list memberships and shares. The
  merge runs in one transaction; verify integrity + FK after a run.

### Cross-feed items (one item-id per post)

The same post can be subscribed twice: through one feed and through another that
also carries it. It is stored as one row, not two, so read/favorite/list/share
state is shared and the combined streams count it once.

- `items.user_id` (schemaV38) denormalizes the owner; `items.cross_key` is the
  per-user cross-feed identity (`site:type_<id>`, empty when not dedupable).
  `items.feed_id` remains the owner/display feed. `item_feeds(item_id, feed_id)`
  is the membership set; feeds list items through it, while the display join
  still uses the owner feed.
- `store.crossFeedKey` normalizes the plugin-supplied `SharedKey` into the stored
  key (it now just trims). The identity is the plugin's: its `SharedKeyer` sets
  the key, identical in every feed that carries the post. Nothing else is
  cross-deduped unless a plugin supplies a `SharedKey`.
- `ItemStore.Upsert` resolves by `(user_id, cross_key)` first: a post already
  stored through another feed gains a membership (and its snapshot is refreshed)
  instead of a second row. Its `inserted` return means "new to this feed" (new
  row or new membership), which the poller uses for history exhaustion. When the
  cross-key row lives in another feed and this feed still has a pre-cross-key
  duplicate (empty `cross_key`) for the same `dedup_key`, the upsert folds that
  duplicate into the keyed row. Do not adopt the key by
  `(feed_id, dedup_key)`: that retargets the stale duplicate and violates the
  unique index, which rolls back the whole page and blocks the feed forever.
- A partial unique index `idx_items_cross ON items(user_id, cross_key) WHERE
  cross_key <> ''` enforces it. It is created by
  `ItemStore.MergeCrossFeedDuplicates` **after** merging pre-existing duplicate
  rows (the migration cannot backfill `cross_key`, since old duplicates would
  violate the index). The merge also folds an empty-cross-key row into the keyed
  row for the same post (`dedup_key`), keeping the keyed row as the survivor.
  The server runs that merge at startup, next to `CanonicalizeFeedURLs`;
  `nanoflux item cross-dedup` is the manual/report form. The merge carries
  read/favorite state, memberships, enclosures, lists and shares, and is
  idempotent.
- `FeedStore.Delete` re-homes items the deleted feed owns that are also members
  of another feed, so deleting one feed does not delete a post still reachable
  via another.
- Attribution comes from the plugin's `Decoration` (see "Plugins own
  site-specific behavior"): the old core attribution helpers are gone, and the
  row/modal render `ItemWithFeed.Attribution` (already resolved by the store from
  the decoration's tokens). `ItemWithFeed.Sources` is populated from
  `item_feeds`; the title-based `httpapi.dedupItems` remains only for near-
  duplicate titles and skips items with a `CrossKey`.
- A card (list, grid, cards, home section) shows **one source line**:
  the view author when `ViewSources` is set, else the decoration attribution,
  else the author, else the feed. It never renders the alternate feeds or a
  view's title. `sourcesList` ("also in <feed>") is the item details' form,
  rendered from `itemViewData.Sources` in the modal; keep the card to one source
  so a long meta line does not crowd the row.
- A poster (or sub) link must not depend on the item's `item_feeds` membership:
  a cross-feed post seen through one feed only gains a membership in the poster's
  feed once *that* feed has polled the post, so resolving the poster from
  `Sources` alone left it externally linked until then (the "same feed, same
  poster, only one linked" bug). The store's `decorate` resolves each
  decoration token against the user's **subscribed** feeds via the URL policy's
  `FeedToken` (derived from the feed URL, not its title, so a rename still
  resolves). It runs inside `attachSources` (user-scoped) on every list/detail
  path; the public list page passes user 0 and skips the resolution.

## Combo boxes and controls (shadcn-templ)

Single- and multi-select form fields use copied shadcn-templ components, so long
option lists are searchable. See
[`docs/vendored-web-components.md`](docs/vendored-web-components.md) for the
full guide (regeneration, adding components, gotchas). The invariants that bite:

- Component source lives in `internal/web/ui` (pinned shadcn-templ
  `v2.0.0-beta.16`). The Tailwind output
  (`internal/web/static/shadcn.css`), the hashed JS bundle, `_templ.go` files and
  `internal/web/ui/scripts_bundle.go` are generated and committed. Run
  `mise run gen` and `mise run ui:gen` after changing components, then commit
  the outputs. Runtime and the Docker build never need node or Tailwind.
- Use the uncontrolled props: `DefaultValue`, `DefaultValues`,
  `DefaultChecked`. The controlled props (`Value`, `Values`, `Checked`) make
  the JS wait for an owner update and ignore the user.
- The components render their own hidden native inputs, so normal form submits
  and htmx see the expected field values. Field-level htmx attributes go on the
  wrapper via `comboFieldAttrs` (`views_combo.templ`), which adds
  `hx-disinherit="*"`, a `from:` trigger on the hidden input, and `hx-include`
  for the field. Do not put htmx attributes on the text input.
- Components self-initialize through their MutationObserver, including markup
  cloned by `app.js` or injected with `fetch` + `innerHTML`. Keep
  `htmx.process` for htmx attributes only.
- The home pinned-collection list is plain server markup reordered by
  `static/home-reorder.js`, not a component with an imperative renderer.
- Popups are portaled into the nearest `<dialog>` by `static/shadcn.js`, because
  a body-portaled popup would render behind a native modal dialog.
- Tailwind preflight is intentionally not imported. `app.css` keeps the page
  base and scopes its generic form rules with `:not([data-slot])`. Do not
  remove those guards or shadcn controls will inherit the app button/input look.
- For a plain fixed-set choice where search adds nothing, prefer the custom pill
  picker (`PickerControl` in `views_items.templ`); see `/settings` home screen.

## Security invariants

- **First account and signup.** There is no admin env var and no default
  account. `Server.allowSignup` opens signup only while `CountPersistent()==0`
  (checked before the `allow_signup` setting, so a settings read error cannot
  lock out a fresh install), or when the admin has enabled it. The first signup
  runs `UserStore.CreateFirstAdmin`, which promotes the account in the same
  transaction and flips `allow_signup='0'`; a concurrent second signup simply
  becomes a normal user. `schemaV17` seeds `allow_signup='0'`. Recovery is the
  CLI (`nanoflux user create --admin`, `user set-admin`).
- **Usernames are canonical lowercase.** `UserStore.Create` and
  `CreateFirstAdmin` store `tagnorm.Username(name)` (trimmed, NFC, lowercase), and
  `ByUsername` applies the same transform, so login and the API are
  case-insensitive. `Store.NormalizeData` lowercases existing accounts and
  aborts startup when two of them collide instead of renaming one.
- **Ingest sanitizer.** `internal/sanitize.HTML` (bluemonday, raster-only media,
  no script/style/iframe/svg/event handlers/js URLs) is applied at the store
  write boundary: `ItemStore.Upsert` (covers feed summaries, plugin items and
  saved pages) and `ItemStore.SetContent` (enriched bodies). Item bodies are
  still rendered with `templ.Raw`, so the sanitizer is the only thing keeping
  feed HTML inert; do not add a new write path that stores an item body without
  going through these methods.
- **SSRF guard.** `internal/safedial.Client` refuses non-public addresses and
  dials the resolved IP itself (DNS-rebinding safe). It backs the poller client
  (hence plugin `Host.Do` and `imagecache`), the httpapi client (discovery,
  oEmbed, avatars, icons, `/img`). Do not construct a bare `http.Client` for a
  user-supplied URL. `NF_ALLOW_PRIVATE_FETCH=1` is the LAN opt-out, read per
  client construction.
- **CSRF.** `csrfMiddleware` requires `hex(sha256("nanoflux-csrf:"+session))` on
  unsafe methods, from `X-CSRF-Token` (htmx/fetch, set in `app.js` from the
  `<meta name="csrf-token">`) or a `csrf_token` hidden field (`@csrfField()`).
  Exempt: `/login`, `/signup` and `/api/` (Bearer). Every new
  authenticated plain `<form method="post">` needs `@csrfField()`; htmx forms
  are covered by the header.
- **CSP / no inline JS.** `securityHeaders` sets a strict CSP plus
  `X-Frame-Options`, `nosniff` and HTTPS-conditional HSTS. `script-src` has no
  `unsafe-inline`/`unsafe-eval`, so inline `on*` handlers and htmx `hx-on` are
  forbidden: wire behaviors through `data-*` hooks in `app.js`. `style-src`
  keeps `unsafe-inline` (inline style attributes and vendored component styles).
  The landing page's highlight.js bootstrap is `static/marketing.js`, not
  inline. `frame-src` is intentionally `https: http:` (not an allowlist), like
  `img-src`/`media-src`: the app renders third-party player iframes resolved at
  view time (oEmbed providers such as vimeo or imgur, and plugin `Render`
  `EmbedSrc`), whose hosts cannot be known ahead of time. This is safe because
  stored feed/plugin HTML cannot inject an iframe (`sanitize.HTML` strips it at
  the store boundary), so the only frames are core-emitted, and `'self'` is
  deliberately absent so an embed cannot frame the app's own pages. Keep
  `frame-ancestors 'none'`, `object-src 'none'` and the strict `script-src`.
- **Images are raster-only.** `internal/imageutil.Sniff` rejects SVG/HTML; it
  gates `/img`, author avatars, source icons and `imagecache`, and the
  byte-serving routes add `Content-Security-Policy: default-src 'none'; sandbox`.
  Never trust an upstream `Content-Type` alone.
- **Sessions are hashed.** `SessionStore` stores `sha256(raw token)`; lookups
  hash the presented value. The settings page keys revoke by the stored hash and
  `DeleteByHash`; `DeleteUserSessionsExcept` hashes the kept token. The raw token
  still lives only in the HttpOnly cookie (and CSRF derives from it).
- **Error text.** Fetch failures are shown through `feedPreviewError` (categorized,
  never the URL or raw error); the underlying error is logged with the URL
  (`feed preview failed`, poller `poll feed`). Do not return `err.Error()` to a
  user.
