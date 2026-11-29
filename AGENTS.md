# Agent guide

nanoflux is a self-hosted feed reader: Go, templ, htmx, SQLite. Read
[`GLOSSARY.md`](GLOSSARY.md) before using a domain word in code, comments, docs
or a commit message. It defines *author*, *feed*, *item*, *claim*, *scope* and
*slice*, which this file assumes.

This file holds rules and traps only. How a feature works belongs in `docs/`.

## Project Rules

- Commit messages must follow the Conventional Commits spec.
- When a change is the result of a plan then build, commit it. Do not leave a
  built plan uncommitted.
- Document all environment variables in `.env.example`.
- App links are internal by default, ↗ on every external link.
- mise is for development, make is for selfhosting an instance.
- Do not mention any external plugins in internal code, comments or docs.
- In tests and code examples, always use made-up usernames and handles for
  sites. Do not copy real account names or usage data into the repository.
- Prefer extending `pluginapi` over site-specific core changes. When a request
  concerns one site and the direct fix would add a special case to the core app,
  stop and extend `pluginapi` instead, then have the core call into a plugin.
  Core should not accumulate per-site edge cases.
- Do not run `make`, `podman` or `docker` without the user's approval. The
  container is likely the user's production deployment. Run the app locally
  instead, for example `go run cmd/server/main.go` on 8080; you may kill port
  8080 if necessary.
- We are pre v1, so breaking changes are allowed and expected when they make v1
  better.
- Keep this file to rules, invariants and pointers. When you explain how
  something works, or why, write it in `docs/` and link it here.
- Introduce a new domain word by adding it to `GLOSSARY.md`, not by reusing an
  overloaded one.

## Where to look

| Topic | Design doc | Code |
| --- | --- | --- |
| Fetching, polling, rate limits, pagination | [`docs/fetching.md`](docs/fetching.md) | `internal/poller`, `internal/feedparse` |
| Feeds, authors, scopes, filters, saved views | [`docs/feeds-authors.md`](docs/feeds-authors.md) | `internal/store`, `internal/httpapi` |
| Items, media, caching, dedup | [`docs/items.md`](docs/items.md) | `internal/store`, `internal/feedparse`, `internal/imagecache` |
| Plugins, host contract | [`docs/plugins-host.md`](docs/plugins-host.md) | `internal/plugin`, `pluginapi` |
| Writing a plugin | [`docs/writing-plugins.md`](docs/writing-plugins.md) | `plugins/`, `pluginapi` |
| Reading, sorting, retention, stats | [`docs/reading.md`](docs/reading.md) | `internal/store`, `internal/httpapi` |
| UI conventions, vendored components | [`docs/ui.md`](docs/ui.md), [`docs/vendored-web-components.md`](docs/vendored-web-components.md) | `internal/httpapi`, `internal/web` |
| Security | [`SECURITY.md`](SECURITY.md) | `internal/sanitize`, `internal/safedial`, `internal/httpapi` |

## Invariants

### Scopes, feeds and authors

- A feed is a library row. Authors select feeds through `author_feeds`. Never
  reintroduce `feeds.author_id`, an owner-author join, or "move the feed"
  semantics. Use `AddAuthor`, `RemoveAuthor`, `SetAuthors` or `SetAuthorFeeds`.
- **Two read scopes.** `visible_items` is the library: every author's
  member-feed slice plus items on feeds no author selected. `inbox_items` is the
  inbox: member-feed slices plus claiming authors' `item_claims`, with no orphan
  residual. `ItemFilter.InboxOnly` selects the inbox.
- The topbar unread badge, `/unread` and the JSON unread count read the inbox.
  `/search`, favorites, bookmarks, history, reading lists and `/feeds` read the
  library. Do not swap them.
- Item detail (`GetItem*`) and shared-item fetch read raw `items`, so an item
  blocked by a rule is still reachable by direct link.
- `visible_items` and `inbox_items` are both `SELECT i.*`. A migration that adds
  an `items` column must recreate both views in the same migration.
- `item_claims` is derived and rebuildable (`nanoflux claims rebuild`). It backs
  the `/authors` unread counts and the aggregator subtraction, so it must stay
  current. Rebuild after any bulk item change that bypasses the poller.
- An aggregator (`authors.is_aggregator`) claims nothing and hides items claimed
  by another author. A claiming author's slice is its member feeds plus its
  saved views, with its rules applied.
- `/authors` shows one unique inbox total in its header. Per-author rows are
  per-slice and may sum to a different number. Do not present the row sum as the
  global total.
- Deleting an author deletes only the feeds no other author selects, through
  `FeedStore.Delete`, so shared items are re-homed and cached media is purged.
  Never sweep pre-existing orphan feeds on an unrelated delete.
