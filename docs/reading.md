# Reading, sorting and retention

What the reader does with an item after it arrives: saving, sorting, auto-read, deletion and the stats page. `GLOSSARY.md` has the vocabulary: favorite, bookmark, reading list, read state.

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
- The sweep only flips `read`/`read_at`. Nothing is deleted, so it is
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
