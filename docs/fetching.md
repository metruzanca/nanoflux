# How fetching works

This document explains how nanoflux keeps feeds up to date: when it fetches,
how it decides how often, how it stays polite to the sites it fetches from, and
what happens when a fetch fails. It is the reference for the poller
(`internal/poller`), the fetch layer (`internal/feedparse`), and the plugin host
(`internal/plugin`).

The design goal is **be a good citizen**: fetch no more often than a site wants,
back off the moment a site says to, and never let one busy or throttled feed
starve the rest of the feed list. Four independent layers do that, in order: the
per-feed interval, the per-feed floor, the per-host spacing, and the learned
rate-limit window. They are independent and all apply; see
["Putting it together"](#putting-it-together-one-poll-cycle) for worked examples.

## The two fetch paths

Every feed is fetched through the same entry point, `feedparse.Fetch` (via
`FetchFeed`), so all callers behave identically. It routes in order:

1. **A matching plugin.** Plugins loaded over gRPC from `NF_PLUGINS_DIR`
   declare which URLs they handle. If one matches, it fetches the feed. See
   [`writing-plugins.md`](writing-plugins.md).
2. **The generic parser.** Otherwise nanoflux fetches the URL and parses it as
   RSS / Atom / JSON-feed with `gofeed`.

Both paths end with a **cross-feed key pass**: a plugin that matches the feed URL
for `CapSharedKey` is offered the parsed items and may return each item's
`SharedKey` (cross-feed identity). A plugin uses this to make the same post
stored once across two subscriptions, without owning the fetch.

Newly stored items are then offered to any **content enricher** (`CapEnrich`)
matching each item's link: a plugin may resolve a body (full text, translation,
transcript) with `Host.Do`. It is best-effort and runs only on new items, so a
failure never fails the poll and re-polling never re-fetches an article. The body
is stored as `items.content`, separate from `items.summary` (which the poll
refreshes), and the item modal renders it instead.

Plugins do not do their own networking. Their HTTP calls go back through the
host (`Host.Do`), so the host owns the User-Agent, the timeout, and rate-limit
handling for both paths (details below).

The callers of `feedparse.Fetch` are the background **poller** (the loop),
**feed discovery** (add-time probing), and **manual actions** (the refresh
button, extension adds, OPML import).

## Conditional GET (caching)

Each feed stores the `ETag` and `Last-Modified` from its last successful fetch.
On the next fetch these are sent as `If-None-Match` / `If-Modified-Since`. A
`304 Not Modified` response means nothing changed: nanoflux records the poll
time, clears any backoff, and stores no items. This is the cheapest and most
polite fetch — the server does the least work and returns no body.

## How often a feed is polled

There is no single global cadence. Each feed has its own `poll_interval_sec`,
and several things act on it.

### The base loop

The background poller (`poller.Run`) wakes on an interval (`NF_POLL_INTERVAL`,
default 15m) and fetches every feed that is *due*. It re-computes the next wake
after each pass (see "Waking at the right time"), so the base interval is a
ceiling, not a fixed tick. "Due" means the stored interval has elapsed and the
per-feed floor has also elapsed, or an explicit `next_poll_at` has passed (that
deadline is authoritative on its own; see "Per-feed poll floor").

The hidden per-user **saved-pages feed** (`feeds.is_system`, `schemaV34`) is
never a fetch target: it is created with `enabled = 0`, holds arbitrary pages
saved from the extension rather than feed entries, and `ListFeedsDue` excludes
it (`is_system = 0`). Nothing else in this document applies to it.

### Per-feed interval and adaptive cadence

- A new feed starts at the effective minimum: the larger of `NF_POLL_MIN_INTERVAL`
  (default 1h) and any plugin floor for its URL. With the global floor set to
  `0`, it keeps the historical 15m default.
- When a poll brings **new items** and adaptive polling is enabled
  (`poll_interval_auto`, on by default), nanoflux derives the interval from the
  feed's **recent posting cadence**: it averages the gaps between the newest
  ~20 item timestamps and clamps the result to **[max(15m, floor), 7 days]**. A
  feed that posts hourly is polled roughly hourly; a feed that posts every few
  days is polled on that cadence; one that posts monthly is polled weekly (the
  ceiling). This is the "automatic adjusting of delay."
