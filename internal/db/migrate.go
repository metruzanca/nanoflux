package db

import (
	"database/sql"
	"fmt"
)

type migration struct {
	version int
	sql     string
}

var migrations = []migration{
	{1, schemaV1},
	{2, schemaV2},
	{3, schemaV3},
	{4, schemaV4},
	{5, schemaV5},
	{6, schemaV6},
	{7, schemaV7},
	{8, schemaV8},
	{9, schemaV9},
	{10, schemaV10},
	{11, schemaV11},
	{12, schemaV12},
	{13, schemaV13},
	{14, schemaV14},
	{15, schemaV15},
	{16, schemaV16},
	{17, schemaV17},
	{18, schemaV18},
	{19, schemaV19},
	{20, schemaV20},
	{21, schemaV21},
	{22, schemaV22},
	{23, schemaV23},
	{24, schemaV24},
	{25, schemaV25},
	{26, schemaV26},
	{27, schemaV27},
	{28, schemaV28},
	{29, schemaV29},
	{30, schemaV30},
	{31, schemaV31},
	{32, schemaV32},
	{33, schemaV33},
	{34, schemaV34},
	{35, schemaV35},
	{36, schemaV36},
	{37, schemaV37},
	{38, schemaV38},
	{39, schemaV39},
	{40, schemaV40},
	{41, schemaV41},
	{42, schemaV42},
	{43, schemaV43},
	{44, schemaV44},
	{45, schemaV45},
	{46, schemaV46},
	{47, schemaV47},
	{48, schemaV48},
	{49, schemaV49},
	{50, schemaV50},
	{51, schemaV51},
	{52, schemaV52},
	{53, schemaV53},
	{54, schemaV54},
	{55, schemaV55},
	{56, schemaV56},
	{57, schemaV57},
	{58, schemaV58},
	{59, schemaV59},
	{60, schemaV60},
	{61, schemaV61},
	{62, schemaV62},
	{63, schemaV63},
	{64, schemaV64},
	{65, schemaV65},
	{66, schemaV66},
	{67, schemaV67},
	{68, schemaV68},
	{69, schemaV69},
	{70, schemaV70},
	{71, schemaV71},
	{72, schemaV72},
}

// schemaV10 adds full-text search over item titles and summaries. items_fts is
// an external-content FTS5 table kept in sync by triggers; read/favorite
// toggles do not touch it because the update trigger only fires when the
// title or summary actually changes.
const schemaV10 = `
CREATE VIRTUAL TABLE items_fts USING fts5(title, summary, content='items', content_rowid='id');
CREATE TRIGGER items_ai AFTER INSERT ON items BEGIN
  INSERT INTO items_fts(rowid, title, summary) VALUES (new.id, new.title, new.summary);
END;
CREATE TRIGGER items_ad AFTER DELETE ON items BEGIN
  INSERT INTO items_fts(items_fts, rowid, title, summary) VALUES ('delete', old.id, old.title, old.summary);
END;
CREATE TRIGGER items_au AFTER UPDATE ON items
WHEN old.title IS NOT new.title OR old.summary IS NOT new.summary
BEGIN
  INSERT INTO items_fts(items_fts, rowid, title, summary) VALUES ('delete', old.id, old.title, old.summary);
  INSERT INTO items_fts(rowid, title, summary) VALUES (new.id, new.title, new.summary);
END;
INSERT INTO items_fts(rowid, title, summary) SELECT id, title, summary FROM items;
`

// schemaV11 stores feed enclosures (podcasts, media) per item.
const schemaV11 = `
CREATE TABLE item_enclosures (
    id        INTEGER PRIMARY KEY,
    item_id   INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    url       TEXT NOT NULL,
    title     TEXT NOT NULL DEFAULT '',
    mime_type TEXT,
    size      INTEGER NOT NULL DEFAULT 0,
    sort      INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_enclosures_item ON item_enclosures(item_id);
`

// schemaV12 adds per-user filtering rules applied at ingest time. feed_id NULL
// means the rule applies to every feed.
const schemaV12 = `
CREATE TABLE filters (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    feed_id    INTEGER REFERENCES feeds(id) ON DELETE CASCADE,
    action     TEXT NOT NULL,
    field      TEXT NOT NULL,
    pattern    TEXT NOT NULL,
    is_regex   INTEGER NOT NULL DEFAULT 0,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_filters_user ON filters(user_id);
CREATE INDEX idx_filters_feed ON filters(feed_id);
`

// schemaV13 adds public share links for individual items. Each share carries a
// random, unguessable token; tokens are never enumerated.
const schemaV13 = `
CREATE TABLE shared_items (
    id         INTEGER PRIMARY KEY,
    item_id    INTEGER NOT NULL UNIQUE REFERENCES items(id) ON DELETE CASCADE,
    token      TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
`

const schemaV9 = `
ALTER TABLE users ADD COLUMN theme TEXT NOT NULL DEFAULT 'dark';
`

// schemaV14 lets users override the app's accent color with a #rrggbb hex
// value. The default matches --accent in internal/web/static/app.css.
const schemaV14 = `
ALTER TABLE users ADD COLUMN accent_color TEXT NOT NULL DEFAULT '#5b8cff';
`

// schemaV15 marks auto-generated per-website collections so they can be
// rendered distinctly and never deleted by the user. Auto collections are
// created lazily when a feed whose hostname maps to their name is added.
const schemaV15 = `
ALTER TABLE collections ADD COLUMN is_auto INTEGER NOT NULL DEFAULT 0;
`

// schemaV16 flags admin users. The bootstrap account is marked admin by the
// server at creation; existing installs grant admin via `nanoflux user
// set-admin <username> true` (no automatic promotion here).
const schemaV16 = `
ALTER TABLE users ADD COLUMN is_admin INTEGER NOT NULL DEFAULT 0;
`

// schemaV17 adds a global key/value settings table (signup is seeded closed;
// a fresh install opens it only through the no-users bootstrap window, where
// the first account becomes admin and closes it again) and a per-user flag for
// dismissing the admin signup banner.
const schemaV17 = `
CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);
INSERT INTO settings(key, value) VALUES ('allow_signup', '0');
ALTER TABLE users ADD COLUMN signup_banner_dismissed INTEGER NOT NULL DEFAULT 0;
`

// schemaV18 records the last poll failure on each feed so owners can see when
// a feed is broken. NULL/empty means the last poll succeeded.
const schemaV18 = `
ALTER TABLE feeds ADD COLUMN last_error TEXT;
`

