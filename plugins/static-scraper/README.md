# static-scraper

A [nanoflux](https://github.com/metruzanca/nanoflux) external plugin for
server-rendered sites with no usable feed. It scrapes one listing page with CSS
selectors, configured per domain.

## Install

From a nanoflux checkout, build the module into its plugin directory:

```bash
cd plugins/static-scraper
GOOS=linux CGO_ENABLED=0 go build -o ../nanoflux-plugin-static-scraper .
```

The binary lands in `plugins/`, where nanoflux looks for plugins (`NF_PLUGINS_DIR`,
`/plugins` in the container). Restart nanoflux and open the plugin's settings
card on `/admin`.

## Configure

Add a JSON rule per site:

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
      "categories": [".tag"],
      "headers": {
        "Cookie": "session=abc123",
        "Referer": "https://example.com/blog"
      }
    }
  ]
}
```

Then add the listing page URL as a feed. See `staticscraper/readme.md` for the
full field and selector reference, also shown in the app's plugin docs modal.
