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
The libraries provide the text, document, rank, cache, and retry primitives that Dispatch modules share.
Its layer in the module order is `lib`: it may import no other module, and outside the server only `clock`, `weborigin` and `packages/envoy/internal/contracts`.
The module also holds the root wire kit `dispatchwire` and its packages `blocks`, `doctree` and `events` when they exist.
Each domain module claims its own wire family `dispatchwire/<module>` and its own file `dispatchwire/events/<module>.go` of the events package.
