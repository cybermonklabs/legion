---
title: Coordinator state and issue record
parent: daemon
depends_on:
  clock: build
  daemon: build
  daemon-identity: build
  daemon-supervision: build
  daemon-workflow: build
  dispatch-lib: build
  dispatch-store: build
  envoy: build
paths: [packages/daemon/internal/store, packages/daemon/internal/stateevent, packages/daemon/internal/registry, packages/daemon/internal/platform/pg, packages/daemon/internal/testpg/sqlcheck, packages/daemon/internal/treelock, packages/daemon/internal/engine, packages/daemon/internal/outbox]
---
