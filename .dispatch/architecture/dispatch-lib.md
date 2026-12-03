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
---
The libraries provide the text, document, rank, cache, and retry primitives that Dispatch modules share.
The module also holds the root wire kit and shared events package when they exist.
