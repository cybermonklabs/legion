---
title: Process supervision and runtimes
parent: daemon
depends_on:
  claude-envoy-bridge: runtime
  clock: build
  daemon: build
  daemon-identity: build
  daemon-state: build
  daemon-workflow: build
  dispatch-legion: build
  envoy: build
  workspace: build
paths: [packages/daemon/internal/runtime, packages/daemon/internal/supervise, packages/daemon/internal/wakepace, packages/daemon/internal/stream, packages/daemon/internal/shim, packages/daemon/internal/shimwire, packages/daemon/internal/codexbridge, packages/daemon/internal/claudebridge, packages/daemon/internal/launcher, packages/daemon/internal/ompsessions, packages/daemon/internal/fleetalert, packages/atefake]
---