// schemaV20 tightens the author/feed relationship: every feed belongs to an
// author. Authorless feeds (from before the rule) are first given an author
// named after the feed (falling back to its home url, then its feed url), then
// feeds is rebuilt with author_id NOT NULL. Feeds whose title collides with an
// existing author of the same user may attach to that author — acceptable for
// a one-time backfill. The rebuild also carries forward next_page_url, the
// "load older items" pagination cursor for feeds that expose paged history.
const schemaV20 = `
INSERT INTO authors (user_id, name, url, avatar_url, description, created_at)
SELECT f.user_id,
       COALESCE(NULLIF(f.title, ''), NULLIF(f.home_url, ''), f.feed_url),
       f.home_url, NULL, NULL, datetime('now')
FROM feeds f
WHERE f.author_id IS NULL;

UPDATE feeds
SET author_id = (
    SELECT a.id FROM authors a
    WHERE a.user_id = feeds.user_id
      AND a.name = COALESCE(NULLIF(feeds.title, ''), NULLIF(feeds.home_url, ''), feeds.feed_url)
    LIMIT 1
)
WHERE author_id IS NULL;

CREATE TABLE feeds_v3 (
    id                INTEGER PRIMARY KEY,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id         INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    title             TEXT NOT NULL,
    feed_url          TEXT NOT NULL,
    home_url          TEXT,
    description       TEXT,
    etag              TEXT,
    last_modified     TEXT,
    last_polled_at    TEXT,
    last_error        TEXT,
    next_page_url     TEXT NOT NULL DEFAULT '',
    poll_interval_sec INTEGER NOT NULL DEFAULT 900,
    enabled           INTEGER NOT NULL DEFAULT 1,
    created_at        TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT INTO feeds_v3 (id, user_id, author_id, title, feed_url, home_url, description,
                      etag, last_modified, last_polled_at, last_error, next_page_url, poll_interval_sec, enabled, created_at)
SELECT id, user_id, author_id, title, feed_url, home_url, description,
       etag, last_modified, last_polled_at, last_error, '', poll_interval_sec, enabled, created_at
FROM feeds;

DROP TABLE feeds;

ALTER TABLE feeds_v3 RENAME TO feeds;

CREATE INDEX idx_feeds_user ON feeds(user_id);
CREATE INDEX idx_feeds_author ON feeds(author_id);
`

// schemaV22 adds user-defined lists of items. Favorites remains the special
// list (items.favorite); lists are curated sets of posts users can also share
// publicly. share_token is NULL until the list is shared. users gains a
// favorites share token so the special list can be shared the same way.
const schemaV22 = `
CREATE TABLE lists (
    id          INTEGER PRIMARY KEY,
    user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    share_token TEXT UNIQUE,
    created_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_lists_user ON lists(user_id);

CREATE TABLE list_items (
    list_id    INTEGER NOT NULL REFERENCES lists(id) ON DELETE CASCADE,
    item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (list_id, item_id)
);
CREATE INDEX idx_list_items_item ON list_items(item_id);

ALTER TABLE users ADD COLUMN favorites_share_token TEXT;
CREATE UNIQUE INDEX idx_users_favorites_share_token ON users(favorites_share_token);
`

// schemaV21 caches author avatars in object storage. avatar_url stays the
// source of truth for the remote image; avatar_key points at the cached bytes
// (fetched and overwritten in place on refetch), last_fetched_at records when
// they were cached.
const schemaV21 = `
ALTER TABLE authors ADD COLUMN avatar_key TEXT;
ALTER TABLE authors ADD COLUMN last_fetched_at TEXT;
`

// schemaV19 stores per-user "url pattern -> feed url" mappings used to
// pre-fill the add-feed form. Patterns are Go regexes with named groups; the
// template references captures with {name}. Only consulted when adding feeds;
// existing feeds keep the feed url they were created with.
const schemaV19 = `
CREATE TABLE url_mappings (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    pattern    TEXT NOT NULL,
    template   TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(user_id, pattern)
);
CREATE INDEX idx_url_mappings_user ON url_mappings(user_id);
`

// schemaV25 adds adaptive polling and stale-feed detection. poll_interval_auto
// lets a feed's interval be derived from its posting cadence (default on for
// new feeds; feeds with a custom interval keep manual control). last_item_at
// records the feed's newest item time so the UI can warn when a feed has gone
// quiet and the poller can back a stale feed off to once a day.
const schemaV25 = `
ALTER TABLE feeds ADD COLUMN poll_interval_auto INTEGER NOT NULL DEFAULT 1;
ALTER TABLE feeds ADD COLUMN last_item_at TEXT;
UPDATE feeds SET last_item_at = (
    SELECT MAX(COALESCE(published_at, fetched_at)) FROM items WHERE items.feed_id = feeds.id
);
UPDATE feeds SET poll_interval_auto = 0 WHERE poll_interval_sec <> 900;
`

const schemaV8 = `
ALTER TABLE users ADD COLUMN timezone TEXT;
`

const schemaV7 = `
ALTER TABLE items ADD COLUMN read_at TEXT;
`

const schemaV6 = `
ALTER TABLE items ADD COLUMN favorite INTEGER NOT NULL DEFAULT 0;
`

const schemaV5 = `
ALTER TABLE users ADD COLUMN avatar_key TEXT;
ALTER TABLE source_icons ADD COLUMN icon_key TEXT;
`

const schemaV4 = `
ALTER TABLE users ADD COLUMN avatar_data BLOB;
ALTER TABLE users ADD COLUMN avatar_content_type TEXT;
`

const schemaV3 = `
ALTER TABLE users ADD COLUMN avatar_url TEXT;

CREATE TABLE source_icons (
    id              INTEGER PRIMARY KEY,
    user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    domain          TEXT NOT NULL,
    icon_url        TEXT NOT NULL,
    content_type    TEXT,
    icon_data       BLOB,
    last_fetched_at TEXT,
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(user_id, domain)
);
CREATE INDEX idx_source_icons_user ON source_icons(user_id);
`

const schemaV2 = `
CREATE TABLE feeds_v2 (
    id                INTEGER PRIMARY KEY,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id         INTEGER REFERENCES authors(id) ON DELETE CASCADE,
    title             TEXT NOT NULL,
    feed_url          TEXT NOT NULL,
    home_url          TEXT,
    description       TEXT,
    etag              TEXT,
    last_modified     TEXT,
    last_polled_at    TEXT,
    poll_interval_sec INTEGER NOT NULL DEFAULT 900,
    enabled           INTEGER NOT NULL DEFAULT 1,
    created_at        TEXT NOT NULL DEFAULT (datetime('now'))
);

INSERT INTO feeds_v2 (id, user_id, author_id, title, feed_url, home_url, description,
                      etag, last_modified, last_polled_at, poll_interval_sec, enabled, created_at)
SELECT id, user_id, author_id, title, feed_url, home_url, description,
       etag, last_modified, last_polled_at, poll_interval_sec, enabled, created_at
FROM feeds;

DROP TABLE feeds;

ALTER TABLE feeds_v2 RENAME TO feeds;

CREATE INDEX idx_feeds_user ON feeds(user_id);
CREATE INDEX idx_feeds_author ON feeds(author_id);
`