- If adaptive polling is turned off, the interval stays whatever the user set,
  but the floor and the host spacing still apply to it.

### Scheduled to the author's time of day

The interval measures *how often* a feed posts, not *when*. A feed that posts
every day at 3pm but was first polled at 10am would otherwise be polled at 10am
forever, so its 3pm post is seen up to a day late.

To fix that, after every successful poll (including a `304`) an adaptive feed
whose recent posts **cluster at a time of day** gets a scheduled `next_poll_at`
just after that time, instead of waiting out its interval:

- `preferredFetchTime` takes the circular mean of the newest ~20 posts' UTC
  times of day. The circular resultant (0..1) measures concentration: a daily
  poster at a fixed hour is near 1; posts spread across the day are near 0. A
  schedule is set only with at least 6 posts and a resultant of 0.5.
- The target is that time plus a 5-minute buffer (so the item is already in the
  feed) plus a per-feed jitter of up to 10 minutes (`feed id mod 10m`), so feeds
  that share a posting hour don't all fetch at once. Per-host spacing and fair
  rotation still spread a host's feeds (see below).
- The target is the next preferred time, clamped **up** to
  `last_polled + poll floor` and **down** to
  `last_polled + max(poll_interval_sec, poll floor)`. A schedule therefore never
  undercuts the floor and never delays a fetch beyond its interval. A frequent
  feed keeps its cadence, and a mis-timed daily feed realigns in one hop.
- Scheduling applies only to intervals of **at most one day**. On a multi-day
  cadence the next occurrence of the posting hour is always nearby, which would
  pull a weekly fetch forward to tomorrow and defeat the longer interval. Those
  feeds poll on their interval instead.
- Stale feeds and feeds with adaptive polling off are never scheduled. A poll
  that brings no new items (the author was late, or a `304`) keeps the plan: the
  next fetch is recomputed from the actual poll time, so the alignment does not
  drift.

Because `next_poll_at` also holds a rate-limit backoff, `feeds.next_poll_scheduled`
(schemaV54) marks which it is: a scheduled deadline shows no "rate limited"
badge and a manual refresh may override it. `EarliestNextPollAt` lets the poller
wake close to a scheduled target rather than on the next base tick.

### Quiet (stale) feeds

If a feed's newest item is **older than 7 days**, its interval is forced to the
7-day maximum (regardless of adaptive polling) so a silent feed is not polled
often. This is why `last_item_at` is tracked separately from the poll time: "no
new posts in a while" is not an error, just a signal to slow down. The feed
card's quiet/abandoned badge scales with the feed's interval too: quiet after
`max(7 days, 2 x interval)` and possibly abandoned after
`max(30 days, 4 x interval)`, so a weekly feed is not labelled abandoned between
its normal posts.

> Note: `last_item_at` only ever moves forward, and an empty value (no items
> yet) is never treated as stale.

### User overrides

The feed edit form can set a fixed interval and toggle adaptive polling. The
form shows the effective interval (the stored value raised to the floor) and
clamps a submitted value to the floor. The manual **refresh** button bypasses
the interval and the floor entirely (subject to the rate-limit guard below).

## Rate limits and politeness

Sites sometimes refuse a fetch with `429 Too Many Requests` (or `503` with a
retry hint). nanoflux treats this as **pacing, not failure**. None of this is
site-specific: it triggers on the response and the host, so any site that
behaves this way is handled the same.

Pacing decisions are logged so the behavior can be confirmed from logs alone:
a rate limit emits `feed rate limited` (Warn) with the host, status,
`retry_after` and `next_poll_at`; each poll pass emits a `poll cycle` (Info)
line with `feeds` (due after the floor filter), `floored` (held back by the
floor), `queued` (total items waiting in host queues), `hosts`, `fetched`,
`new_items`, `rate_limited`, `paced` and `next_wake`; and per-host skip/spacing
decisions emit `host cooling, skipping`, `host paced, skipping` and `host
spaced`, plus `next wake from deadline` or `wake deadline passed, retrying` for
the sleep decision, at Debug (`NF_LOG_LEVEL=debug`). Plugin-host limits log
`plugin rate limited` and `plugin request refused: host cooling`, which is the
shared cooldown in action.

