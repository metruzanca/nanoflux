# nanoflux

A self-hosted feed reader. The domain is one reader's corpus of subscribed
feeds, the authors that curate those feeds into pages, and the items they carry.

## Language

### People and pages

**Author**: A user-owned page that curates items. An author selects feeds, may
add saved views, and carries its own rules and retention settings. It is a
curation unit, not the person who wrote an item.
_Avoid_: user, profile, channel, creator, owner

**Poster**: The person or account that published an item, as the feed reports it
or as the plugin that knows the site resolves it.
_Avoid_: author, item author, creator, byline

**Aggregator**: An author that claims nothing and hides items claimed by another
author. It shows what is left after the curated authors have taken their share.
_Avoid_: hub, meta author, reader, collector

**Collection**: A named group of authors that acts as one browsing scope.
_Avoid_: folder, category, group, tag, list

### Subscriptions

**Feed**: One remote subscription: a URL that is polled for items. A feed is a
library row and has no inherent owner.
_Avoid_: source, subscription, channel, site, RSS

**Member feed**: A feed selected by an author. One feed can be a member of
several authors at once.
_Avoid_: author feed, owned feed, assigned feed, attached feed

**Orphan feed**: A feed no author selects. It still polls and appears in the
library, but counts in no inbox.
_Avoid_: unassigned feed, leftover feed, stray feed

**Poll**: An automatic, scheduled fetch of a feed, bounded by the interval floor
and per-host pacing.
_Avoid_: refresh, sync, update, crawl

**Refresh**: A poll the user asks for explicitly, either one feed or every
eligible feed of a collection. A refresh is not subject to the interval floor.
_Avoid_: poll, sync, reload

### Items

**Item**: One entry carried by a feed. A post that arrives through several feeds
is one item, not several.
_Avoid_: post, entry, article, record

**Membership**: A link between an item and a feed or saved view that makes the
item reachable there. An item's memberships are what its details list as
"also in".
_Avoid_: source, carrier, appearance, copy

**Attribution**: The poster and sub-community shown on an item card, resolved
from what the feed published or what a plugin knows about the site.
_Avoid_: source, byline, credit

**Tag**: A canonical lowercase label on an item, used for filtering and
browsing. Media kinds such as image or video are tags too.
_Avoid_: category, keyword, label

**Claim**: The derived assertion that an item belongs to a claiming author's
page. A claim is always rebuildable from the author's feeds, views and rules.
_Avoid_: ownership, assignment, allocation

**Slice**: The portion of the corpus an author displays: its member feeds with
its own rules applied, plus its saved views.
_Avoid_: scope, view, page, feed set

**Scope**: The set of items a page or query reads. The two global scopes are the
library and the inbox; an author, collection, saved view or reading list narrows
one of them further.
_Avoid_: filter, selection

### Reading

**Library**: The full subscribed corpus: every author's slice plus items from
orphan feeds. Search, favorites, bookmarks, history, reading lists and feed
pages read the library.
_Avoid_: all items, archive, everything

**Inbox**: The items an author is accountable for: member-feed slices plus
claimed items, with orphan feeds left out. The unread badge and the unread page
read the inbox.
_Avoid_: unread, reader, feed view

**Read state**: Whether an item has been read. It belongs to the item, so every
feed, author and scope that reaches the item shares it. Favorite, bookmark and
playback position work the same way.
_Avoid_: per-feed read, per-author read

**Favorite**: A taste signal that ranks a feed in the magic sort. Not a
save-for-later.
_Avoid_: like, star, bookmark

**Bookmark**: A save-for-later marker, and the default target for a page saved
from the browser extension.
_Avoid_: favorite, save, star

**Reading list**: A named, user-curated set of items.
_Avoid_: list, collection, folder, playlist

**Saved page**: A page with no feed, saved from the browser extension. It
behaves like an item under a hidden feed.
_Avoid_: bookmark (that is the flag), clipping, capture

### Filtering

**Filter row**: One predicate in a filter recipe: a kind (tag, feed, author or
time), an action, a combine mode and one or more values.
_Avoid_: rule, condition, clause, criteria

**Allow / Block**: The two actions of an author's always-on rules, which apply
to every page that author owns.
_Avoid_: show / hide (transient only), permit / deny, include / exclude

**Show / Hide**: The two actions of a transient filter, which applies to one
rendered list only.
_Avoid_: allow / block, include / exclude

**Saved view**: A named filter recipe assigned to one author, where it acts as
an extra source. It always matches all feeds, has no URL and never polls.
_Avoid_: smart feed, filter, view, virtual feed

### Plugins

**Plugin**: An external executable that claims site-specific behaviour for the
URLs it recognises.
_Avoid_: extension (that is the browser add-on), integration, module

**Capability**: A named, usually URL-matched behaviour a plugin may claim:
fetching, decoration, URL policy, image caching, playback and so on.
_Avoid_: hook, feature, interface (those are the mechanism)

**Browser extension**: The companion browser add-on that saves the current page
or subscribes to a site.
_Avoid_: plugin