const schemaV1 = `
CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at    TEXT NOT NULL DEFAULT (datetime('now'))
);

CREATE TABLE sessions (
    id         INTEGER PRIMARY KEY,
    token      TEXT NOT NULL UNIQUE,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions(user_id);
CREATE INDEX idx_sessions_token ON sessions(token);

CREATE TABLE authors (
    id          INTEGER PRIMARY KEY,
    user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    url         TEXT,
    avatar_url  TEXT,
    description TEXT,
    created_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_authors_user ON authors(user_id);

CREATE TABLE feeds (
    id                INTEGER PRIMARY KEY,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id         INTEGER NOT NULL REFERENCES authors(id) ON DELETE RESTRICT,
    title             TEXT NOT NULL,
    feed_url          TEXT NOT NULL,
    home_url          TEXT,
    description       TEXT,
    etag              TEXT,
    last_modified     TEXT,
    last_polled_at    TEXT,
    poll_interval_sec INTEGER NOT NULL DEFAULT 900,
    enabled           INTEGER NOT NULL DEFAULT 1,
    created_at        TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_feeds_user ON feeds(user_id);
CREATE INDEX idx_feeds_author ON feeds(author_id);

CREATE TABLE items (
    id           INTEGER PRIMARY KEY,
    feed_id      INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    guid         TEXT NOT NULL,
    title        TEXT NOT NULL DEFAULT '',
    link         TEXT NOT NULL DEFAULT '',
    summary      TEXT NOT NULL DEFAULT '',
    image_url    TEXT,
    published_at TEXT,
    fetched_at   TEXT NOT NULL DEFAULT (datetime('now')),
    read         INTEGER NOT NULL DEFAULT 0,
    UNIQUE(feed_id, guid)
);
CREATE INDEX idx_items_feed ON items(feed_id);
CREATE INDEX idx_items_fetched ON items(feed_id, fetched_at);

CREATE TABLE collections (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_collections_user ON collections(user_id);

CREATE TABLE collection_feeds (
    collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
    feed_id       INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    PRIMARY KEY (collection_id, feed_id)
);
`

// schemaV23 backfills a thumbnail for items that carried their image only as
// an enclosure (no media:thumbnail). Rendering now treats image enclosures as
// the item's image, so existing rows gain an image_url from their first
// image/* enclosure.
const schemaV23 = `
UPDATE items
SET image_url = (
    SELECT e.url
    FROM item_enclosures e
    WHERE e.item_id = items.id
      AND e.mime_type LIKE 'image/%'
    ORDER BY e.sort LIMIT 1
)
WHERE image_url IS NULL OR image_url = '';
`

// schemaV24 marks feeds built by scraping a page (kind 'scrape') and stores
// their CSS-selector config. Regular RSS/Atom feeds stay kind 'feed'.
const schemaV24 = `
ALTER TABLE feeds ADD COLUMN kind TEXT NOT NULL DEFAULT 'feed';
ALTER TABLE feeds ADD COLUMN scrape_config TEXT;
`

// schemaV26 adds plain external bookmarks attached to an author (e.g. a Twitch
// or Discord page). Unlike feeds they are never polled and hold no items.
const schemaV26 = `
CREATE TABLE author_links (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    label      TEXT,
    url        TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_author_links_author ON author_links(author_id);
`

// schemaV27 stores the user's home-screen configuration as JSON: an ordered
// list of pinned sections (currently collections), each with an item limit.
// The column is a raw string; the HTTP layer parses it (like scrape_config).
const schemaV27 = `
ALTER TABLE users ADD COLUMN home_config TEXT;
`

// schemaV28 drops the author's plain url column. An author is now identified by
// their name and carries only feeds and external links; nothing else referenced
// the column.
const schemaV28 = `
ALTER TABLE authors DROP COLUMN url;
`

// schemaV29 adds feeds.next_poll_at: a "do not poll before this time" deadline
// set when a host rate-limits a feed, so the poller backs off for the duration
// the host asked for instead of hammering it on the normal interval. NULL means
// no backoff is in effect.
const schemaV29 = `
ALTER TABLE feeds ADD COLUMN next_poll_at TEXT;
`

// schemaV30 drops the CSS-selector scraper's columns from feeds. Scrape feeds
// are gone: site-specific integrations are plugins now (see internal/plugin), and
// routing is by URL shape, so a feed no longer needs a kind or a selector config.
const schemaV30 = `
DELETE FROM feeds WHERE kind = 'scrape';
ALTER TABLE feeds DROP COLUMN kind;
ALTER TABLE feeds DROP COLUMN scrape_config;
`

// schemaV31 records which plugin owns a feed (plugin_name) and why a feed was
// disabled (disabled_reason). When a feed's plugin is not loaded at startup the
// feed is auto-disabled with a reason, and auto-re-enabled when the plugin
// returns, so an uninstalled integration parks its feeds instead of retrying a
// URL nothing can fetch.
const schemaV31 = `
ALTER TABLE feeds ADD COLUMN plugin_name TEXT NOT NULL DEFAULT '';
ALTER TABLE feeds ADD COLUMN disabled_reason TEXT;
`

// schemaV32 adds users.auto_read_after_days: a per-user retention preference.
// Unread items older than this many days (by COALESCE(published_at,
// fetched_at)) are automatically marked read on a daily sweep. 0 disables it;
// the default keeps existing users opted in at 30 days.
const schemaV32 = `
ALTER TABLE users ADD COLUMN auto_read_after_days INTEGER NOT NULL DEFAULT 30;
`

// schemaV33 stores per-scope display preferences so list/grid follows the
// account rather than the browser. scope is a stable page key ("/unread",
// "/feeds/3", "/authors/1", "/collections/2", "/lists/4", "/read",
// "/favorites"); mode is "list" or "grid".
const schemaV33 = `
CREATE TABLE user_view_prefs (
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope      TEXT NOT NULL,
    mode       TEXT NOT NULL DEFAULT 'list',
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (user_id, scope)
);
`

// schemaV34 marks the per-user hidden feed that holds saved pages (arbitrary
// URLs, not feed entries). A system feed and its system author never appear in
// feeds/authors listings, OPML, discovery or plugin reconciliation; their items
// surface only in lists, favorites and search.
const schemaV34 = `
ALTER TABLE authors ADD COLUMN is_system INTEGER NOT NULL DEFAULT 0;
ALTER TABLE feeds ADD COLUMN is_system INTEGER NOT NULL DEFAULT 0;
CREATE UNIQUE INDEX idx_authors_system ON authors(user_id) WHERE is_system = 1;
CREATE UNIQUE INDEX idx_feeds_system ON feeds(user_id) WHERE is_system = 1;
`

// schemaV35 adds items.dedup_key: the stable per-feed identity an item is
// deduplicated on, distinct from the display GUID. A plugin may regenerate its
// GUID (e.g. a post URL becoming "scheme:<id>") for the same entry; keying on a
// durable Identity prevents that from storing the entry twice. Existing rows
// default to their GUID, which is today's identity, so behavior is unchanged
// for feeds whose plugin does not set one. A unique index enforces it.
const schemaV35 = `
ALTER TABLE items ADD COLUMN dedup_key TEXT NOT NULL DEFAULT '';
UPDATE items SET dedup_key = guid;
CREATE UNIQUE INDEX idx_items_dedup ON items(feed_id, dedup_key);
`

