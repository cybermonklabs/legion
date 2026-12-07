---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api]
---
One run of a `POST`, `PATCH`, `PUT` or `DELETE` handler is a write attempt, with or without an `Idempotency-Key`.
Dispatch can run the handler again if it answers with a `5xx` caused by a serialization failure (`40001`) or deadlock (`40P01`) that PostgreSQL returned to the attempt itself, as the attempt's record of its refusals shows; a conflict that reaches the answer through another request, such as a document room that another request's commit failed, is no reason to run again.
It waits until the handler has returned and the failed document rooms have recovered, outside the transaction and within the request's time limit.
It does not retry if the attempt made something durable, started work that can outlive it, or started sending its answer.

Dispatch answers `503 WRITE_CONFLICT` if an eligible attempt cannot run again.
This happens when room recovery fails, the time limit ends, three attempts have run, or the client has left; a request whose client left is logged as `499` and still answered, so a client that half-closed its side and still reads gets the `503` rather than an empty `200`.
Both API versions declare that code for write routes.
The answer carries `Retry-After: 1` and `Cache-Control: no-store`, and echoes the `Idempotency-Key` on a keyed write.
The keyed layer does not store the `503` and releases the key without deleting a recovery point or commit mark already there.
The `route` label on `/metrics` names the method and route pattern for `envoy_dispatch_write_attempts_retried_total` and `envoy_dispatch_write_conflicts_total`.

The attempts of one keyed request share one claim and lease.
Each attempt starts with the original body and fresh parsed forms, decoded `/api/v2` input and values for its answer.
The keyed layer settles the key once, using the final answer.
A keyed write marks its key in the transaction that made the write, using the statement record in `dispatch-store`.
Only a transaction of the request's own write attempt takes the mark: work the handler hands off runs on a context with no attempt (`detachedFrom`), so its commits leave the key unmarked even while the handler runs.
The mark checks `txid_current_if_assigned()` in its own statement and reads no `pg_locks`.
If a repeat has taken over the key, the old holder's transaction rolls back instead of committing its write.

An unkeyed write saves its request body only as the handler reads it, up to the route's limit.
The first 1 MiB stays in memory.
The rest goes to a temporary file removed when the request ends.
If the outer `/api/v2` decoder has already read a JSON body, the attempts reuse those bytes.
A new attempt reads the saved prefix from the start and then reads any bytes the previous attempt left unread.
A handler that reads past the route's limit is not run again.

Each route with a recovery point binds one `recoveryHandle[T]` to its writer and to its replay or refusal reader.
The handle reads and writes the point, decodes it as `T`, and owns the status change's step records and finish mark.
