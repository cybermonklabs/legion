---
title: Dispatch libraries
parent: dispatch-server
depends_on: [clock, weborigin]
paths:
  - packages/envoy/internal/dispatch/itemblocks
  - packages/envoy/internal/dispatch/rank
  - packages/envoy/internal/dispatch/bytelru
  - packages/envoy/internal/dispatch/retry
  - packages/envoy/dispatchwire
  - packages/envoy/dispatchwire/blocks
  - packages/envoy/dispatchwire/doctree
  - packages/envoy/dispatchwire/events
---
Dispatch's one capped doubling is `retry.Backoff` (`internal/dispatch/retry`, which imports only the standard library): a `Base`, a `Cap` and a `Jitter`, read by attempt (`Ceiling`, or `Wait` with the jitter applied) or by the wait last used (`Next`). Its `Jitter` is none, `AddUpToCeilingOver` (a draw of up to the ceiling over a divisor, added to it) or `DrawBelowCeiling` (the whole wait drawn below the ceiling), each holding the random source it is handed. Every loop of the server that backs off builds its own `Backoff` from its own constants, and `retry.Delay`, the outbox's and the embedding queue's schedule, is one of them.
