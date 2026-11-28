-- Canonical schema for sqlc. Mirrors the migrations in internal/db/migrate.go
-- (schemaV1..schemaV8). Keep this file in sync when migrations change.

CREATE TABLE users (
    id            INTEGER PRIMARY KEY,
    username      TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    is_admin      INTEGER NOT NULL DEFAULT 0,
    signup_banner_dismissed INTEGER NOT NULL DEFAULT 0,
    avatar_key    TEXT,
    avatar_data   BLOB,
    avatar_content_type TEXT,
    avatar_url    TEXT,
    timezone      TEXT,
    theme         TEXT NOT NULL DEFAULT 'dark',
    accent_color  TEXT NOT NULL DEFAULT '#5b8cff',
    home_config   TEXT,
    auto_read_after_days INTEGER NOT NULL DEFAULT 30,
    auto_delete_after_days INTEGER NOT NULL DEFAULT 0,
    hide_unread_counts INTEGER NOT NULL DEFAULT 0,
    hide_unread_nav INTEGER NOT NULL DEFAULT 0,
    grid_max_columns INTEGER NOT NULL DEFAULT 2,
    show_tag_cloud INTEGER NOT NULL DEFAULT 0,
    favorites_share_token TEXT,
    bookmarks_share_token TEXT,
    created_at    TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE UNIQUE INDEX idx_users_favorites_share_token ON users(favorites_share_token);
CREATE UNIQUE INDEX idx_users_bookmarks_share_token ON users(bookmarks_share_token);

CREATE TABLE sessions (
    id         INTEGER PRIMARY KEY,
    token      TEXT NOT NULL UNIQUE,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    expires_at TEXT NOT NULL
);
CREATE INDEX idx_sessions_user ON sessions(user_id);
CREATE INDEX idx_sessions_token ON sessions(token);

CREATE TABLE user_view_prefs (
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    scope      TEXT NOT NULL,
    mode       TEXT NOT NULL DEFAULT 'list',
    updated_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (user_id, scope)
);

CREATE TABLE settings (
    key   TEXT PRIMARY KEY,
    value TEXT NOT NULL
);

CREATE TABLE authors (
    id          INTEGER PRIMARY KEY,
    user_id     INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name        TEXT NOT NULL,
    avatar_url  TEXT,
    avatar_key  TEXT,
    last_fetched_at TEXT,
    description TEXT,
    is_system   INTEGER NOT NULL DEFAULT 0,
    auto_read_after_days INTEGER,
    auto_delete_after_days INTEGER,
    -- An aggregator does not claim its items and hides items claimed by other
    -- authors. New authors default to claiming (0).
    is_aggregator INTEGER NOT NULL DEFAULT 0,
    created_at  TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_authors_user ON authors(user_id);
CREATE UNIQUE INDEX idx_authors_system ON authors(user_id) WHERE is_system = 1;

CREATE TABLE feeds (
    id                INTEGER PRIMARY KEY,
    user_id           INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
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
CREATE INDEX idx_feeds_user ON feeds(user_id);
CREATE UNIQUE INDEX idx_feeds_system ON feeds(user_id) WHERE is_system = 1;

-- A feed is a library row independent of any author (schemaV71). Authors
-- select feeds; the same feed can serve several authors, each with its own
-- rules and read state view.
CREATE TABLE author_feeds (
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    feed_id    INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (author_id, feed_id)
);
CREATE INDEX idx_author_feeds_feed ON author_feeds(feed_id);

CREATE TABLE items (
    id           INTEGER PRIMARY KEY,
    feed_id      INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    user_id      INTEGER NOT NULL DEFAULT 0,
    guid         TEXT NOT NULL,
    dedup_key    TEXT NOT NULL DEFAULT '',
    cross_key    TEXT NOT NULL DEFAULT '',
    title        TEXT NOT NULL DEFAULT '',
    link         TEXT NOT NULL DEFAULT '',
    summary      TEXT NOT NULL DEFAULT '',
    content      TEXT NOT NULL DEFAULT '',
    categories   TEXT NOT NULL DEFAULT '',
    duration_sec INTEGER,
    image_url    TEXT,
    image_cache_key TEXT,
    image_cache_size INTEGER NOT NULL DEFAULT 0,
    published_at TEXT,
    fetched_at   TEXT NOT NULL DEFAULT (datetime('now')),
    read         INTEGER NOT NULL DEFAULT 0,
    read_at      TEXT,
    favorite     INTEGER NOT NULL DEFAULT 0,
    bookmark     INTEGER NOT NULL DEFAULT 0,
    -- When the item last stopped being in every list, favorite and bookmark
    -- (schemaV70). The delete sweep waits one window from it so removing an
    -- item from a list is not an instant, unrecoverable delete.
    unprotected_at TEXT,
    UNIQUE(feed_id, guid)
);
CREATE INDEX idx_items_feed ON items(feed_id);
CREATE INDEX idx_items_fetched ON items(feed_id, fetched_at);
CREATE UNIQUE INDEX idx_items_dedup ON items(feed_id, dedup_key);
-- Partial unique index over the per-user cross-feed identity. Created at
-- startup after MergeCrossFeedDuplicates has merged pre-existing duplicates, so
-- it is declared here for sqlc only (migrations create it, not schema.sql).
CREATE UNIQUE INDEX idx_items_cross ON items(user_id, cross_key) WHERE cross_key <> '';

-- Owner-scoped access (schemaV51): the hot read paths filter items by user_id
-- (counts, favorites/bookmarks, the item list's user filter and time order), so
-- without these the queries full-scan the table.
CREATE INDEX idx_items_user_read ON items(user_id, read);
CREATE INDEX idx_items_user_read_at ON items(user_id, read_at) WHERE read = 1;
CREATE INDEX idx_items_user_time ON items(user_id, COALESCE(published_at, fetched_at) DESC, id DESC);
CREATE INDEX idx_items_user_favorite ON items(user_id) WHERE favorite = 1;
CREATE INDEX idx_items_user_bookmark ON items(user_id) WHERE bookmark = 1;

-- Membership: an item belongs to its owner feed (items.feed_id) plus any other
-- feeds it was also seen in. Feeds list items through this table.
CREATE TABLE item_feeds (
    item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    feed_id    INTEGER NOT NULL REFERENCES feeds(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (item_id, feed_id)
);
CREATE INDEX idx_item_feeds_feed ON item_feeds(feed_id);

-- Normalized item categories/tags (schemaV48): one row per tag. Lets a list be
-- filtered by tag with an exact, indexed match. Populated by ItemStore.Upsert
-- and by a one-time startup backfill from items.categories.
CREATE TABLE item_categories (
    item_id  INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    category TEXT    NOT NULL,
    PRIMARY KEY (item_id, category)
);
CREATE INDEX idx_item_categories_category ON item_categories(category);

-- Items claimed by a curated author (schemaV71). A claiming author (not an
-- aggregator) claims every item in its source slice (member feeds plus views,
-- with its rules applied). Aggregator authors hide claimed items, so promoting
-- a poster author removes that poster from every aggregator. Derived data: it
-- can always be rebuilt from author_feeds, saved_views and the filter rules.
CREATE TABLE item_claims (
    item_id    INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    created_at TEXT NOT NULL DEFAULT (datetime('now')),
    PRIMARY KEY (item_id, author_id)
);
CREATE INDEX idx_item_claims_author ON item_claims(author_id);

-- Author-level always-on allow/block filters (schemaV55). Rules mirror the
-- transient list filter rows: kind (tag/feed), action (show/hide, labelled
-- allow/block in the UI), combine (any/all) and one value per row.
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

-- visible_items is the global read scope: the union of every author's feed
-- slice (member feeds with that author's rules applied) plus items on feeds no
-- author selected. Saved views stay author-page lenses and do not widen this
-- global scope. Keep the expression in sync with visibleItemsViewSQL in
-- internal/db/migrate.go and with authorRuleMatchSQL.
CREATE VIEW visible_items AS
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

-- inbox_items is the author-inbox read scope: the union of member-feed slices
-- (with each author's rules) plus items claimed by a claiming author. It omits
-- the library residual, so feeds no author selected do not count toward the
-- topbar or /unread. Favorites, lists and /feeds still use visible_items.
CREATE VIEW inbox_items AS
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

-- Collections are simple groups of authors (schemaV68). A collection's item
-- scope is the union of its member authors' pages, so adding an author brings
-- that author's feeds and views.
CREATE TABLE collections (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    name       TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_collections_user ON collections(user_id);

CREATE TABLE collection_authors (
    collection_id INTEGER NOT NULL REFERENCES collections(id) ON DELETE CASCADE,
    author_id     INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    PRIMARY KEY (collection_id, author_id)
);
CREATE INDEX idx_collection_authors_author ON collection_authors(author_id);

-- Saved views: private named filter recipes over the item lists (schemaV57).
-- author_id is required (schemaV65): a view is a source on an author page.
-- filters is a JSON array of canonical ?f= params. A view always matches all
-- feeds (schemaV60); it stores no tab or sort (schemaV61).
CREATE TABLE saved_views (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    title      TEXT NOT NULL,
    filters    TEXT NOT NULL DEFAULT '[]',
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_saved_views_user ON saved_views(user_id);
CREATE INDEX idx_saved_views_author ON saved_views(author_id);

CREATE TABLE item_enclosures (
    id        INTEGER PRIMARY KEY,
    item_id   INTEGER NOT NULL REFERENCES items(id) ON DELETE CASCADE,
    url       TEXT NOT NULL,
    title     TEXT NOT NULL DEFAULT '',
    mime_type TEXT,
    size      INTEGER NOT NULL DEFAULT 0,
    sort      INTEGER NOT NULL DEFAULT 0,
    kind      TEXT NOT NULL DEFAULT '',
    poster    TEXT NOT NULL DEFAULT '',
    cache_key TEXT NOT NULL DEFAULT '',
    cache_size INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX idx_enclosures_item ON item_enclosures(item_id);

CREATE TABLE shared_items (
    id         INTEGER PRIMARY KEY,
    item_id    INTEGER NOT NULL UNIQUE REFERENCES items(id) ON DELETE CASCADE,
    token      TEXT NOT NULL UNIQUE,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- User-defined lists of items. Favorites (items.favorite) and bookmarks
-- (items.bookmark) are native special lists, not rows here; share_token is set
-- when a list is shared publicly.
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

CREATE TABLE source_icons (
    id              INTEGER PRIMARY KEY,
    user_id         INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    domain          TEXT NOT NULL,
    icon_url        TEXT NOT NULL,
    content_type    TEXT,
    icon_data       BLOB,
    icon_key        TEXT,
    last_fetched_at TEXT,
    created_at      TEXT NOT NULL DEFAULT (datetime('now')),
    UNIQUE(user_id, domain)
);
CREATE INDEX idx_source_icons_user ON source_icons(user_id);

-- Plain external bookmarks attached to an author (e.g. a Twitch or Discord
-- page). Unlike feeds they are never polled and hold no items.
CREATE TABLE author_links (
    id         INTEGER PRIMARY KEY,
    user_id    INTEGER NOT NULL REFERENCES users(id) ON DELETE CASCADE,
    author_id  INTEGER NOT NULL REFERENCES authors(id) ON DELETE CASCADE,
    label      TEXT,
    url        TEXT NOT NULL,
    created_at TEXT NOT NULL DEFAULT (datetime('now'))
);
CREATE INDEX idx_author_links_author ON author_links(author_id);

-- Global Simple Icons cache for author-link domains (schemaV63). A row records
-- either the found glyph (slug + newline-joined path data) or a confirmed miss,
-- so a domain is looked up at most once.
CREATE TABLE link_icons (
    domain     TEXT PRIMARY KEY,
    slug       TEXT NOT NULL DEFAULT '',
    paths      TEXT NOT NULL DEFAULT '',
    found      INTEGER NOT NULL DEFAULT 0,
    checked_at TEXT NOT NULL DEFAULT (datetime('now'))
);

-- Per-user media playback positions (schemaV56). progress_key is the media
-- identity, so the same video stored through two items shares one position.
-- item_id is informational, not a foreign key: deleting the item that carried
-- the media must not lose a position another item can still resume.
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
