# static-scraper plugin notes

Implementation invariants for maintainers. The user-facing documentation is
`staticscraper/readme.md`.

- Rules are instance-wide plugin settings (`Configure`), not per-feed config.
  `Match` reads the parsed rules and never performs network I/O.
- A rule claims a domain and an optional path prefix. A bare domain also claims
  its subdomains. The first matching rule in configuration order wins.
- Invalid JSON keeps the last valid rules and records the parse error, so a bad
  admin save does not silently take every feed offline.
- Discovery returns the entered page URL as a `Derived` candidate. Do not fetch
  the page during discovery: the rule's `Cookie`/`Referer` belong to polling,
  and the page is the feed.
- Every outbound request goes through `Host.Do`, so the host still owns rate
  limiting, timeouts, and the User-Agent. Do not add raw network access for a
  per-domain User-Agent.
- Item identity is the absolute link. A row with no link hashes its title, date,
  and visible text; changing those fields can split an item into two rows.
- Relative URLs in a summary are resolved before storage, because the stored
  body is read outside the page's base URL.
- There is no pagination. This plugin is only for a page whose data is all
  present on the first fetch.
