---
title: Envoy read service
parent: envoy
depends_on: {envoy: build, envoy-listener: build, clock: build, contracts: build}
paths: [.dispatch/architecture/envoy-read-service.md, packages/envoy/cmd/catchup, packages/envoy/internal/catchup]
---

The stores for session mail are in `internal/catchup/stores`; `packages/envoy/ARCHITECTURE.md` has their invariants.