- `ListByAuthor` and `ListByAuthorWithUnread` return nothing for `authorID == 0`.
  Guard every new author-scoped query the same way.
- The rules and views of the author a page belongs to apply, not the rules of
  the author who owns the feed an item came from.
- Scope predicates go through the shared builders. `authorSliceClause` (fed by
  `loadAuthorSlice`) is the one composition of member feeds plus views;
  `authorScopeClauseWith` is its pure form for callers that already compiled
  the views. `collectionScopeClause`, `viewFilterClause` and
  `authorRulesVisibleSQL` complete the set. Do not hand-write a scope predicate.
- The `/authors` and `/collections` index counts are **TTL-only** caches. Do not
  add invalidation hooks; the accepted staleness is deliberate. Tests that
  mutate items and re-render those pages must expire the caches.
- The collections index counts are `CountsByAuthor` plus `CountsByClaims`. Keep
  `CountsByScope` only for a collection with an aggregator author that has a
  view; do not reintroduce a scope per ordinary view-bearing collection. The
  shared member-feed branch is `collectionMemberFeedExistsSQL`.
- A collection shows only what its member authors' own pages show. An aggregator
  member contributes its unclaimed items and hides items claimed by another
  author, so the collection scope subtracts claims per member author. That rule
  is implemented twice: in `collectionScopeClause` (the dynamic list, counts and
  filters) and in the fixed-shape generated queries (`ListItems*`,
  `Count*ByCollection`, `ListCategoriesForCollection`,
  `ListCollectionsWithCounts`). Change both together;
  `TestCollectionAggregatorHidesClaimedItems` exercises both paths.

### Tags and filters

- One rule shape: `store.FilterRule{kind, action, combine, values}`.
  `store.FilterGroups` is the only conversion to query groups; transient
  filters, author rules and the preview all use it.
- Actions are `show` and `hide` internally. Only the author card labels them
  allow and block.
- Every tag is canonicalized through `internal/tagnorm` at ingest, at the
  storage chokepoint and at every SQL bind point. Never compare an unnormalized
  tag; `visible_items` compares `author_filter_values` to `item_categories` by
  exact `=`.
- Time rules are resolved in the user's timezone at query time. Author settings
  never persist them (`listFilters.rules()` skips them).
- A saved view needs at least one filter row, always matches all feeds, and
  belongs to exactly one author. An unfiltered view would pull every item into
  that author.
- The ingest filter-rule system was removed. Do not add a per-feed rule table;
  extend the filter system instead.
- Write path: any filter combination that uses tags, groups, negatives, time or
  momentum takes the hand-written `listPageTagged` path, and mark-all must go
  through `unreadFilteredQuery` so it marks exactly the filtered rows.

### Polling and fetching

- `ListFeedsDue` treats `next_poll_at` as authoritative on its own, independently
  of `poll_interval_sec`. Never recombine them with `AND`.
- The poll floor is applied at due time (`applyPollFloor`). Never rewrite
  `poll_interval_sec` to enforce it: lowering `NF_POLL_MIN_INTERVAL` must take
  effect for existing feeds.
- The poller and the plugin host share **one** `plugin.Cooldown`. Do not give
  `plugin.Setup` or `poller.New` their own instance.
- Per-host spacing is poller-only and must not pace plugin `Host.Do` calls. The
  learned rate-limit window paces both.
- A collection's "refresh all" is a queue: mark each eligible feed due, then
  `poller.Wake()`. Never fetch synchronously inside the request.
- A scheduled `next_poll_at` (`next_poll_scheduled`) is not a rate limit.
  `Cooling()` and the refresh guard must not badge it as one, and a manual
  refresh may override it.
- Manual refresh and "load older items" are explicit user actions and are
  exempt from the floor. A rate-limit window still blocks a refresh.
- The adaptive floor is `max(900, feedFloorSec)`. Never hardcode 900 again.
- A failed feed is not behind. The admin health card counts it as failing, or
  cooling when it was rate-limited, and excludes it from the backlog.
- Fetch failures reach the user through `feedPreviewError` or
  `feedparse.ClassifyFailureText`, never as `err.Error()`.

### Items and media

- Stored image URLs die. Every row thumbnail keeps `data-hide-on-error` and the
  `thumb-broken` fallback. Do not assume `ImageURL`, `ThumbURL` or a cache key
  still loads.
- `ImageURL` alone never produces a `type:image` tag. It is often a video poster
  or a link-preview thumbnail.
- Item bodies are written only through `ItemStore.Upsert` or `SetContent`, which
  sanitize. Never add a write path that stores a body directly.
