---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Clients should branch on `code`, not the message in `error`.

For refusal codes and their meanings, read [`apicode/codes.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go) or, from `packages/envoy`, run `go doc ./internal/dispatch/api/apicode`.
For a v2 operation's declared refusal codes and statuses, read `x-refusal-codes` in its file under [`dispatch-openapi-v2/paths/`](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-v2/paths).

A `410 ARTIFACT_DELETED` answer carries `Cache-Control: no-store`, because HTTP lets a browser cache a `410` that carries no cache header.

## Closing issues with merged work

For a refused close, read the checks named in the refusal with `dispatch results --issue <KEY>`.
If the refusal reports failed reads or changing inputs, retry the close.
If the refusal asks you to save the issue's links, repository, or parent separately, save that change before you retry.

For a close sent with an `Idempotency-Key`, retry a 503 with the same key.
A 409 refusal is replayed under that key; after you fix the cause, send the close with a new key.
See [Statuses](/legion/dispatch/issues-and-projects/#statuses).
