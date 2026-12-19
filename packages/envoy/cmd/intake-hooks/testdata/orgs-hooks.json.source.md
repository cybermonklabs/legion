Not captured: taken from GitHub's REST reference page "List organization webhooks" (https://docs.github.com/en/rest/orgs/webhooks#list-organization-webhooks, read 2026-12-07 from 11:26:20Z to 11:28:18Z), since no account a pod holds reads an organization's hooks: each answers 403 naming `organization_hooks=read` (orgs-hooks-403.txt; dispatch://INFRA-8436 asks for the grant).

# orgs-hooks.json

The one page of `GET /orgs/{org}/hooks`. Its hook delivers to the relay.

## Form

The file is the answer's JSON body alone. Its status line and headers:

```http
GET /orgs/octocat/hooks

HTTP/1.1 200 OK
Content-Type: application/json; charset=utf-8
```

No `Link` header: one page.

## Where each part comes from

- The hook: the page's own example response (Status: 200), an `Org Hook` (`org-hook`) with every field the page gives (`id`, `url`, `ping_url`, `deliveries_url`, `name`, `events`, `active`, `config`, `updated_at`, `created_at`, `type`), read from the page's data (`curl -fsSL 'https://docs.github.com/en/rest/orgs/webhooks?apiVersion=2022-11-28'`, whose copy `stat` dates 2026-12-07 11:28:18 UTC, the example under `props.pageProps.restOperations[0].codeExamples[0].response.example`) and as markdown (`curl -fsSL -H 'Accept: text/markdown' https://docs.github.com/en/rest/orgs/webhooks`, 11:26:20Z). One value is changed: `config.url`, the page's `http://example.com`, is `https://relay.example.invalid/webhook/github`, the relay's address as a test placeholder.

## Redactions

None; the one changed value is named above.