// schemaV36 adds items.categories: the feed-provided categories an item was
// published under, newline-joined (e.g. a section "r/golang" and author
// "u/someuser"). They are matched by an ingest filter rule's "category" field,
// so context a feed already carries (which section, whose post) becomes
// filterable without any site-specific code. Denormalized because categories
// are only read at ingest time.
const schemaV36 = `
ALTER TABLE items ADD COLUMN categories TEXT NOT NULL DEFAULT '';
`

// schemaV37 adds items.duration_sec: a media item's runtime in seconds (for
// example, a video's length), denormalized so a card can show it without a
// view-time lookup. NULL means unknown; a plugin that knows the runtime fills
// it in when it fetches the item.
const schemaV37 = `
ALTER TABLE items ADD COLUMN duration_sec INTEGER;
`

// schemaV38 makes an item a member of one or more feeds, so the same post seen
// through two subscriptions is one row with shared read/favorite/list/share
// state instead of two.
//
// items.user_id denormalizes the owning user (items.feed_id stays the owner /
// display feed). items.cross_key holds the per-user cross-feed identity
// ("site:type_<id>", empty when the item cannot be cross-deduped). item_feeds
// is the membership set. cross_key is deliberately NOT backfilled here: pre-
// existing duplicates would violate the unique index, so it is derived and
// merged at startup by ItemStore.MergeCrossFeedDuplicates, which then creates
// the partial unique index.
const schemaV38 = `
ALTER TABLE items ADD COLUMN user_id INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN cross_key TEXT NOT NULL DEFAULT '';
UPDATE items SET user_id = (SELECT f.user_id FROM feeds f WHERE f.id = items.feed_id);
CREATE TABLE item_feeds (
    item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    feed_id    INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (item_id, feed_id)
);
CREATE INDEX idx_item_feeds_feed ON item_feeds(feed_id);
INSERT INTO item_feeds(item_id, feed_id) SELECT id, feed_id FROM items;
`

// schemaV39 drops url_mappings. Per-user "url pattern -> feed url" transforms
// are gone: site-specific fetching is handled by plugins, which match URLs in
// code rather than by a user-authored pattern. schemaV19 still creates the
// table so an already-migrated database and a fresh one converge.
const schemaV39 = `
DROP TABLE IF EXISTS url_mappings;
`

// schemaV40 renames the "hide" ingest-filter action to "delete", matching what
// it now does: retroactively remove matching items rather than skip them at
// ingest. action is free text, so only existing rows need rewriting.
const schemaV40 = `
UPDATE filters SET action = 'delete' WHERE action = 'hide';
`

// schemaV42 introduces bookmarks as a native list (mirroring favorites) and a
// per-feed manual ranking lever for the magic sort.
//
// items.bookmark is the boolean membership of the special bookmarks list, like
// items.favorite. Deliberately NOT backfilled from favorite: the two now mean
// different things (save-for-later vs. taste signal), so existing favorites stay
// only in favorites and bookmarks starts empty. users.bookmarks_share_token is
// the public share link for the special bookmarks list, mirroring
// users.favorites_share_token.
//
// feeds.rank is the user's manual raise/lower for a feed in the magic sort:
// -1 lowered, 0 neutral, +1 raised.
const schemaV42 = `
ALTER TABLE items ADD COLUMN bookmark INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN bookmarks_share_token TEXT;
CREATE UNIQUE INDEX idx_users_bookmarks_share_token ON users(bookmarks_share_token);
ALTER TABLE feeds ADD COLUMN rank INTEGER NOT NULL DEFAULT 0;
`

// schemaV41 adds items.content: a plugin-enriched body kept separate from
// items.summary. summary is the feed's own snapshot and is refreshed on every
// poll, so an enriched body (full text, a translation, a transcript) stored
// there would be clobbered by the next poll; content is written once by a
// plugin's Enricher and left alone. Empty means "no enrichment; render summary".
const schemaV41 = `
ALTER TABLE items ADD COLUMN content TEXT NOT NULL DEFAULT '';
`

// schemaV43 adds the appearance preferences shown in the settings "appearance"
// card. hide_unread_counts hides the numeric unread/authors badges in the top
// navigation; hide_unread_nav moves the "unread" nav item into the user menu.
// grid_max_columns is the maximum column count for grid-mode item lists (2..6).
const schemaV43 = `
ALTER TABLE users ADD COLUMN hide_unread_counts INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN hide_unread_nav INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN grid_max_columns INTEGER NOT NULL DEFAULT 2;
`

// schemaV44 marks ephemeral demo accounts and their absolute expiry. An
// ephemeral user is a throwaway clone of the demo seed account (NF_DEMO_USER)
// created for a public visitor: it is not an admin, has no usable password, and
// when expires_at passes the session is rejected and a sweeper deletes the
// account and its data. A zero/NULL expires_at on an ephemeral row is treated as
// already expired. The partial index keeps the expiry sweep cheap.
const schemaV44 = `
ALTER TABLE users ADD COLUMN is_ephemeral INTEGER NOT NULL DEFAULT 0;
ALTER TABLE users ADD COLUMN expires_at TEXT;
CREATE INDEX idx_users_ephemeral ON users(expires_at) WHERE is_ephemeral = 1;
`

// schemaV45 adds host-side image caching for feeds whose plugin serves images
// with short-lived signed URLs. feeds.cache_images is the per-feed user
// opt-in; a plugin that claims CapImageCache forces it on for its feeds.
// items.image_cache_key and item_enclosures.cache_key record the object-storage
// key of the cached bytes, so a view can render the local copy instead of the
// (possibly expired) remote URL. The remote URL is kept on the row as a fallback
// when the cache has been purged.
const schemaV45 = `
ALTER TABLE feeds ADD COLUMN cache_images INTEGER NOT NULL DEFAULT 0;
ALTER TABLE items ADD COLUMN image_cache_key TEXT;
ALTER TABLE item_enclosures ADD COLUMN cache_key TEXT NOT NULL DEFAULT '';
`

// schemaV46 adds a declared render kind (and optional poster/title) to an
// item's media attachments, so a plugin can say how an enclosure should render
// (e.g. "hls") instead of the host inferring it from the MIME type/extension.
const schemaV46 = `
ALTER TABLE item_enclosures ADD COLUMN kind TEXT NOT NULL DEFAULT '';
ALTER TABLE item_enclosures ADD COLUMN poster TEXT NOT NULL DEFAULT '';
`

// schemaV47 adds a per-feed filter mode. 'block' (the default) applies each
// matching rule's action as before; 'allow' turns the rule set into an allow
// list, keeping only items that match at least one rule (and dropping the rest
// at ingest).
const schemaV47 = `
ALTER TABLE feeds ADD COLUMN filter_mode TEXT NOT NULL DEFAULT 'block';
`

