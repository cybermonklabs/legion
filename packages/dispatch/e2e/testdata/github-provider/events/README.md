# Webhook bodies and delivery headers for repository, installation and authorization events

No body here is a live delivery, and no signature here proves who sent anything.
No authorized delivery record exists to read: the Dispatch App (`legion-envoy`, App 5341305) is not subscribed to `repository` events (`../app-config/apps-legion-envoy.live.json`), and its delivery log, `GET /app/hook/deliveries`, takes the App's own JWT, which no instruction names a broker secret for.

## Bodies

Each `*.provider-example.json` is a byte-for-byte copy of a payload example of octokit/webhooks, pinned at commit `aa80c24a3f55354465b8b1438d33dd5602956d0d` (its `main` when read, 2026-12-08T18:00:38Z):

```sh
git ls-remote https://github.com/octokit/webhooks refs/heads/main      # aa80c24a3f55354465b8b1438d33dd5602956d0d
curl -sS -o <file> "https://raw.githubusercontent.com/octokit/webhooks/aa80c24a3f55354465b8b1438d33dd5602956d0d/payload-examples/api.github.com/<event>/<action>.payload.json"
```

| Plan event | File | Source path under `payload-examples/api.github.com/` |
| --- | --- | --- |
| privatized | `repository.privatized.provider-example.json` | `repository/privatized.payload.json` |
| privatized | `repository.privatized.with-organization.provider-example.json` | `repository/privatized.with-organization.payload.json` |
| publicized | `repository.publicized.provider-example.json` | `repository/publicized.payload.json` |
| publicized | `repository.publicized.with-organization.provider-example.json` | `repository/publicized.with-organization.payload.json` |
| renamed | `repository.renamed.provider-example.json` | `repository/renamed.payload.json` |
| transferred | `repository.transferred.provider-example.json` | `repository/transferred.payload.json` |
| transferred | `repository.transferred.with-installation.provider-example.json` | `repository/transferred.with-installation.payload.json` |
| transferred | `repository.transferred.with-organization.provider-example.json` | `repository/transferred.with-organization.payload.json` |
| deleted | `repository.deleted.mutated.json` | **none published**: see below |
| installation coverage removed | `installation_repositories.removed.provider-example.json` | `installation_repositories/removed.payload.json` |
| installation coverage removed | `installation.deleted.provider-example.json` | `installation/deleted.payload.json` |
| installation coverage suspended | `installation.suspend.provider-example.json` | `installation/suspend.payload.json` |
| authorization revoked | `github_app_authorization.revoked.provider-example.json` | `github_app_authorization/revoked.payload.json` |

`repository.deleted.mutated.json` is **made by hand**: `jq '.action = "deleted"' repository/privatized.payload.json`.
octokit/webhooks has never held a `repository/deleted` example (`gh api 'repos/octokit/webhooks/commits?path=payload-examples/api.github.com/repository/deleted.payload.json'` lists no commit), and GitHub's REST description (`x-webhooks["repository-deleted"]`, commit `b92256ce`) gives its schema, `webhook-repository-deleted`, with no example: required `action` (`deleted`), `repository` and `sender`, and optional `enterprise`, `installation` and `organization`.
The mutated body keeps the privatized example's `repository` and `sender` and changes nothing else.

What the examples show, for the normalizer:

- `repository.privatized.provider-example.json` carries `repository.private` true but `repository.visibility` `"public"`, so a payload's `visibility` is no authority; the action is.
- `github_app_authorization.revoked` carries only `action` and `sender`: no `repository` and no `installation`. Its key is `sender.id`, the GitHub numeric user id.
- `repository.renamed` carries `changes.repository.name.from`; `repository.transferred` carries `changes.owner.from` (a `user` or an `organization`).
- An App's delivery carries `installation` (`renamed`, `transferred.with-installation`); the privatized and publicized examples have none.
- `installation_repositories.removed` lists `repositories_removed` (`id`, `node_id`, `name`, `full_name`, `private`); `installation.deleted` lists the installation's `repositories`.
- Every repository id in these bodies is octokit's example data (`186853002`, `186853261`, `1296269`), not a real repository of any Theorem account.

## Delivery headers: generated

Beside each body, `<body>.delivery-headers.generated.json` holds the headers of one delivery of that body, **all generated**:

| Header | Value | From |
| --- | --- | --- |
| `Content-Type` | `application/json` | GitHub's "Example webhook delivery" |
| `Content-Length` | the body file's byte count | computed |
| `User-Agent` | `GitHub-Hookshot/044aadd` | GitHub's "Example webhook delivery" |
| `X-GitHub-Event` | `repository`, `installation`, `installation_repositories` or `github_app_authorization` | the event |
| `X-GitHub-Delivery` | `00000000-3130-4000-8000-0000000000NN`, unique per file | generated |
| `X-GitHub-Hook-ID` | `100000001` | generated |
| `X-GitHub-Hook-Installation-Target-Type` | `integration` | an App's webhook, as `packages/envoy/internal/webhook/github.go:143-144` says |
| `X-GitHub-Hook-Installation-Target-ID` | `100000002` | generated, standing for an App id |
| `X-Hub-Signature-256` | `sha256=` and the HMAC-SHA256 of the body file's exact bytes | generated with the throwaway secret below |