### Feed URLs are canonicalized by the owning plugin

Some sites have a redirect-free URL shape the reader should store (the `www`
host, a canonical user path, a posts-only feed form). `Store.SetURLPolicy`
installs the plugin layer's per-URL rules, so feed create, feed edit and a
startup pass ask the owning plugin for the canonical shape via
`pluginapi.URLPolicy.CanonicalizeFeedURL`. A site with no plugin that owns its
URL is left untouched.

A site's anonymous feed may sit behind a ~1 request/IP/minute limit, and each
redirect hop spends one of those requests, so the plugin rewrites every URL to
the shape the site answers without a redirect (a short user path to its canonical
form, a bare user feed to its posts-only feed). Because a plugin owns these URLs,
discovery never
probes them either: the plugin derives the feed from the page URL with no
request (`Candidate.Derived`).

### Detecting a limit and how long to wait

`feedparse` recognizes `429`, or `503` carrying a retry hint, and derives the
wait from the standard headers, in order:

1. `Retry-After` (seconds or an HTTP date),
2. `x-ratelimit-reset` (seconds until the window resets).

If neither is present, it uses a default of **5 minutes**, and any value is
clamped to **at most 1 hour** so a bogus header cannot park a feed indefinitely.

### Per-feed backoff: `next_poll_at`

When a fetch is rate-limited, the feed's `next_poll_at` is set to
`now + wait`. `ListFeedsDue` treats that deadline as authoritative on its own:
a feed whose `next_poll_at` is in the future is **not due**, and — importantly —
a feed whose `next_poll_at` has passed **is due even if its normal interval has
not elapsed**. This prevents a short "retry in 60s" from being masked by a long
adaptive interval. A successful poll (or a `304`) clears `next_poll_at`.

The time-of-day scheduler above stores its planned fetch in the same column, and
`feeds.next_poll_scheduled` says which one it is: a scheduled deadline is not a
backoff (no retry badge, and a manual refresh may override it), whereas a
rate-limit deadline disables the refresh button.

### Per-feed poll floor

A feed's interval is also bounded below. `NF_POLL_MIN_INTERVAL` (default **1
hour**) is the smallest automatic interval any feed may use, and a plugin can
raise it for feeds it matches through `CapMinPollInterval` plus
`Meta.MinPollInterval` (a site whose anonymous endpoints are tightly limited).
The larger of the two wins.

The floor is enforced when the due list is read, not by a bulk rewrite of
`poll_interval_sec`: a feed whose stored interval has elapsed but whose floor has
not is held back, stays due, and the loop wakes at its floor deadline. Raising
the global value therefore applies to existing feeds at once. For a fixed-interval
feed, lowering it also takes effect at once, because the stored value was never
changed. An adaptive feed stores the interval it computes (already clamped to the
floor), so after a floor change it converges on its next cadence update. Saving a
feed in the editor clamps its stored interval to the current floor, so a new
value can never sit below it.

