---
title: Event outbox that publishes events to NATS
parent: dispatch-platform
depends_on:
  clock: build
  contracts: build
  dispatch-asks-rows: build
  dispatch-docs: runtime
  dispatch-duty: build
  dispatch-events: build
  dispatch-graph: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-posts: build
  dispatch-projects: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
  envoy-eventline: build
  envoy-listener: build
paths: [packages/envoy/internal/dispatch/outbox, packages/envoy/internal/dispatch/rolefence, packages/envoy/internal/dispatch/rolesend, packages/envoy/cmd/dispatch/boot_config_outbox.go]
---