GitHub's "Delivery headers" and "Example webhook delivery" are at https://docs.github.com/en/webhooks/webhook-events-and-payloads (read 2026-12-08T18:00:02Z).
The throwaway webhook secret is `linux-3130-throwaway-webhook-secret-not-for-production`; it was never a deployment's secret.
A test must send the body file's bytes unchanged for its signature to verify.
`repository.privatized.provider-example.delivery-headers.wrong-secret.generated.json` signs the same body with another throwaway secret (`linux-3130-another-throwaway-secret`), for the refusal row.
GitHub's signature covers the body alone, not `X-GitHub-Delivery`, `X-GitHub-Event` or the two target headers, so no header here says which App sent a delivery.

`../tools/mkevents.sh` copied the bodies from a scratch fetch of the pinned files, made the mutated body and wrote the 13 `delivery-headers.generated.json` files; its last loop recomputed each signature from the file and printed `signature ok` for all 13. The wrong-secret file was made after it, with `openssl dgst -sha256 -hmac 'linux-3130-another-throwaway-secret' -r repository.privatized.provider-example.json`.
That check shows only that each body file is the one its signature was made over.

## Fixtures for the listener's GitHub body projection tests

The signed rows in `e2e/github-bodies.multiprocess.e2e.ts` check that the listener stores a body
projection for pull requests, reviews, pushes, issues, issue comments, review comments and
sub-issue changes, and stores no body for the other events.
The rows use these sources:

- octokit's examples at the same pin, `aa80c24a`, as `packages/envoy/scripts/fixtures/github/recorded/` holds them: each put through the scrub command its `SOURCES.md` names, which replaces logins with `scrubbed-login-<n>`. The rows read them there, so one copy serves the Go tests and these rows: `pull_request-opened`, `pull_request-synchronize`, `pull_request-closed`, `pull_request_review-submitted`, `pull_request_review_comment-created`, `issue_comment-created`, `issues-opened`, `push` and `merge_group-checks_requested`.
- where octokit holds no example of what a row needs, a `jq` edit of one of those, kept here as `*.mutated.json`, made from `packages` with `R=envoy/scripts/fixtures/github/recorded` and the session id `S=01a0c3d4-5e6f-7a8b-9c0d-1e2f3a4b5c6d`:

| File | Command |
| --- | --- |
| `pull_request.edited.mutated.json` | `jq '.action = "edited" \| .changes = {"title": {"from": "An earlier title"}}' $R/pull_request-opened.json` |
| `pull_request.dequeued.mutated.json` | `jq '.action = "dequeued" \| .reason = "MERGE_CONFLICT"' $R/pull_request-opened.json` |
| `pull_request_review.submitted.head-moved.mutated.json` | `jq '.pull_request.head.sha = "9999999999999999999999999999999999999999"' $R/pull_request_review-submitted.json`: octokit's `review.commit_id` equals `pull_request.head.sha`, so a marker that took one for the other would pass on the example |
| `push.commits.mutated.json` | `$R/push.json` (a tag deleted: a zero `after`, no `head_commit`, no commits) as a push to `refs/heads/main` of three commits, after `5555…`, its third the `head_commit`, whose message's subject is on its second line, and a numeric `repository.pushed_at` (`1766199600`), as GitHub sends a push's |
| `issue_comment.created.session-id.mutated.json` | `jq --arg s "$S" '.comment.body = ("Please look, session " + $s + ".")' $R/issue_comment-created.json` |
| `issue_comment.created.session-after-lt.mutated.json` | `jq --arg s "$S" '.comment.body = ("Handed to <" + $s + "> for review.")' $R/issue_comment-created.json` |
| `issue_comment.created.session-past-cut.mutated.json` | `jq --arg s "$S" '.comment.body = (("x" * 2100) + " session " + $s)' $R/issue_comment-created.json`: the id lies past rune 2,048, where the payload's capped body ends |
| `issue_comment.created.emoji.mutated.json` | `jq --arg s "$S" '.comment.body = ((([128578] \| implode) * 1000) + " session " + $s)' $R/issue_comment-created.json`: a thousand astral characters (U+1F642) before rune 2,048 |
| `sub_issues.sub_issue_added.mutated.json` | `jq '{action: "sub_issue_added", sub_issue_id: 1000009, sub_issue: (.issue \| .number = 2 \| .id = 1000009 \| .title = "A sub-issue" \| .html_url \|= sub("/1$"; "/2")), sub_issue_repo: .repository, parent_issue_id: .issue.id, parent_issue: .issue, repository, sender}' $R/issues-opened.json`: octokit holds no `sub_issues` example at the pin, so the parent is the opened issue and the sub-issue a copy of it numbered 2, in the same repository. The `parent_issue_added` row writes that action over it |

The large push of row EB-C2, past the hub's 1 MiB max payload, is not a file: `largePush` in `e2e/github-events.ts` makes it from `push.commits.mutated.json`, its commits repeated to 1.2 MiB, so the repository holds no megabyte of repeated JSON.

Each row writes its own repository over the body (`githubDelivery`), so rows of one stack read their own subjects, and signs the bytes it posts with the stack's throwaway secret.
