---
title: Admission and workflow
parent: daemon
depends_on:
  clock: build
  contracts: build
  daemon: build
  daemon-api: build
  daemon-identity: build
  daemon-state: build
  daemon-supervision: build
  dispatch-legion: build
  dispatch-lib: build
  dispatch-posts: build
  dispatch-server: runtime
  envoy: build
  envoy-ci-evidence: build
  envoy-eventline: build
  envoy-listener: runtime
paths: [packages/daemon/internal/admit, packages/daemon/internal/intake, packages/daemon/internal/workflow, packages/daemon/internal/classify, packages/daemon/internal/dispatch, packages/daemon/internal/notify, packages/daemon/internal/phase, packages/daemon/internal/signals]
---
