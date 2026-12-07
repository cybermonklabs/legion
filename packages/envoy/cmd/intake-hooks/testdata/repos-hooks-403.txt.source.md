Captured: a real answer of GitHub's REST API to the pod's GitHub App, which holds no `repository_hooks` permission.

# repos-hooks-403.txt

- Command: `gh api -i repos/cybermonklabs/legion/hooks`, run in the pod as its GitHub App (gh exited 1 and printed `gh: Resource not accessible by integration (HTTP 403)` on its standard error, which is not in the file).
- Time: 2026-12-07T11:20:48Z (`date -u +%FT%TZ` just before the call; the answer's `Date` header is `Mon, 07 Dec 2026 11:20:48 GMT`).
- What it holds: `HTTP/1.1 403 Forbidden`, `X-Accepted-Github-Permissions: repository_hooks=read` (the permission the read needs), the rate-limit headers of the resource it counted against (`X-Ratelimit-Resource: webhook_deliveries`, limit 500), and the body `{"message":"Resource not accessible by integration","documentation_url":"https://docs.github.com/rest/repos/webhooks#list-repository-webhooks","status":"403"}`.
- Form: gh's own output, byte for byte: the status line ends in `\n`, each header line in `\r\n`, then an empty `\r\n` line and the body with no newline at its end.

## Redactions

None: the file is gh's output byte for byte.