// schemaV48 normalizes item categories/tags into their own table so a list can
// be filtered by tag with an exact, indexed match (the denormalized
// items.categories is a newline-joined string with no server-side split). The
// rows are written by ItemStore.Upsert; a one-time Go backfill populates them
// for items stored before this migration, since SQLite cannot split the column.
const schemaV48 = `
CREATE TABLE item_categories (
    item_id  INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    category TEXT    NOT NULL,
    PRIMARY KEY (item_id, category)
);
CREATE INDEX idx_item_categories_category ON item_categories(category);
`

// schemaV49 adds a per-feed "discovery mode": hide posts authored by someone the
// user already follows through another feed. The feature was reverted; schemaV52
// drops the column. The migration is retained so the append-only history stays
// valid (a fresh database adds the column here so V52 has something to drop).
const schemaV49 = `
ALTER TABLE feeds ADD COLUMN hide_followed_authors INTEGER NOT NULL DEFAULT 0;
`

// schemaV50 records the byte size of cached item media alongside its storage
// key, so a feed's or author's storage use can be summed from the database
// instead of walking the object store on every render. image_cache_size is the
// cached primary image; cache_size is a cached enclosure. Both are 0 when the
// blob is not cached (or was cached before this column existed; the
// `nanoflux storage backfill` command fills them from the store).
const schemaV50 = `
ALTER TABLE items ADD COLUMN image_cache_size INTEGER NOT NULL DEFAULT 0;
ALTER TABLE item_enclosures ADD COLUMN cache_size INTEGER NOT NULL DEFAULT 0;
`

// schemaV51 indexes items by owner. Every user-scoped read (unread/read counts,
// favorites, bookmarks, and the item list's user filter and time ordering) went
// through a full table scan: the only indexes on items were keyed on feed_id,
// but the hot paths filter on user_id. On a low-power host (a Raspberry Pi) that
// made a page render take seconds and ran on every request via the nav counts.
// The composite (user_id, read) serves both counts and the read/unread streams;
// the expression index matches the list's ORDER BY COALESCE(published_at,
// fetched_at) DESC so the sort is no longer needed. Favorite/bookmark are
// partial indexes so only the (few) flagged rows are indexed.
const schemaV51 = `
CREATE INDEX idx_items_user_read ON items(user_id, read);
CREATE INDEX idx_items_user_time ON items(user_id, COALESCE(published_at, fetched_at) DESC, id DESC);
CREATE INDEX idx_items_user_favorite ON items(user_id) WHERE favorite = 1;
CREATE INDEX idx_items_user_bookmark ON items(user_id) WHERE bookmark = 1;
`

// schemaV52 drops the per-feed discovery-mode column added by schemaV49. The
// feature (hide posts from followed authors) was reverted in favor of filter
// rules, so no code references the column.
const schemaV52 = `
ALTER TABLE feeds DROP COLUMN hide_followed_authors;
`

// schemaV53 removes the ingest filter-rule system (reverted for a clean
// reimplementation): the filters table and the per-feed filter_mode column.
// Categories (items.categories / item_categories) and the in-feed tag filter
// are unaffected.
const schemaV53 = `
DROP TABLE filters;
ALTER TABLE feeds DROP COLUMN filter_mode;
`

// schemaV54 marks a feed whose next_poll_at is a scheduled, clock-aligned fetch
// (derived from when the author usually posts) rather than a rate-limit backoff.
// The two share the "do not poll before" column so ListFeedsDue needs no change;
// the flag lets the UI (and the manual-refresh guard) tell a real backoff apart
// from a planned poll.
const schemaV54 = `
ALTER TABLE feeds ADD COLUMN next_poll_scheduled INTEGER NOT NULL DEFAULT 0;
`

// schemaV55 adds author-level always-on allow/block filters. Rules mirror the
// transient list filter rows (kind/action/combine/values). visible_items is the
// single read-side translation: it hides an item when any block rule of its
// owner author matches, or when any allow rule of that author does not match.
const schemaV55 = `
CREATE TABLE author_filter_rules (
    id         INTEGER PRIMARY KEY,
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    action     TEXT NOT NULL,
    kind       TEXT NOT NULL,
    combine    TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_author_filter_rules_author ON author_filter_rules(author_id, action);

CREATE TABLE author_filter_values (
    rule_id INTEGER NOT NULL REFERENCES author_filter_rules(id) ON DELETE CASCADE,
    value   TEXT NOT NULL,
    PRIMARY KEY (rule_id, value)
);

CREATE VIEW visible_items AS
SELECT i.*
FROM items i
JOIN feeds f ON f.id = i.feed_id
WHERE NOT EXISTS (
    SELECT 1 FROM author_filter_rules r
    WHERE r.author_id = f.author_id AND r.action = 'hide'
      AND (
        CASE r.kind
          WHEN 'tag' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
          END
          WHEN 'feed' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT mf.feed_id) FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
          END
          ELSE 0
        END
      )
)
AND NOT EXISTS (
    SELECT 1 FROM author_filter_rules r
    WHERE r.author_id = f.author_id AND r.action = 'show'
      AND NOT (
        CASE r.kind
          WHEN 'tag' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
          END
          WHEN 'feed' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT mf.feed_id) FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
          END
          ELSE 0
        END
      )
);
`

// schemaV56 adds per-user media playback positions. A row is keyed by the
// media identity, not the item, so the same video stored through two items (a
// feed item and a saved page) shares one position. item_id is informational and
// deliberately not a foreign key: deleting the item that carried the media must
// not lose a position that another item can still resume.
const schemaV56 = `
CREATE TABLE item_progress (
    user_id      INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    progress_key TEXT    NOT NULL,
    item_id      INTEGER NOT NULL DEFAULT 0,
    position_sec INTEGER NOT NULL,
    duration_sec INTEGER NOT NULL DEFAULT 0,
    updated_at   TEXT    NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (user_id, progress_key)
);
CREATE INDEX idx_item_progress_updated ON item_progress(user_id, updated_at);
`

// schemaV57 adds saved views: private, named filter recipes over the item
// lists. A view captures a base tab, a sort and a list of canonical filter
// params, plus the scope it was created from (all feeds, one author, or one
// collection). author_id is display grouping only; it does not limit the items.
const schemaV57 = `
CREATE TABLE saved_views (
    id                  INTEGER PRIMARY KEY,
    user_id             INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id           INTEGER REFERENCES authors(id) ON DELETE CASCADE,
    title               TEXT NOT NULL,
    base_view           TEXT NOT NULL DEFAULT 'unread',
    sort                TEXT NOT NULL DEFAULT 'newest',
    filters             TEXT NOT NULL DEFAULT '[]',
    scope_author_id     INTEGER REFERENCES authors(id) ON DELETE CASCADE,
    scope_collection_id INTEGER REFERENCES collections(id) ON DELETE CASCADE,
    created_at          TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_saved_views_user ON saved_views(user_id);
CREATE INDEX idx_saved_views_author ON saved_views(author_id);
`

