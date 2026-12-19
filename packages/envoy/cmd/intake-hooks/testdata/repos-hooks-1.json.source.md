Not captured: taken from GitHub's REST reference page "List repository webhooks" (https://docs.github.com/en/rest/repos/webhooks#list-repository-webhooks, read 2026-12-07 from 11:26:19Z to 11:28:17Z), since no account a pod holds reads a repository's hooks: each answers 403 naming `repository_hooks=read` (repos-hooks-403.txt; dispatch://INFRA-8436 asks for the grant).

# repos-hooks-1.json

The first of two pages of `GET /repos/{owner}/{repo}/hooks`, split by `Link`; repos-hooks-2.json is the second. This page's hook delivers to the receiver.

## Form

The file is the answer's JSON body alone. Its status line and headers are here, since a fake GitHub that serves the page writes its own `Link` to its own address:

```http
GET /repos/octocat/Hello-World/hooks?per_page=1

HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
Link: <https://api.github.com/repositories/1300192/hooks?per_page=1&page=2>; rel="next", <https://api.github.com/repositories/1300192/hooks?per_page=1&page=2>; rel="last"
```

## Where each part comes from

- The hook: the page's own example response (Status: 200), a `Webhook` (`hook`) with every field the page gives (`type`, `id`, `name`, `active`, `events`, `config`, `updated_at`, `created_at`, `url`, `test_url`, `ping_url`, `deliveries_url`, `last_response`), read from the page's data (`curl -fsSL 'https://docs.github.com/en/rest/repos/webhooks?apiVersion=2022-11-28'`, whose copy `stat` dates 2026-12-07 11:28:17 UTC, the example under `props.pageProps.restOperations[0].codeExamples[0].response.example`) and as markdown (`curl -fsSL -H 'Accept: text/markdown' https://docs.github.com/en/rest/repos/webhooks`, 11:26:19Z). One value is changed: `config.url`, the page's `https://example.com/webhook`, is `https://receiver.example.invalid/webhook/github`, the receiver's address as a test placeholder (the inventory keeps a hook whose `config.url` is the relay's or the receiver's address, R12). The hook of repos-hooks-2.json keeps the page's own address.
- `per_page=1`: the page's `per_page` parameter, set so its two hooks take two pages.
- The `Link` header: GitHub's page "Using pagination in the REST API" (https://docs.github.com/en/rest/using-the-rest-api/using-pagination-in-the-rest-api, read 2026-12-07T11:26:21Z) gives the form, `<https://api.github.com/repositories/1300192/issues?page=2>; rel="next"` and so on, under `repositories/1300192`, which is octocat/Hello-World's id there; the real pages captured in internal/intake/github/testdata carry the same form (`rel="next"` and `rel="last"` on a first page).

## Redactions

None; the one changed value is named above.

## Local fake's page order

The shared handler in `../internal/hookstest` serves these two reference bodies in reverse order for `octocat/Hello-World`.
It serves `repos-hooks-2.json` first and this receiver-addressed hook on page 2, with its own `Link` headers.
The body bytes stay unchanged.
A reader that stops after the first page therefore loses a matching hook.
