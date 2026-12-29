---
title: Envoy read service
parent: envoy
depends_on: {envoy: build, envoy-listener: build, clock: build, contracts: build}
paths: [.dispatch/architecture/envoy-read-service.md, packages/envoy/cmd/catchup, packages/envoy/internal/catchup]
---

The rules for session mail are in `internal/catchup/mailrules`, apart from every store; `packages/envoy/ARCHITECTURE.md` has their invariants.