// schemaV58 removes item full-text search. The feature was retired in favor of
// starting over later, so drop the FTS5 table and the triggers that kept it in
// sync. schemaV10 stays in the history for databases that already applied it.
const schemaV58 = `
DROP TRIGGER IF EXISTS items_ai;
DROP TRIGGER IF EXISTS items_ad;
DROP TRIGGER IF EXISTS items_au;
DROP TABLE IF EXISTS items_fts;
`

// schemaV59 adds a per-author auto-read override. NULL inherits the account
// window (users.auto_read_after_days), 0 disables auto-read for that author, and
// a positive value is that author's own retention window.
const schemaV59 = `
ALTER TABLE authors ADD COLUMN auto_read_after_days INTEGER;
`

// schemaV60 removes the saved-view scope columns. A view always matches all
// feeds now; limiting it is expressed with its own filter rows, and author_id
// only assigns the view to an author page.
const schemaV60 = `
CREATE TABLE saved_views_v60 (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id  INTEGER REFERENCES authors(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    base_view  TEXT NOT NULL DEFAULT 'unread',
    sort       TEXT NOT NULL DEFAULT 'newest',
    filters    TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
INSERT INTO saved_views_v60 (id, user_id, author_id, title, base_view, sort, filters, created_at)
SELECT id, user_id, author_id, title, base_view, sort, filters, created_at FROM saved_views;
DROP TABLE saved_views;
ALTER TABLE saved_views_v60 RENAME TO saved_views;
CREATE INDEX idx_saved_views_user ON saved_views(user_id);
CREATE INDEX idx_saved_views_author ON saved_views(author_id);
`

// schemaV61 removes the saved-view base tab and sort. A view now stores only its
// title, assigned author and filter rows; the author page and the view page
// choose the tab and sort themselves.
const schemaV61 = `
CREATE TABLE saved_views_v61 (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id  INTEGER REFERENCES authors(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    filters    TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
INSERT INTO saved_views_v61 (id, user_id, author_id, title, filters, created_at)
SELECT id, user_id, author_id, title, filters, created_at FROM saved_views;
DROP TABLE saved_views;
ALTER TABLE saved_views_v61 RENAME TO saved_views;
CREATE INDEX idx_saved_views_user ON saved_views(user_id);
CREATE INDEX idx_saved_views_author ON saved_views(author_id);
`

// schemaV62 lets saved views belong to collections. A collection's item scope is
// the union of its member feeds and its member views; views stay poller-free
// filter recipes, so the membership is a plain join table.
const schemaV62 = `
CREATE TABLE collection_views (
    collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
    view_id       INTEGER NOT NULL REFERENCES saved_views(id) ON DELETE CASCADE,
    PRIMARY KEY (collection_id, view_id)
);
CREATE INDEX idx_collection_views_view ON collection_views(view_id);
`

// schemaV63 caches the Simple Icons mapping for author-link domains. A row
// records either the found glyph (slug + path data) or a confirmed miss, so a
// domain is looked up at most once. The cache is global: a brand icon is the
// same for every user.
const schemaV63 = `
CREATE TABLE link_icons (
    domain     TEXT PRIMARY KEY,
    slug       TEXT NOT NULL DEFAULT '',
    paths      TEXT NOT NULL DEFAULT '',
    found      INTEGER NOT NULL DEFAULT 0,
    checked_at TEXT NOT NULL DEFAULT (datetime('now'))
);
`

// schemaV64 removes the ephemeral demo account columns. Demo accounts were
// throwaway clones of a seed user, so deleting them is safe. The DELETE is
// restricted to non-admin rows, and Migrate refuses to run if any admin is
// marked ephemeral (see the pre-flight check there), so a live account can
// never be removed by this migration.
const schemaV64 = `
DELETE FROM users WHERE is_ephemeral = 1 AND is_admin = 0;
DROP INDEX IF EXISTS idx_users_ephemeral;
ALTER TABLE users DROP COLUMN expires_at;
ALTER TABLE users DROP COLUMN is_ephemeral;
`

// schemaV65 makes a saved view's author required. A view is a source on an
// author page like a feed, so it can no longer be unassigned. Existing
// unassigned views keep their data: each distinct (user, title) gets an author
// named after the view, and the view is assigned to it.
const schemaV65 = `
INSERT INTO authors (user_id, name, description)
SELECT DISTINCT user_id, title, 'imported saved view'
FROM saved_views WHERE author_id IS NULL;

UPDATE saved_views SET author_id = (
    SELECT a.id FROM authors a
    WHERE a.user_id = saved_views.user_id
      AND a.name = saved_views.title
      AND a.description = 'imported saved view'
    ORDER BY a.id DESC LIMIT 1
)
WHERE author_id IS NULL;

CREATE TABLE saved_views_v65 (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    filters    TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
INSERT INTO saved_views_v65 (id, user_id, author_id, title, filters, created_at)
SELECT id, user_id, author_id, title, filters, created_at FROM saved_views;
DROP TABLE saved_views;
ALTER TABLE saved_views_v65 RENAME TO saved_views;
CREATE INDEX idx_saved_views_user ON saved_views(user_id);
CREATE INDEX idx_saved_views_author ON saved_views(author_id);
`

// schemaV66 adds the opt-in author tag cloud display preference. It defaults
// off so author pages render as before until a user turns it on.
const schemaV66 = `
ALTER TABLE users ADD COLUMN show_tag_cloud INTEGER NOT NULL DEFAULT 0;
`

// schemaV67 recreates visible_items so an author rule can match an item seen
// through any feed owned by a selected author. It is a membership predicate,
// like the feed kind, and always combines with OR. SQLite cannot replace a view,
// so the old one is dropped and rebuilt. Keep it in sync with schema.sql and
// authorRuleMatchSQL.
const visibleItemsViewSQL = `CREATE VIEW visible_items AS
SELECT i.*
FROM items i
JOIN feeds f ON f.id = i.feed_id
WHERE NOT EXISTS (
    SELECT 1 FROM author_filter_rules r
    WHERE r.author_id = f.author_id AND r.action = 'hide'
      AND (
        CASE r.kind
          WHEN 'tag' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
          END
          WHEN 'feed' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT mf.feed_id) FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
          END
          WHEN 'author' THEN EXISTS (SELECT 1 FROM item_feeds mfa
               JOIN feeds mfa2 ON mfa2.id = mfa.feed_id
               JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mfa2.author_id AS TEXT)
              WHERE mfa.item_id = i.id)
          ELSE 0
        END
      )
)
AND NOT EXISTS (
    SELECT 1 FROM author_filter_rules r
    WHERE r.author_id = f.author_id AND r.action = 'show'
      AND NOT (
        CASE r.kind
          WHEN 'tag' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_categories ic
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                WHERE ic.item_id = i.id)
          END
          WHEN 'feed' THEN CASE r.combine
            WHEN 'all' THEN
              (SELECT COUNT(DISTINCT mf.feed_id) FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
              = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
            ELSE EXISTS (SELECT 1 FROM item_feeds mf
                 JOIN feeds mf2 ON mf2.id = mf.feed_id AND mf2.author_id = r.author_id
                 JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf.feed_id AS TEXT)
                WHERE mf.item_id = i.id)
          END
          WHEN 'author' THEN EXISTS (SELECT 1 FROM item_feeds mfa
               JOIN feeds mfa2 ON mfa2.id = mfa.feed_id
               JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mfa2.author_id AS TEXT)
              WHERE mfa.item_id = i.id)
          ELSE 0
        END
      )
);
`

