# UI conventions

Server-rendered templ plus htmx, with no inline JavaScript. These are the conventions that keep the fragments, forms and vendored controls working.

## htmx error fragments

htmx 2.x does not swap `4xx`/`5xx` response bodies by default. `app.js`
(loaded by `views_layout.templ`) installs a global `htmx:beforeSwap` listener
that sets `shouldSwap = true` for any `status >= 400`, so error fragments
actually render. Do not remove or narrow that listener; every form and fragment
handler in the app relies on it.

`event.detail.successful` remains `false` on `4xx`/`5xx`, so `hx-on::after-request`
handlers that close dialogs on success (`if (event.detail.successful) ...`)
leave the dialog open on error, which is what lets the user read the message.

## Destructive controls

Every delete control (feed, author, reading list, collection, saved view) is a `type="button"` action, never a submit button, so pressing Enter saves the surrounding form instead of deleting:

- The button carries `data-post-action="/resource/{id}/delete"` and `data-confirm`, handled by `postAction` in `app.js`.
- Its label names the object it removes.
- The optional remote deletion is a sibling checkbox named `delete_remote_<id>` and is pulled in with `data-include`.
- No destructive control calls the browser's `confirm()`. `data-confirm` opens the shared in-app `#confirm-dialog` through `confirmDialog`, and `hx-confirm` is bridged to the same dialog by an `htmx:confirm` listener, because a browser can silently suppress a native dialog while the page is not the focused document.

htmx actions inside a panel (refetch, refresh now, load older) carry `hx-params="none"` so clicking them does not submit the panel form.

## Topbar and mobile menu

The topbar center holds unread, search, authors and collections. The user menu
holds history, favorites, bookmarks, feeds, domains, lists, stats, admin and
settings.

On mobile the whole nav collapses behind the hamburger. The expanded panel starts
with a mobile-only favorites and bookmarks button row, then the center links,
then the add menu and user menu. The user-menu favorites and bookmarks entries
carry `mobile-menu-duplicate` and are hidden under 720px so they appear once, as
the top buttons.

## Appearance

Per-user display preferences live in the settings "appearance" card and are
stored on `users` (schemaV43), rendered server-side into the topbar and
`<html>`:

- `users.hide_unread_counts` hides the numeric unread/authors badges in the
  topbar. `basePage` adds `class="hide-counts"` to `<body>` when set (CSS hides
  `.nav-count`), and `app.js`'s `refreshNavCounts` no-ops while that class is
  present so the client badge refresh cannot recreate a hidden badge.
  `settingsAppearanceUnreadCounts` (`POST /settings/appearance/unread-counts`).
- `users.hide_unread_nav` moves the `unread` nav item into the user menu.
  Because that changes shared topbar markup rather than a settings fragment,
  `settingsAppearanceUnreadNav` (`POST /settings/appearance/unread-nav`)
  responds with `HX-Refresh: true` so htmx reloads the page.
- `users.grid_max_columns` (2..6, default 2) caps grid display columns. It is
  emitted on `<html>` as `--grid-columns` (both via `basePage`); app.css uses
  `repeat(var(--grid-columns, 2), ...)`. `store.ClampGridColumns` is the
  canonical clamp. `settingsAppearanceGridColumns`
  (`POST /settings/appearance/grid-columns`) rejects out-of-range values.
- `users.show_tag_cloud` (schemaV66, default off) enables the collapsible tag
  cloud on author pages. `settingsAppearanceTagCloud`
  (`POST /settings/appearance/tag-cloud`) toggles it. The cloud reuses the
  author's existing tag-count query, drops reserved `type:*` media labels, and
  links each tag to the current author list with a `show`/`all` tag row.
- Theme and accent color (`users.theme`, `users.accent_color`) were re-homed
  into the same appearance card but keep their existing routes
  (`POST /settings/theme`, `POST /settings/accent`); their handlers render the
  card's per-control sub-fragments (`appearanceTheme`/`appearanceAccent`).
  `views_settings.templ` no longer has standalone theme/accent cards.

## Combo boxes and controls (shadcn-templ)

Single- and multi-select form fields use copied shadcn-templ components, so long
option lists are searchable. See
[`vendored-web-components.md`](vendored-web-components.md) for the
full guide (regeneration, adding components, gotchas). The invariants that bite:

- Component source lives in `internal/web/ui` (pinned shadcn-templ
  `v2.0.0-beta.16`). The Tailwind output
  (`internal/web/static/shadcn.css`), the hashed JS bundle, `_templ.go` files and
  `internal/web/ui/scripts_bundle.go` are generated and committed. Run
  `mise run gen` and `mise run ui:gen` after changing components, then commit
  the outputs. Runtime and the Docker build never need node or Tailwind.
- Use the uncontrolled props: `DefaultValue`, `DefaultValues`,
  `DefaultChecked`. The controlled props (`Value`, `Values`, `Checked`) make
  the JS wait for an owner update and ignore the user.
- The components render their own hidden native inputs, so normal form submits
  and htmx see the expected field values. Field-level htmx attributes go on the
  wrapper via `comboFieldAttrs` (`views_combo.templ`), which adds
  `hx-disinherit="*"`, a `from:` trigger on the hidden input, and `hx-include`
  for the field. Do not put htmx attributes on the text input.
- Components self-initialize through their MutationObserver, including markup
  cloned by `app.js` or injected with `fetch` + `innerHTML`. Keep
  `htmx.process` for htmx attributes only.
- The home pinned-collection list is plain server markup reordered by
  `static/home-reorder.js`, not a component with an imperative renderer.
- Popups are portaled into the nearest `<dialog>` by `static/shadcn.js`, because
  a body-portaled popup would render behind a native modal dialog.
- Tailwind preflight is intentionally not imported. `app.css` keeps the page
  base and scopes its generic form rules with `:not([data-slot])`. Do not
  remove those guards or shadcn controls will inherit the app button/input look.
- For a plain fixed-set choice where search adds nothing, prefer the custom pill
  picker (`PickerControl` in `views_items.templ`); see `/settings` home screen.
