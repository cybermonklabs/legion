---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Clients should branch on `code`, not the message in `error`.

The codes, their HTTP statuses and their meanings are defined in [`packages/envoy/internal/dispatch/api/apicode/codes.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go).
From `packages/envoy`, run `go doc ./internal/dispatch/api/apicode` for the package documentation.
For v2 operations, see `x-refusal-codes` in the OpenAPI document linked from the [HTTP API reference](/legion/dispatch/reference/api/).
