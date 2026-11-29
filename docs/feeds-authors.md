# Feeds, authors, and views

How subscriptions, author pages, always-on rules, saved views and the two read scopes fit together. `GLOSSARY.md` has the vocabulary: feed, member feed, orphan feed, author, slice, scope, claim.

## Feed membership

A feed is a library row. Authors select feeds; the same feed can serve several authors, each with its own rules, views, auto-read and auto-delete windows.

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
  (`UnclaimedOnly`). That function is the pure form of `authorSliceClause`; the
  slice itself (member feeds plus views) is assembled by `loadAuthorSlice`, so
  background work never builds the two source kinds on its own. A collection
  scope uses `collectionScopeClause`, which applies each member author's rules
  and its aggregator claim subtraction, so a collection shows only what its
  member authors' own pages show. The fixed-shape generated collection queries
  (`ListItems*`, `Count*ByCollection`, `ListCategoriesForCollection`,
  `ListCollectionsWithCounts`) carry the same predicate; change them with it. `authorRulesVisibleSQL` is the per-author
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

`/collections` is allowed to show approximate unread/read numbers. The index
uses the same claim-backed optimization as `/authors`: one member-feed scan plus
a claim-only delta, not a full scope per view-bearing collection.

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
- `computeCollectionCounts` starts with `CountsByAuthor` (one grouped scan
  through `collection_authors`, with each member author's rules and aggregator
  subtraction). It adds `CountsByClaims`, the claiming member authors' items
  that are not already in the collection's member-feed union. The two sets are
  disjoint, so the sum is the collection's distinct counts.
- `CountsByScope` remains only as a fallback for a collection with an
  **aggregator** author that has a view. Aggregators do not claim, so those views
  are not in `item_claims`; those rare collections still use the full per-scope
  query. Collections without aggregator views never touch it.
- The member-feed branch is built by `collectionMemberFeedExistsSQL`, shared by
  `collectionScopeClause` and `CountsByClaims`, so the list and index counts
  cannot drift.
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
