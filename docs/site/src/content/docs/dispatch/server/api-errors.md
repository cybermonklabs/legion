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
