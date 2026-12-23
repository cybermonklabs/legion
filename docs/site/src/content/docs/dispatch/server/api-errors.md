---
title: API errors
---

A standard Dispatch API refusal is a JSON object with `code` to identify the refusal and `error` to describe it for a person.
Clients should branch on `code`, not the message in `error`.

The codes, their HTTP statuses and their meanings are defined in [`packages/envoy/internal/dispatch/api/apicode/codes.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/apicode/codes.go).
Each code that needs more than its name has a doc comment.
From `packages/envoy`, run `go doc ./internal/dispatch/api/apicode` for the package documentation.
A v2 operation that lists its refusal codes and their statuses does so in `x-refusal-codes`, in its file under [`packages/contracts/schemas/dispatch-openapi-v2/paths/`](https://github.com/cybermonklabs/legion/tree/main/packages/contracts/schemas/dispatch-openapi-v2/paths).

### References to private records

`GET /api/v1/references` and `GET /api/v2/references` answer an unreadable node as missing. They omit links whose other end is unreadable. The `reference-reads` batch returns the same status and body for each member. Lens reads by `on` or `chain` answer nodes in unreadable projects as missing.

Generic reference reads and an issue's `/references` read check the node's project and, when a file owns the node, the caller's access to that file. This includes agent conversation files and the comments and blocks under them. A record with no project or file owner is still readable by full members. A document's own `/references` routes use a separate filter that excludes projectless cited documents and backlink sources when the caller cannot see every row.

Issue and ask `referenced_by_count` values leave out backlinks from unreadable projects and files, including backlinks written in an item's blocks. Request-specific event feeds use the same count rule. Authentication and any restricted-member refusal apply before these read rules.
