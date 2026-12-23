---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Clients should branch on `code`, not the message in `error`.

The codes and their HTTP statuses are defined in [`packages/envoy/internal/dispatch/api/apicode/codes.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go).
The test hooks' `TEST_HOOK_TIMEOUT` and `TEST_HOOK_UNAVAILABLE`, and a broker refusal that `/api/v1` relays as the broker wrote it, are not declared there.
Some codes carry a doc comment there that defines their meaning; for a code that carries only its name and status, such as `ArtifactPrimary`, the doc comment of each condition a v2 route pairs it with (`conditions.go`) says when it answers.
From `packages/envoy`, `go doc -all ./internal/dispatch/api/apicode` lists every code, with its doc comment where it has one.
A v2 operation that lists its refusal codes and their statuses does so in `x-refusal-codes`, in its file under [`packages/contracts/schemas/dispatch-openapi-v2/paths/`](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-v2/paths).

A `410 ARTIFACT_DELETED` answer carries `Cache-Control: no-store`, because HTTP lets a browser cache a `410` that carries no cache header.
