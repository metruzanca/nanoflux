# Items and media

How an item is identified, stored, decorated, deduplicated and rendered. `GLOSSARY.md` has the vocabulary: item, membership, attribution, tag, saved page.

## Item categories

Feeds carry context that surfaces without any site-specific code: an entry's
`<category label="..."/>` values and its author name (`<name>/...</name>`) both
become tags. One feed may give you the destination section, another the
poster's handle.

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

## Tags (normalized category table)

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

## Item identity and dedup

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

## Cross-feed items (one item-id per post)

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
- Attribution comes from the plugin's `Decoration` (see
  [`plugins-host.md`](plugins-host.md)): the old core attribution helpers are
  gone, and the row/modal render `ItemWithFeed.Attribution` (already resolved by
  the store from the decoration's tokens). `ItemWithFeed.Sources` is populated
  from `item_feeds`; the title-based `httpapi.dedupItems` remains only for
  near-duplicate titles and skips items with a `CrossKey`.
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

## Image caching (short-lived image URLs)

Some sites sign their image URLs with a lifetime shorter than the poll interval,
so a stored remote URL is broken by the time the card renders. A plugin whose
site does this claims `Match(u, CapImageCache)` (appended capability; no
interface method, no new RPC: it rides the existing `Match` capability int).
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

## Resume playback position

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

## Item media duration

- `items.duration_sec` (schemaV37) is a media item's runtime in seconds, NULL
  when unknown. `pluginapi.Item.DurationSec` carries it across the gRPC plugin
  boundary; `store.Item.DurationSec` and `poller.ingest` pass it through.
- It is part of the upsert snapshot, so re-polling refreshes it on an existing
  row (`UpdateItemSnapshot`). Cards show it as a bottom-right pill
  (`web.FormatDuration`); 0/unknown renders nothing.

## Enclosure render kinds (core-owned players)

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
