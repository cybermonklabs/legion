---
title: Admission and workflow
parent: daemon
depends_on:
  clock: build
  daemon: build
  daemon-api: build
  daemon-identity: build
  daemon-state: build
  daemon-supervision: build
  dispatch-github: build
  dispatch-legion: build
  dispatch-lib: build
  dispatch-posts: build
  envoy: build
  envoy-eventline: build
paths: [packages/daemon/internal/admit, packages/daemon/internal/intake, packages/daemon/internal/workflow, packages/daemon/internal/classify, packages/daemon/internal/dispatch, packages/daemon/internal/notify, packages/daemon/internal/phase, packages/daemon/internal/signals]
---