const schemaV67 = `DROP VIEW IF EXISTS visible_items;
` + visibleItemsViewSQL

// schemaV68 turns collections into groups of authors. A feed belongs to a
// collection through its author now, so adding an author brings that author's
// feeds and views. Auto collections are removed entirely: the feed library's
// /domains page groups feeds by registrable domain instead, so collections stay
// simple user-managed groups.
//
// Membership is migrated before the old join tables are dropped. A view's
// collection membership becomes a membership of the view's author; because a
// collection includes its member authors' views, the view's content is kept.
const schemaV68 = `
CREATE TABLE collections_v68 (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
INSERT INTO collections_v68 (id, user_id, name, created_at)
SELECT id, user_id, name, created_at FROM collections WHERE is_auto = 0;
DROP TABLE collections;
ALTER TABLE collections_v68 RENAME TO collections;
CREATE INDEX idx_collections_user ON collections(user_id);

CREATE TABLE collection_authors (
    collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
    author_id     INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    PRIMARY KEY (collection_id, author_id)
);
CREATE INDEX idx_collection_authors_author ON collection_authors(author_id);

INSERT OR IGNORE INTO collection_authors (collection_id, author_id)
SELECT cf.collection_id, f.author_id
FROM collection_feeds cf
JOIN feeds f ON f.id = cf.feed_id
JOIN collections c ON c.id = cf.collection_id;

INSERT OR IGNORE INTO collection_authors (collection_id, author_id)
SELECT cv.collection_id, v.author_id
FROM collection_views cv
JOIN saved_views v ON v.id = cv.view_id
JOIN collections c ON c.id = cv.collection_id;

DROP TABLE collection_feeds;
DROP TABLE collection_views;
`

// schemaV70 adds the optional retention sweep that deletes old read items:
// users.auto_delete_after_days is the account window (0 = off), an author's
// auto_delete_after_days overrides it (NULL inherits, 0 = off), and
// items.unprotected_at records when an item last left every list, favorite and
// bookmark so it gets one full window before deletion. The clock is read_at, so
// items with a NULL read_at (legacy read rows) are never deleted. visible_items
// is recreated because it is SELECT i.* and would otherwise miss the new item
// column.
const schemaV70 = `
DROP VIEW IF EXISTS visible_items;
ALTER TABLE users ADD COLUMN auto_delete_after_days INTEGER NOT NULL DEFAULT 0;
ALTER TABLE authors ADD COLUMN auto_delete_after_days INTEGER;
ALTER TABLE items ADD COLUMN unprotected_at TEXT;
CREATE INDEX idx_items_user_read_at ON items(user_id, read_at) WHERE read = 1;
` + visibleItemsViewSQL

// schemaV69 lets a feed exist without an author. Feeds become a library: an
// unassigned feed still polls and appears in the global lists and /feeds, but
// it belongs to no author page or collection. author_id keeps 0 as the
// unassigned sentinel and drops the author foreign key, so deleting an author
// leaves their feeds in the library instead of deleting them.
const schemaV69 = `
DROP VIEW IF EXISTS visible_items;
CREATE TABLE feeds_v69 (
    id                INTEGER PRIMARY KEY,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id         INTEGER NOT NULL DEFAULT 0,
    title             TEXT NOT NULL,
    feed_url          TEXT NOT NULL,
    home_url          TEXT,
    description       TEXT,
    etag              TEXT,
    last_modified     TEXT,
    last_polled_at    TEXT,
    last_error        TEXT,
    next_page_url     TEXT NOT NULL DEFAULT '',
    poll_interval_sec INTEGER NOT NULL DEFAULT 900,
    poll_interval_auto INTEGER NOT NULL DEFAULT 1,
    last_item_at      TEXT,
    next_poll_at      TEXT,
    next_poll_scheduled INTEGER NOT NULL DEFAULT 0,
    plugin_name       TEXT NOT NULL DEFAULT '',
    disabled_reason   TEXT,
    enabled           INTEGER NOT NULL DEFAULT 1,
    is_system         INTEGER NOT NULL DEFAULT 0,
    rank              INTEGER NOT NULL DEFAULT 0,
    cache_images      INTEGER NOT NULL DEFAULT 0,
    created_at        TEXT NOT NULL DEFAULT (datetime('now'))
);
INSERT INTO feeds_v69 (id, user_id, author_id, title, feed_url, home_url, description,
    etag, last_modified, last_polled_at, last_error, next_page_url, poll_interval_sec,
    poll_interval_auto, last_item_at, next_poll_at, next_poll_scheduled, plugin_name,
    disabled_reason, enabled, is_system, rank, cache_images, created_at)
SELECT id, user_id, author_id, title, feed_url, home_url, description,
    etag, last_modified, last_polled_at, last_error, next_page_url, poll_interval_sec,
    poll_interval_auto, last_item_at, next_poll_at, next_poll_scheduled, plugin_name,
    disabled_reason, enabled, is_system, rank, cache_images, created_at
FROM feeds;
DROP TABLE feeds;
ALTER TABLE feeds_v69 RENAME TO feeds;
CREATE INDEX idx_feeds_user ON feeds(user_id);
CREATE INDEX idx_feeds_author ON feeds(author_id);
CREATE UNIQUE INDEX idx_feeds_system ON feeds(user_id) WHERE is_system = 1;
` + visibleItemsViewSQL

// visibleItemsViewV71SQL is the schemaV71 global read scope: the union of every
// author's feed slice plus items on feeds no author selected. It replaces the
// owner-author rule from visibleItemsViewSQL. A saved view stays an author-page
// lens and does not widen this view.
const visibleItemsViewV71SQL = `CREATE VIEW visible_items AS
SELECT i.*
FROM items i
WHERE EXISTS (
    SELECT 1 FROM item_feeds mf
    JOIN author_feeds af ON af.feed_id = mf.feed_id
    WHERE mf.item_id = i.id
      AND NOT EXISTS (
        SELECT 1 FROM author_filter_rules r
        WHERE r.author_id = af.author_id AND r.action = 'hide'
          AND (
            CASE r.kind
              WHEN 'tag' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
              END
              WHEN 'feed' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT mf2.feed_id) FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
              END
              WHEN 'author' THEN EXISTS (SELECT 1 FROM item_feeds mfa
                   JOIN author_feeds afa ON afa.feed_id = mfa.feed_id
                   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(afa.author_id AS TEXT)
                  WHERE mfa.item_id = i.id)
              ELSE 0
            END
          )
      )
      AND NOT EXISTS (
        SELECT 1 FROM author_filter_rules r
        WHERE r.author_id = af.author_id AND r.action = 'show'
          AND NOT (
            CASE r.kind
              WHEN 'tag' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
              END
              WHEN 'feed' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT mf2.feed_id) FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
              END
              WHEN 'author' THEN EXISTS (SELECT 1 FROM item_feeds mfa
                   JOIN author_feeds afa ON afa.feed_id = mfa.feed_id
                   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(afa.author_id AS TEXT)
                  WHERE mfa.item_id = i.id)
              ELSE 0
            END
          )
      )
)
OR EXISTS (
    SELECT 1 FROM item_feeds mf
    WHERE mf.item_id = i.id
      AND NOT EXISTS (SELECT 1 FROM author_feeds af2 WHERE af2.feed_id = mf.feed_id)
);
`

