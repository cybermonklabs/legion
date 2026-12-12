Not captured: built from GitHub's REST reference page "List repository webhooks" (https://docs.github.com/en/rest/repos/webhooks#list-repository-webhooks, read 2026-12-07 from 11:26:19Z to 11:28:17Z), since no account a pod holds reads a repository's hooks: each answers 403 naming `repository_hooks=read` (repos-hooks-403.txt; dispatch://INFRA-8436 asks for the grant).

# repos-hooks-2.json

The second and last page of `GET /repos/{owner}/{repo}/hooks`, after repos-hooks-1.json, whose note gives the page's source. This page's hook delivers to another address than intake's.

## Form

The file is the answer's JSON body alone. Its status line and headers:

```http
GET /repos/octocat/Hello-World/hooks?per_page=1&page=2

HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
Link: <https://api.github.com/repositories/1300192/hooks?per_page=1&page=1>; rel="prev", <https://api.github.com/repositories/1300192/hooks?per_page=1&page=1>; rel="first"
```

No `rel="next"`: the list ends here. A last page's `rel="prev"` and `rel="first"` are the form of the real page 2 captured in internal/intake/github/testdata/head-two-pages-check-runs-page-2.txt.

## Where each part comes from

- The hook: the page's example hook (as in repos-hooks-1.json), with its own `config.url`, `https://example.com/webhook`, an address that is neither the relay's nor the receiver's. Its `id` is 12345679, one above the page's 12345678, and its `url`, `test_url`, `ping_url` and `deliveries_url` name that id, so the two pages hold two hooks; every other value is the page's.

## Redactions

None; the changed values are named above.

## Local fake's page order

The shared handler in `../internal/hookstest` serves this body first and `repos-hooks-1.json` second for `octocat/Hello-World`, with its own `Link` headers.
The body bytes stay unchanged.
The receiver-addressed hook is on page 2 so a reader that stops after the first page loses it.
