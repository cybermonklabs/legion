---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Clients should branch on `code`, not the message in `error`.

The codes, their HTTP statuses and their meanings are defined in [`packages/envoy/internal/dispatch/api/apicode/codes.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go).
Each code that needs more than its name has a doc comment.
From `packages/envoy`, run `go doc ./internal/dispatch/api/apicode` for the package documentation.
A v2 operation that lists its refusal codes and their statuses does so in `x-refusal-codes` in the document served at `GET /api/v2/openapi` on your Dispatch server.
To read the document for a checkout instead, install the Bun dependencies, use the Go version in `go.work`, and run `bun packages/contracts/scripts/gen-api.ts` from the repository root.
The v2 document is written to `packages/contracts/generated/dispatch-api-v2/openapi.json`.