The floor covers automatic polls only. A rate-limit `next_poll_at` remains
authoritative (the host's own window may be shorter or longer), the time-of-day
scheduler never plans a fetch before the floor, and a manual refresh or "load
older items" still runs on demand. Adaptive polling uses the floor as its
minimum, keeping the historical 15-minute minimum when the global floor is `0`.

The floor is independent of per-host spacing below, and both mechanics apply: the
floor caps how often **one feed** may poll, while `NF_POLL_HOST_SPACING` caps how
often **any two feeds on the same registrable host** are fetched. A host with many
feeds still rotates them one spacing window at a time even when each feed is
individually held to the floor.

### Per-host queue, pacing, and fair rotation

Feeds are grouped by **registrable host** (all feeds on one domain are one host).
Each host has a persistent FIFO of due feed IDs that survives cycles:

- **Seeding.** An empty queue is filled with the host's due feeds sorted by due
  deadline ascending: `next_poll_at` when set, otherwise last poll (or creation)
  plus the effective interval. The most overdue feed is at the head, so a
  backlog drains before feeds that only just became due.
- **Appending.** While the queue is non-empty, a feed that becomes due is added
  to the tail, even if it is already overdue. A feed leaves the queue when it is
  polled and re-enters at the tail the next time it is due. This is what stops a
  fast feed from jumping ahead of the backlog.
- **Reconciling.** Each cycle drops queued feeds that are no longer due (polled,
  disabled, deleted, floor-held, rate-limited into the future, or moved to
  another host). If a host has nothing due, its queue is dropped.

The queue is in memory. On restart it is rebuilt from the current due set with
the same ordering. Three pacing rules then apply:

- **One host at a time.** A host's queue is drained sequentially, while
  different hosts run in parallel up to `NF_POLL_WORKERS`. This prevents
  bursting a single site. Hosts are started most-overdue first.
- **Default spacing.** Even a host that has never rate-limited the poller is
  spaced: after fetching one of its feeds, the next same-host fetch waits
  `NF_POLL_HOST_SPACING` (default **60 seconds**, matching the tightest
  anonymous per-IP window we know of). This stops a domain with many
  due feeds from firing them all in one cycle, which is what tends to trigger
  the first `429`. A single-feed host is never delayed, and the last item in a
  queue is fetched promptly. Set the variable to `0s` to disable; a learned
  rate-limit window always overrides the default.
- **Learned window.** When a host rate-limits a fetch, the poller remembers how
  long it asked to be left alone (`hostWindow`, floored at **60 seconds**) and
  records the next time the host may be hit (`hostNextHit`). Until that time,
  the host's queue is **not** drained, but it is left intact, so it resumes the
  moment the window clears.

The `NF_POLL_HOST_SPACING` floor is the poller's **30-second wake floor**: a
smaller configured value cannot make the loop revisit a host sooner.

Because the queue is FIFO, a host that can only be hit once per minute and has
twenty queued feeds drains them in order: each feed takes its turn instead of a
few winning every cycle.

### Waking at the right time

Because a paced host must be revisited promptly, the poller does not simply sleep
for the base interval. After each pass it wakes at the **earliest** of:

- the base interval (`NF_POLL_INTERVAL`), or
- the next moment a paced host becomes hittable, or
- the soonest planned `next_poll_at` (a scheduled time-of-day fetch or a
  rate-limit retry), or
- the soonest poll-floor deadline for a feed the floor held back,

floored at 30 seconds so a just-cleared backoff cannot make the loop spin. If a
deadline is already in the past by the time a pass finishes (another host's
spacing window landed a second earlier), the poller retries at that 30-second
floor rather than sleeping the whole base interval.

The result: a host with, say, twenty feeds and a 1-minute window refreshes them
all across roughly twenty minutes, continuously, instead of one per day.

### Admin polling health

The admin page's **polling** card shows whether the poller can keep up. A feed is
**behind** when it is healthy and its last poll is older than its own effective
interval, `max(poll_interval_sec, poll floor)` (a never-polled feed is measured
from its creation time), so a legacy 15-minute value is measured at the 1-hour
floor. Per host it shows:

- **demand/day**: the sum of every enabled feed's required polls per day
  (`86400 / effective interval`).
- **capacity/day**: what the host's effective spacing allows
  (`86400 / spacing`), including a learned rate-limit window.
- **clear**: the estimated time to drain the host's current **healthy** backlog
  at that spacing.

A feed whose last poll failed is reported separately instead of as behind,
because the poller does reach it and it will keep erroring: the card counts
**failing** feeds (non-rate-limit errors) and **cooling** feeds (waiting out a
rate-limit backoff) in the summary, and shows a **failing** column per host.
Failures still count toward demand, but not toward the backlog or its clear
estimate. The cause is classified from the stored error text (rate limit, HTTP
5xx, HTTP 4xx, network, other); see "Feed errors" below.

When demand exceeds capacity, the host is marked **overloaded**. That is the
permanent-lateness signal: the backlog cannot drain until feeds are removed from
that host or their intervals are lengthened. A large backlog with demand below
capacity is only a transient catch-up, for example after downtime. Active 429
cooldowns are not included in the estimate.

The **feed errors** card lists every enabled feed whose last poll failed, grouped
by cause in this order: rate limited, server errors (5xx), client errors (4xx),
network/connection, other. Each group is ordered oldest failure first and shows
the feed, its owner, host, last poll time, and the stored error text; a
rate-limited row also shows its retry deadline. Rate limits are pacing rather
than a broken feed, so the poller handles them and nothing needs doing.
Classification is best-effort from `feeds.last_error`; an unrecognized plugin
message falls into "other".

### The manual refresh button

The refresh button and its handler respect a **rate-limit** `next_poll_at`. While
a feed is cooling, the row shows a **"rate limited · retry in …"** badge and the
button is disabled; a click during the window is a no-op rather than another
request. A *scheduled* deadline (`next_poll_scheduled`) is not a backoff, so the
button stays enabled and a manual refresh overrides the plan.

A collection's **refresh all** button is a bulk queue rather than a bulk fetch.
It marks every eligible member feed due (`next_poll_at = now`, marked as
scheduled so it does not look like a rate-limit backoff) and wakes the poller;
the poller then fetches them with its normal per-host spacing and shared
rate-limit cooldown. Paused feeds and feeds already inside a rate-limit window
are left alone, and the button's status line reports how many were queued and
skipped. Nothing is fetched inside the request, so a large auto collection cannot
burst one site in a single click.

### Errors are explained

If a discovery probe hits a limit, that reason is surfaced
to the user (e.g. *"the site is rate-limiting requests (HTTP 429) — wait a bit
and try again"*) instead of a misleading "no feed found". Raw fetch URLs never
leak into user-facing messages.

### Plugins

Plugins never see raw networking. Their `Host.Do` calls go
through the host, which applies the same User-Agent and timeout policy and
inspects every response for limits, cooling the request host. A plugin that
cannot avoid a limit returns a `RateLimit`, and the poller applies exactly the
backoff described above.

The plugin host and the poller share **one** cooldown instance (wired in
`cmd/server/main.go`): a limit seen by either paces both, so a feed fetch and a
plugin's auxiliary request cannot trip the same host twice in a row. The default
spacing above and the per-feed floor are poller-only; neither blocks a plugin
request. A plugin's `Host.Do` calls are still paced by the learned cooldown.

### Ownership is derived, not locked

A feed served by a plugin records the owning plugin's name
(`feeds.plugin_name`). That name is bookkeeping and display only: fetch routing
always matches the feed URL against the loaded plugins. At startup the plugin
system re-derives every stored feed's owner against the plugins that actually
loaded:

- A feed whose URL matches a loaded plugin is adopted (or kept).
- A feed whose URL matches no loaded plugin has its owner cleared and falls back
  to the **generic parser**; it is not disabled. This is why there is no reset
  button: removing, renaming, or swapping a plugin is handled on the next
  launch.
- A feed a previous build parked for a missing plugin
  (`plugin not loaded: <name>`) is re-enabled once. A feed the user **paused by
  hand** is never resumed.

The admin plugins card shows, per loaded plugin, the domains and distinct feed
URLs it currently matches. That is the debug view for ownership, including a
plugin that matches only part of a shared domain (a URL path or query shape).

## Putting it together: one poll cycle

A pass applies these steps, in order:

1. **Stored interval or explicit deadline.** `ListFeedsDue` returns feeds whose
   `poll_interval_sec` elapsed, or whose `next_poll_at` (a rate-limit retry or a
   clock-aligned schedule) has passed.
2. **Per-feed floor.** `applyPollFloor` drops a feed whose own floor has not
   elapsed (`last poll + effective floor`) and wakes at the soonest held-back
   deadline. A feed due by an explicit `next_poll_at` is exempt.
3. **Host grouping and queue reconciliation.** `groupByHost` groups the survivors
   by registrable host. Each host keeps a persistent FIFO of due feed IDs: IDs
   that are no longer due are dropped, an empty queue is seeded most-overdue
   first, and newly due feeds are appended to the tail.
4. **Host order.** Hosts are serviced in the order of their queue head's due
   deadline, so the host with the most overdue feed starts first.
5. **Drain.** `pollHost` pops the head of each host queue, fetches it, then sets
   the host's next allowed time from `max(default host spacing, learned
   rate-limit window)` and stops if anything remains. Different hosts run in
   parallel up to `NF_POLL_WORKERS`.

A feed can therefore be held by its own floor, by its position in the host
queue, by its host's spacing, or by a learned 429 window. The most restrictive
one wins for that cycle; the next wake is the earliest of them, capped at
`NF_POLL_INTERVAL` and floored at 30s.

### Example: the backlog of 44

Forty-four feeds are already past their effective interval when the poller
starts. They are spread over a few hosts.

- On the first pass, each affected host's queue is empty, so it is seeded with
  that host's due feeds sorted by due deadline. The 44 overdue feeds are at the
  heads of their queues; a feed that is only just due is behind them.
- Hosts are serviced most-overdue first. Each host drains one feed per spacing
  window.
- Feeds that become due while the backlog is draining are appended to their
  host's tail. They do not jump the 44 already waiting.
- A feed leaves the queue when it is polled and re-enters at the tail the next
  time it is due.
- If a host's demand exceeds what its spacing allows, the backlog still cannot
  drain faster; the admin card marks that host overloaded.

### Example: 62 reddit feeds

With `NF_POLL_MIN_INTERVAL=1h`, the reddit plugin declaring 1h, and
`NF_POLL_HOST_SPACING=60s`:

- Each feed is due only after its own last poll is at least 1h old (step 2).
  The plugin floor keeps that true even if the global value is lowered.
- `reddit.com` is one host with one FIFO. It is seeded with all due reddit feeds,
  most overdue first, then one feed is fetched per spacing window (step 5).
- The loop wakes 60s later, re-reads the due list, and pops the next feed from
  the same queue. A subreddit that becomes due again is appended to the tail.
- Result: at most 60 reddit requests per hour, one per minute, so each of the 62
  feeds refreshes a little over hourly. The floor stops one subreddit from
  spending the host's budget; the queue and spacing stop the 62 from bursting
  together.
- If reddit returns `429` with `Retry-After: 600`, that feed gets
  `next_poll_at = now + 10m`, the host learns a 10m window, and every reddit feed
  waits for it. The 10m retry is allowed even though the feed floor is 1h: the
  host's own window is authoritative.

### Example: a feed below the floor

A feed that predates the change has `poll_interval_sec = 900` and was last polled
20 minutes ago, with a 1h effective floor.

- `ListFeedsDue` includes it, because its 900s interval elapsed.
- `applyPollFloor` drops it and moves the wake to `last poll + 1h`, 40 minutes
  away. Its host queue does not include it until then.
- The pass at that time fetches it. Nothing was written to the database.
- If the admin later sets `NF_POLL_MIN_INTERVAL=15m`, that feed can use its
  stored 900s again without an edit; an adaptive feed converges when its next
  poll brings new items, and saving the feed writes the then-current floor.

### Example: a daily poster

An adaptive feed posts every day at 15:00 UTC, has a 1h floor and a 24h interval,
and was polled at 14:30.

- `preferredFetchTime` sees the 15:00 cluster, so `scheduleNextPoll` plans 15:05
  plus up to 10 minutes of jitter.
- The floor is `last poll + 1h` = 15:30, so a 15:02 target is bumped to 15:30.
- The interval deadline is the next day at 14:30, so the feed is still fetched
  that afternoon instead of up to a day late.
- A poll at 14:55 plans tomorrow's occurrence; the floor does not change that.

### Example: two hosts

Host A has one feed and host B has ten, both with 1h floors, and
`NF_POLL_WORKERS=4`.

- Both host queues are reconciled in the same pass and run in parallel.
- Host A's single feed is never delayed by spacing, because it is the last item
  in its queue.
- Host B fetches one feed, then waits 60s; its queue drains one item per window,
  and feeds that become due meanwhile are appended to the tail.
- A slow or 429-ing host B does not stop host A: the hosts are independent, and
  the wake is the earliest deadline across them.

## Failures and their effects

| Outcome | What nanoflux does |
| --- | --- |
| `304 Not Modified` | Records the poll time, clears backoff, recomputes the time-of-day schedule, stores nothing |
| Success with items | Stores new items, records `ETag`/`Last-Modified`, clears backoff, adjusts the interval (clamped to the floor) |
| Rate limit (`429` / hinted `503`) | Sets `next_poll_at`, learns the host window, records a `last_error`; the feed is not treated as broken |
| Permanent failure (plugin classifier) | Pauses the feed (`enabled = 0`) with a `disabled_reason`, clears `last_error` and any deadline; `ListFeedsDue` skips it until the user re-enables it |
| Other HTTP error (`4xx`/`5xx`) | Records `last_error`; retried on the feed's normal interval |
| Parse error (not a feed) | Records `last_error`; retried on the normal interval |

`last_error` is shown as a **"last poll failed"** badge on the author page's
feed card. It is distinct from the amber **stale** badge ("no new posts in a
while"), which is not a failure. A paused feed shows its `disabled_reason`
instead; a manual refresh still makes one request, so the user can check whether
a permanent condition has cleared before re-enabling the feed.

## Item categories

Feeds carry context that surfaces without any site-specific code. Categories are
normalized at parse time from:

- each RSS/Atom `<category>` value (gofeed prefers the atom `label`),
- each item author name (a leading slash is dropped).

One feed therefore gives each item its section as a category and its poster as
the author; another gives the destination section. Plugins that know a post's
origin should also use the conventional post-kind labels: `reblog` when the
item reposts another author's post, and `self-reblog` when it reposts the same
author's earlier post (never both).

The host adds a reserved media-type convention at ingest, without any
site-specific code: `type:image`, `type:video`, `type:audio` and `type:text`.
A post may carry more than one (a video with a long write-up is `type:video`
and `type:text`). The labels come from the item's enclosures, media elements in
its content (`<img>`, `<picture>`, `<video>`, `<audio>`, and an embedded-player
`<iframe>`), a direct media link, and the amount of visible prose (`type:text`
at roughly 1200 characters). A thumbnail alone does not make something an image
post. Plugins that resolve media the host cannot see, such as an embed a plugin
only renders at view time, add the same labels themselves. A feed that publishes
its post type as a category (imaglr and BDSMLR RSS both emit
`<category>image</category>`) has that bare word folded onto `type:image` rather
than stored as a second tag. Because the labels
are ordinary categories, they work with the tag filter, saved views and author
allow/block rules: hiding `type:video` keeps video posts out of a list.

Every category is canonical: Unicode NFC, trimmed, no leading slash, internal
whitespace collapsed, and lowercase. A tag is an identifier, not display text,
so `R/Cats`, ` r/cats ` and `/r/cats` are the same tag. The same normalizer
(`internal/tagnorm`) runs on filter values and saved-view params, which is why a
user can type `R/Cats` in a filter and still match. Categories are stored
newline-joined in `items.categories` (schemaV36) and refreshed on re-poll, so an
item already stored gains them without a re-fetch. They power the scoped
show/hide tag filter (and are available to plugins via
`pluginapi.Item.Categories`); the former ingest filter-rule system was removed
for a clean reimplementation.

## Pagination ("load older items")

A feed may advertise a next page via a feed-level `rel="next"` link or a
`page=`-style query. The first poll records that cursor. The feed's page and its
settings panel both show a **"load older items"** button which walks up to 5
pages per click (bounded so an unbounded history cannot stall the request)
until the history is exhausted. A request from the feed page carries the page's
current tab/sort/filters and the response out-of-band swaps the item list, so
the newly loaded entries appear without a reload. Routine polls never touch the
cursor, so they cannot clobber an in-progress backfill.

## Configuration

| Variable | Default | Effect |
| --- | --- | --- |
| `NF_POLL_INTERVAL` | `15m` | The poller's base wake interval (a ceiling; dynamic wakes can be sooner) |
| `NF_POLL_MIN_INTERVAL` | `1h` | Smallest automatic per-feed poll interval. A plugin may require a longer floor for its feeds. `0s` removes the global floor; the adaptive minimum stays 15m |
| `NF_POLL_WORKERS` | `4` | Concurrent fetches across *distinct hosts*; a single host's feeds are serial |
| `NF_POLL_HOST_SPACING` | `60s` | Minimum spacing between two fetches to the same host, even before it rate-limits. `0s` disables; floored at 30s by the wake floor |
| `NF_USER_AGENT` | `nanoflux (<repo URL>)` | Outbound User-Agent for fetching and discovery; set a contact URL for a large instance |

Per-feed interval and adaptive polling are set in the feed edit form. The global
minimum is a floor from `NF_POLL_MIN_INTERVAL`; a plugin's floor wins over it for
its own feeds. The floor and the host spacing are independent: the floor limits
one feed, the spacing limits a whole registrable host, and both apply.

## Rules the code must keep

These are the traps behind the mechanics above.

- `ListFeedsDue` gates `next_poll_at` independently of `poll_interval_sec`. Do
  not recombine the two conditions with `AND`.
- The per-feed floor is composed once: `feedFloorSec` is the floor for every
  feed, and `adaptiveFloorSec` is `max(adaptiveFloor (900), feedFloorSec)`, used
  by `adaptiveInterval`. Do not hardcode 900 again.
- `poller.SetMinPollInterval` receives the composed resolver.
  `httpapi.Server.pollFloorSec` composes the same values for create and edit, so
  every create path uses `defaultPollIntervalSec` and `applyFeedForm` uses
  `clampPollIntervalSec`. The feed form's minimum and the admin card read the
  same floor.
- `poller.scheduleNextPoll` runs on every successful poll, `304` included, and
  writes the plan into `feeds.next_poll_at`. Its constants are `scheduleBuffer`,
  `scheduleJitter`, `scheduleMinSamples` and `scheduleMinStrength` in
  `internal/poller/interval.go`. The target is
  `min(next occurrence, last_polled + poll_interval_sec)`, clamped up to
  `last_polled + poll floor` and jittered by `feedID mod scheduleJitter` so
  feeds that share an hour do not all fetch at once.
- `feedRow.Cooling()` and the `feedRefresh` handler must not treat a scheduled
  deadline as a backoff. `FeedStore.EarliestNextPollAt` seeds the wake so a
  planned fetch is hit near its target.
- `poller.pollDue` keeps `poller.queues`, a FIFO per host. `reconcileQueues`
  drops entries that are no longer due. `pollGroup` and `hostSpacing` stop a
  host after one fetch, and `minWake` floors the wake. Keep the last queued feed
  from being delayed.
- `feedparse` returns a typed `RateLimitError` for 429 and for 503 with a hint,
  deriving the window from `Retry-After` / `x-ratelimit-reset`.
- `buildAdminPoll` measures demand and behind-ness at
  `max(poll_interval_sec, floor)` and keeps failing and cooling feeds out of the
  backlog. Failures are classified from the stored text with
  `ClassifyFailureText`, because the typed error is not persisted.
- The poller and the plugin host share one cooldown (`hostCooler` in the poller,
  `plugin.Cooldown` wired in `cmd/server/main.go`). `Host.Do` is paced by the
  learned window but never by `hostSpacing`.

## Where this lives in the code

| Concern | File |
| --- | --- |
| Background loop, per-host FIFO queue, pacing, dynamic wake, `scheduleNextPoll`, `applyPollFloor`, `dueDeadline`, `feedFloorSec`, `MinPollSeconds` | `internal/poller/poller.go` |
| Adaptive interval, time-of-day detection (`preferredFetchTime`), stale thresholds | `internal/poller/interval.go` |
| Rate-limit detection, `Retry-After` / `x-ratelimit-reset` parsing | `internal/feedparse/ratelimit.go` |
| Generic fetch: conditional GET, parse, pagination cursor | `internal/feedparse/feedparse.go` |
| Host-mediated HTTP + rate-limit cooling for plugins | `internal/plugin/host.go`, `internal/plugin/cooldown.go` |
| Plugin poll floor (`CapMinPollInterval`, `Registry.MinPollInterval`) | `internal/plugin/registry.go`, `pluginapi/pluginapi.go` |
| Create/edit interval defaults and clamping, feed-form minimum | `internal/httpapi/server.go`, `internal/httpapi/web.go` |
| Polling health card (effective interval, demand vs capacity) | `internal/httpapi/admin.go` |
| Feed errors card and stored-error classification | `internal/httpapi/admin.go`, `internal/feedparse/failure.go` |
| Ingest cross-feed key pass and dispatch to plugins | `internal/plugin/dispatch.go`, `internal/feedparse/feedparse.go` |
| Per-URL site rules (canonical shape, feed token) from plugins | `internal/plugin/urlpolicy.go`, `internal/store/domain.go` |
| `next_poll_at` / `next_poll_scheduled` storage, `ListFeedsDue`, `EarliestNextPollAt` | `internal/store/feed.go`, `internal/store/queries/feeds.sql` |
| Poll policy configuration (`NF_POLL_*`) | `internal/config/config.go` |