- Items deduplicate on `(feed_id, dedup_key)`. `dedup_key` is the plugin's
  `Identity` when set, else its `GUID`. A plugin whose `GUID` changes shape sets
  `Identity` from the site's immutable id.
- Cross-feed identity is the plugin's `SharedKey`, stored as `cross_key`.
  `Upsert` resolves `(user_id, cross_key)` first and adds a membership instead of
  a second row. Never adopt a key by `(feed_id, dedup_key)`: that retargets a
  stale duplicate, violates `idx_items_cross` and rolls back the whole page.
- Duplicate merging is conservative. Do not widen it beyond same feed, same
  link and same published time without a plugin-supplied identity.
- A card shows **one** source line: view author, then decoration attribution,
  then author, then feed. Alternate feeds belong in item details only.
- Attribution (poster and sub) comes from the plugin's `Decoration`, resolved
  against the user's subscribed feeds by URL-policy token. Never resolve it from
  `item_feeds` membership.
- A plugin declares an enclosure's kind; the core renders it. Do not let a
  plugin ship a player or its own assets.
- Playback progress is keyed by media identity, not item id. `item_id` is
  informational and deliberately not a foreign key.
- A media item's duration comes from `items.duration_sec`, part of the upsert
  snapshot. 0 or unknown renders nothing.

### Plugins

- Site-specific behavior belongs in a plugin. Add a `pluginapi.Capability`
  (URL-matched when it is keyed to a URL) or a `Meta`-advertised optional
  interface, then call the registry at one chokepoint. Do not add a per-site
  branch to the core.
- `Match` must honour the capability it is asked about. Return false for
  anything the plugin does not claim.
- Gate an optional interface on a plugin-reported `Meta` flag or a genuine
  implementation, never on a bare type assertion: the gRPC client satisfies
  every optional interface.
- A capability that runs per render or matches a URL must be pure and cheap. No
  network I/O.
- Feed ownership (`feeds.plugin_name`) is derived by `ReconcileFeeds` at startup
  and never locked. A missing plugin falls back to the generic parser; it never
  parks the feed.
- A plugin need not claim `CapFetch` to own URL-matched capabilities. Its feeds
  are read by the generic parser and `plugin_name` stays empty.
- Plugin docs are matched on `CapDocs`, not on feed ownership, and must not do
  network I/O.
- Plugin settings are pushed on setup and after an admin save. `Match` receives
  no host, so a configurable host must be cached in `Configure`.
- A secret plugin setting is a token field: `type="text"` with the password
  manager ignore attributes, never `type="password"`.
- An enclosure kind declared by a plugin and the kind in `feedparse` are
  duplicated constant sets. Keep them in sync.

### UI

- htmx error fragments render because of the global `htmx:beforeSwap` listener
  in `app.js`. Do not remove or narrow it; every fragment handler relies on it.
- No inline JavaScript: no `on*` attributes and no `hx-on`. Wire behavior with
  `data-*` hooks in `app.js`.
- Destructive controls are `type="button"` with `data-post-action` plus
  `data-confirm` (the in-app dialog). Never a submit button, never `confirm()`.
- htmx actions inside a panel carry `hx-params="none"`, so they do not submit the
  panel form.
- Use the uncontrolled shadcn props (`DefaultValue`, `DefaultValues`,
  `DefaultChecked`). Field-level htmx attributes go on the wrapper through
  `comboFieldAttrs`, never on the text input.
- Generated UI output is committed. Run `mise run gen` and `mise run ui:gen`
  after changing components.
- App links are internal. An external link carries ↗.

### Security

Full detail is in [`SECURITY.md`](SECURITY.md#implementation-invariants).

- There is no admin env var and no default account. Signup is closed unless the
  install is empty or an admin enabled it. The first signup becomes admin.
- Usernames are canonical lowercase through `tagnorm.Username`.
- Every item body write goes through the ingest sanitizer.
- Never construct a bare `http.Client` for a user-supplied URL. Use
  `safedial.Client`.
- Every authenticated plain POST form needs `@csrfField()`. htmx is covered by
  the header.
- CSP disallows inline script. Do not add `unsafe-inline` or `unsafe-eval`, and
  keep `frame-ancestors 'none'` and `object-src 'none'`.
- Trust `imageutil.Sniff`, never the upstream `Content-Type`.
- Sessions are stored hashed. Never store, log or render the raw token.

## Before you commit

- `mise run gen` after templ or component changes; commit the generated files.
- `go build ./...` and `go test ./...` for a code change.
- No em dashes in prose. Use a comma, a colon, or rewrite the sentence.
- A change that moves behavior into a plugin updates `docs/plugins-host.md` or
  the plugin's own docs, not this file.
