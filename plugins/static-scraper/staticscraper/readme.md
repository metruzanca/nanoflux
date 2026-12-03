# static-scraper

Scrape a server-rendered listing page into a feed with CSS selectors. Use it for
a site that has no usable RSS feed and puts everything on the first page, with
no login form, no JavaScript rendering, and no pagination.

Rules are configured once on the plugin's settings card in the admin panel and
apply to every matching page on the instance.

## Configure a site

Paste a JSON ruleset into the **sites** setting:

```json
{
  "sites": [
    {
      "domain": "example.com",
      "path_prefix": "/blog",
      "item": "article.post",
      "title": "h2 a",
      "link": "h2 a",
      "summary": ".post-body",
      "image": "img.cover",
      "date": "time",
      "date_layout": "2006-01-02",
      "feed_title": "Example blog",
      "home_url": "https://example.com/blog",
      "categories": [".tags a"],
      "headers": {
        "Cookie": "session=abc123",
        "Referer": "https://example.com/blog"
      }
    }
  ]
}
```

Then add the listing page URL as a feed. A rule for `example.com` also matches
subdomains such as `www.example.com`, unless `path_prefix` narrows it. When more
than one rule matches, the first one in the array wins.

## Fields

| Field | Required | Meaning |
| --- | --- | --- |
| `domain` | yes | Host to claim, with or without a scheme. Also matches subdomains. |
| `path_prefix` | no | Only claim paths starting with this prefix. Empty claims the whole domain. |
| `item` | yes | Selector for one row. Each match becomes an item. |
| `title` | no | Item title. Defaults to the row's text. |
| `link` | no | Item link. Defaults to the row's first `href`. |
| `summary` | no | Item body. Defaults to the selected element's inner HTML. |
| `image` | no | Item thumbnail. Defaults to `src`, then `data-src`, then `data-original`. |
| `date` | no | Publish date. A `<time>` element's `datetime` is preferred over its text. |
| `date_layout` | no | Go time layout, for example `2006-01-02`. Without it, common layouts are tried. |
| `feed_title` | no | Feed title. Defaults to the page title, then the hostname. |
| `home_url` | no | Feed home page. Defaults to the page origin. |
| `categories` | no | Selectors whose text becomes item tags. |
| `headers` | no | Extra request headers, notably `Cookie` and `Referer`. |

## Selectors

Each selector accepts an optional suffix:

| Suffix | Result |
| --- | --- |
| `::text` | The element's text content. |
| `::html` | The element's inner HTML. |
| `::attr(name)` | The named attribute. |

Without a suffix, each field uses its natural extraction: title and categories
use text, link uses `href`, summary uses inner HTML, image uses `src`, and date
uses the `datetime` attribute then the text.

Relative links and images are resolved against the page URL. Relative `href`,
`src`, and `srcset` values inside a summary are resolved too, so the stored body
works when it is read later.

## Identity

An item's identity is its absolute link. A page whose rows have no link needs a
stable link selector or its items may be treated as new when the page text
changes. If no link is available, the plugin hashes the title, date, and excerpt.

## Headers

`Cookie` and `Referer` are sent with the page request. `Referer` defaults to the
page URL. The User-Agent is fixed by the host and cannot be changed per site.

## Limits

- Only server-rendered HTML is read. Content that needs JavaScript is invisible.
- Only the first page is read; there is no pagination.
- Images load through nanoflux's image proxy without the rule's `Cookie` or
  `Referer`, so an auth-gated image may not display.
- Rules are instance-wide and admin-only.
- A broken ruleset keeps the last valid rules and logs the parse error.
