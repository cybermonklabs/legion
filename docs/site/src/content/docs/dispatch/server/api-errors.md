---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Clients should branch on `code`, not the message in `error`.

The codes, their HTTP statuses and their meanings are defined in [`packages/envoy/internal/dispatch/api/apicode/codes.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go).
Each code that needs more than its name has a doc comment.
From `packages/envoy`, run `go doc ./internal/dispatch/api/apicode` for the package documentation.
A v2 operation that lists its refusal codes and their statuses does so in `x-refusal-codes`, in its file under [`packages/contracts/schemas/dispatch-openapi-v2/paths/`](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-v2/paths).

## Closing issues with merged work

- `409 ISSUE_CHECKS_NOT_PASSING`: read the checks named in the refusal with `dispatch results --issue <KEY>`.

- `503 ISSUE_CHECKS_UNREADABLE`: retries can succeed once the failed reads recover.

- `503 ISSUE_CHECKS_CHANGED`: retry the close; Dispatch could not confirm the check answers against stored state on any attempt.
  Its causes include something the close read that changed before Dispatch confirmed it, such as the check results, the deploys, a cached default branch or the pull requests the checks compare, and checks that did not all pass again over the stored facts they read.

- `409 ISSUE_CLOSE_BASIS_CHANGED`: the same request would change the basis for judging the close.
  Save the issue's links, repository, or parent in a separate write before you retry.

For a close sent with an `Idempotency-Key`, retry a 503 with the same key.
A 409 refusal is replayed under that key; after you fix the cause, send the close with a new key.
Saving pull request facts during a check read does not commit the close.

A refusal leaves the issue status unchanged.
If Dispatch saved pending document edits before a recheck, the new document versions stay saved.
See [Statuses](/legion/dispatch/issues-and-projects/#statuses).
