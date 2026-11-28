# Security policy

nanoflux is a self-hosted reader intended for a private network. The threat
model and the deployment assumptions are in the [README](README.md#security-and-threat-model).

## Reporting a vulnerability

Please report security issues privately through GitHub's security advisory
feature:

https://github.com/metruzanca/nanoflux/security/advisories/new

Do not open a public issue for a vulnerability. Include the version or commit,
a description, and a minimal reproduction. I will acknowledge it as soon as I
can and coordinate a fix and disclosure.

Non-sensitive hardening suggestions and ordinary bugs can go in the issue
tracker.

## Supported versions

The project is pre-1.0. Fixes land on `main`; there are no long-lived release
branches yet. If you self-host a tagged release, upgrade to the newest tag.

## Scope notes

- **Plugins are trusted executables.** A plugin runs with the server's
  privileges. A malicious or compromised plugin is not a vulnerability in
  nanoflux itself; audit plugins before installing them.
- **The expected deployment is private.** A reverse proxy on a LAN, NAS, or
  Tailscale network is the target. Exposing the app directly to the public
  internet broadens the attack surface beyond what the project is designed for.
- **Set `NF_TRUST_PROXY=1` only behind a proxy you control.** When it is off,
  forwarded headers are ignored on purpose.

## Implementation invariants

These properties are what the code must keep. A change that breaks one is a
security regression even if it is not a reportable vulnerability.

- **First account and signup.** There is no admin env var and no default
  account. `Server.allowSignup` opens signup only while `CountPersistent()==0`
  (checked before the `allow_signup` setting, so a settings read error cannot
  lock out a fresh install), or when the admin has enabled it. The first signup
  runs `UserStore.CreateFirstAdmin`, which promotes the account in the same
  transaction and flips `allow_signup='0'`; a concurrent second signup simply
  becomes a normal user. Recovery is the CLI (`nanoflux user create --admin`,
  `user set-admin`).
- **Usernames are canonical lowercase.** `UserStore.Create` and
  `CreateFirstAdmin` store `tagnorm.Username(name)` (trimmed, NFC, lowercase),
  and `ByUsername` applies the same transform, so login and the API are
  case-insensitive. `Store.NormalizeData` lowercases existing accounts and
  aborts startup when two of them collide instead of renaming one.
- **Ingest sanitizer.** `internal/sanitize.HTML` (bluemonday, raster-only media,
  no script/style/iframe/svg/event handlers/js URLs) is applied at the store
  write boundary: `ItemStore.Upsert` (covers feed summaries, plugin items and
  saved pages) and `ItemStore.SetContent` (enriched bodies). Item bodies are
  still rendered with `templ.Raw`, so the sanitizer is the only thing keeping
  feed HTML inert. Do not add a write path that stores an item body without
  going through these methods.
- **SSRF guard.** `internal/safedial.Client` refuses non-public addresses and
  dials the resolved IP itself (DNS-rebinding safe). It backs the poller client
  (hence plugin `Host.Do` and `imagecache`) and the httpapi client (discovery,
  oEmbed, avatars, icons, `/img`). Do not construct a bare `http.Client` for a
  user-supplied URL. `NF_ALLOW_PRIVATE_FETCH=1` is the LAN opt-out, read per
  client construction.
- **CSRF.** `csrfMiddleware` requires `hex(sha256("nanoflux-csrf:"+session))` on
  unsafe methods, from `X-CSRF-Token` (htmx/fetch, set in `app.js` from the
  `<meta name="csrf-token">`) or a `csrf_token` hidden field (`@csrfField()`).
  Exempt: `/login`, `/signup` and `/api/` (Bearer). Every new authenticated
  plain `<form method="post">` needs `@csrfField()`; htmx forms are covered by
  the header.
- **CSP and no inline JS.** `securityHeaders` sets a strict CSP plus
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
- **Error text.** Fetch failures are shown through `feedPreviewError`
  (categorized, never the URL or raw error); the underlying error is logged with
  the URL (`feed preview failed`, poller `poll feed`). Do not return
  `err.Error()` to a user.
