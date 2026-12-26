---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Under `/api/v2` it is a problem (RFC 9457), served as `application/problem+json`: `type`, `title`, `status` and `detail` come before its `code`, its `error` and its other members.
Its `detail` equals its `error`, and its `type` names the code's entry in [Problem types](/legion/dispatch/reference/problems/).
Some refusals keep `{code, error}` under `application/json`: each refusal outside `/api/v2`, each refusal of a test hook under `/api/v2/_test/`, and the refusals of their own that the routes under `/api/v2/delivery/` and `/api/v2/projects/{key}/legion/` and the route `/api/v2/settings/delivery` answer.
Clients should branch on `code`, not the message in `error`.

The codes, their HTTP statuses and their meanings are defined in the package [`packages/envoy/internal/dispatch/api/apicode`](https://github.com/cybermonklabs/legion/tree/main/packages/envoy/internal/dispatch/api/apicode): in `codes.go`, or in a file of the code's own named for it, such as `signin_failed_code.go`.
[Problem types](/legion/dispatch/reference/problems/) lists each code that `/api/v2` answers, with its status and its meaning: the code's doc comment, then the conditions the routes declare for it.
From `packages/envoy`, run `go doc ./internal/dispatch/api/apicode` for the package documentation.
A v2 operation that lists its refusal codes and their statuses does so in `x-refusal-codes`, in its file under [`packages/contracts/schemas/dispatch-openapi-v2/paths/`](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-v2/paths).

## Closing issues with merged work

- `409 ISSUE_CHECKS_NOT_PASSING`: read the checks named in the refusal with `dispatch results --issue <KEY>`.

- `503 ISSUE_CHECKS_UNREADABLE`: retries can succeed once the failed reads recover.

- `503 ISSUE_CHECKS_CHANGED`: retry the close; the stored inputs changed during each attempt.

- `409 ISSUE_CLOSE_BASIS_CHANGED`: the same request would change the basis for judging the close.
  Save the issue's links, repository, or parent in a separate write before you retry.

For a close sent with an `Idempotency-Key`, retry a 503 with the same key.
A 409 refusal is replayed under that key; after you fix the cause, send the close with a new key.
Saving pull request facts during a check read does not commit the close.

A refusal leaves the issue status unchanged.
If Dispatch saved pending document edits before a recheck, the new document versions stay saved.
See [Statuses](/legion/dispatch/issues-and-projects/#statuses).
