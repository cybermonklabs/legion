---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on:
  clock: build
  contracts: build
  daemon-api: runtime
  dispatch-architecture: build
  dispatch-checks: build
  dispatch-duty: build
  dispatch-events: build
  dispatch-github: build
  dispatch-graph: build
  dispatch-issues: build
  dispatch-legion: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-refs: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
  envoy-ci-evidence: build
  envoy-listener: build
paths:
  - packages/envoy/cmd/merge-window
  - packages/envoy/cmd/merge-groups
  - packages/envoy/internal/dispatch/cievents
  - packages/envoy/internal/dispatch/lanerepair
  - packages/envoy/internal/dispatch/delivery
  - packages/envoy/internal/dispatch/mergewindow
  - packages/envoy/internal/dispatch/mergebot
  - packages/envoy/internal/dispatch/prclose
  - packages/envoy/mergegroupcancel
  - packages/envoy/internal/dispatch/api/apicode/delivery_codes.go
  - packages/envoy/internal/dispatch/api/apicode/delivery_conditions.go
  - packages/envoy/internal/contracts/github_authority_event.go
  - packages/envoy/internal/contracts/github_authority_event_test.go
  - packages/envoy/internal/contracts/github_snippet_event_compatibility_test.go
  - packages/envoy/cmd/dispatch/boot_config_delivery.go
  - packages/envoy/cmd/dispatch/merge_window_tail.go
  - packages/envoy/cmd/dispatch/merge_window_tail_test.go
  - packages/envoy/cmd/dispatch/settings_merge_window.go
  - packages/envoy/cmd/dispatch/settings_broker.go
  - packages/envoy/cmd/dispatch/settings_merge_window_test.go
  - packages/envoy/cmd/dispatch/settings_broker_test.go
  - packages/envoy/internal/dispatch/api/deps_delivery.go
  - packages/envoy/internal/dispatch/api/core/deps_delivery.go
  - packages/envoy/internal/dispatch/api/server_delivery_state.go
  - packages/envoy/internal/dispatch/api/core/server_delivery_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver_delivery.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_delivery.go
  - packages/envoy/cmd/dispatch/window_settings_test.go
  - packages/envoy/cmd/dispatch/merge_window_ci_gate_test.go
  - packages/envoy/cmd/dispatch/merge_bot_sizes_test.go
  - packages/envoy/cmd/dispatch/merge_bot_stacks_test.go
  - packages/envoy/cmd/dispatch/merge_group_cancel_settings_test.go
---