// schemaV71 makes feeds a shared library. Authors select feeds through
// author_feeds, item_claims records the items a claiming author owns, and an
// author marked is_aggregator neither claims nor sees claimed items. The
// one-time backfill makes every existing author an aggregator except those with
// a view, which claim. New authors are claiming by default.
const schemaV71 = `
DROP VIEW IF EXISTS visible_items;

CREATE TABLE author_feeds (
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    feed_id    INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (author_id, feed_id)
);
CREATE INDEX idx_author_feeds_feed ON author_feeds(feed_id);

INSERT OR IGNORE INTO author_feeds (author_id, feed_id)
SELECT author_id, id FROM feeds WHERE author_id <> 0 AND is_system = 0;

CREATE TABLE item_claims (
    item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (item_id, author_id)
);
CREATE INDEX idx_item_claims_author ON item_claims(author_id);

ALTER TABLE authors ADD COLUMN is_aggregator INTEGER NOT NULL DEFAULT 0;
UPDATE authors SET is_aggregator = 1;
UPDATE authors SET is_aggregator = 0 WHERE EXISTS (
    SELECT 1 FROM saved_views v WHERE v.author_id = authors.id
);

DROP INDEX IF EXISTS idx_feeds_author;
ALTER TABLE feeds DROP COLUMN author_id;
` + visibleItemsViewV71SQL

// inboxItemsViewSQL is the schemaV72 author-inbox read scope. It is the
// visible_items member-feed union plus claiming authors' item_claims, without
// the library residual. The topbar and /unread use it; favorites, lists and
// /feeds keep visible_items.
const inboxItemsViewSQL = `CREATE VIEW inbox_items AS
SELECT i.*
FROM items i
WHERE EXISTS (
    SELECT 1 FROM item_feeds mf
    JOIN author_feeds af ON af.feed_id = mf.feed_id
    WHERE mf.item_id = i.id
      AND NOT EXISTS (
        SELECT 1 FROM author_filter_rules r
        WHERE r.author_id = af.author_id AND r.action = 'hide'
          AND (
            CASE r.kind
              WHEN 'tag' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
              END
              WHEN 'feed' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT mf2.feed_id) FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
              END
              WHEN 'author' THEN EXISTS (SELECT 1 FROM item_feeds mfa
                   JOIN author_feeds afa ON afa.feed_id = mfa.feed_id
                   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(afa.author_id AS TEXT)
                  WHERE mfa.item_id = i.id)
              ELSE 0
            END
          )
      )
      AND NOT EXISTS (
        SELECT 1 FROM author_filter_rules r
        WHERE r.author_id = af.author_id AND r.action = 'show'
          AND NOT (
            CASE r.kind
              WHEN 'tag' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT ic.category) FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_categories ic
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = ic.category
                    WHERE ic.item_id = i.id)
              END
              WHEN 'feed' THEN CASE r.combine
                WHEN 'all' THEN
                  (SELECT COUNT(DISTINCT mf2.feed_id) FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
                  = (SELECT COUNT(*) FROM author_filter_values v2 WHERE v2.rule_id = r.id)
                ELSE EXISTS (SELECT 1 FROM item_feeds mf2
                     JOIN author_feeds af2 ON af2.feed_id = mf2.feed_id AND af2.author_id = r.author_id
                     JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(mf2.feed_id AS TEXT)
                    WHERE mf2.item_id = i.id)
              END
              WHEN 'author' THEN EXISTS (SELECT 1 FROM item_feeds mfa
                   JOIN author_feeds afa ON afa.feed_id = mfa.feed_id
                   JOIN author_filter_values v ON v.rule_id = r.id AND v.value = CAST(afa.author_id AS TEXT)
                  WHERE mfa.item_id = i.id)
              ELSE 0
            END
          )
      )
)
OR EXISTS (
    SELECT 1 FROM item_claims ic
    WHERE ic.item_id = i.id
);
`

// schemaV72 adds the author-inbox read scope. Existing orphan feeds stay in the
// library and in visible_items, but no longer count toward the unread badge or
// /unread.
const schemaV72 = inboxItemsViewSQL

// Migrate applies any pending migrations in order, recording each in
// schema_migrations. Each migration runs in its own transaction.
//
// Foreign keys are disabled for the duration because rebuilding a parent table
// (DROP + recreate) would otherwise cascade-delete its children.
func Migrate(sqldb *sql.DB) error {
	if _, err := sqldb.Exec(`CREATE TABLE IF NOT EXISTS schema_migrations (
		version    INTEGER PRIMARY KEY,
		applied_at TEXT NOT NULL
	)`); err != nil {
		return fmt.Errorf("create schema_migrations: %w", err)
	}
	if _, err := sqldb.Exec("PRAGMA foreign_keys=OFF"); err != nil {
		return err
	}
	defer sqldb.Exec("PRAGMA foreign_keys=ON")
	for _, m := range migrations {
		var applied int
		if err := sqldb.QueryRow(
			`SELECT COUNT(*) FROM schema_migrations WHERE version = ?`, m.version,
		).Scan(&applied); err != nil {
			return err
		}
		if applied > 0 {
			continue
		}
		// schemaV64 deletes former demo accounts. Demo clones are never admins,
		// so an admin marked ephemeral means something is wrong: refuse to run
		// rather than risk deleting a live account.
		if m.version == 64 {
			var ephemeralAdmins int
			if err := sqldb.QueryRow(
				`SELECT COUNT(*) FROM users WHERE is_ephemeral = 1 AND is_admin = 1`,
			).Scan(&ephemeralAdmins); err != nil {
				return fmt.Errorf("migration 64 preflight: %w", err)
			}
			if ephemeralAdmins > 0 {
				return fmt.Errorf("migration 64 refused: %d admin account(s) are marked ephemeral; refusing to delete them", ephemeralAdmins)
			}
		}
		tx, err := sqldb.Begin()
		if err != nil {
			return err
		}
		if _, err := tx.Exec(m.sql); err != nil {
			tx.Rollback()
			return fmt.Errorf("migration %d: %w", m.version, err)
		}
		if _, err := tx.Exec(
			`INSERT INTO schema_migrations(version, applied_at) VALUES(?, ?)`,
			m.version, Now(),
		); err != nil {
			tx.Rollback()
			return err
		}
		if err := tx.Commit(); err != nil {
			return err
		}
	}
	return nil
}
