---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy, clock, envoy-listener, envoy-ci-evidence, daemon-api, dispatch-checks, dispatch-github, dispatch-duty, dispatch-events, dispatch-graph, dispatch-issues, dispatch-legion, dispatch-model, dispatch-platform, dispatch-refs, dispatch-store, dispatch-text]
paths:
  - packages/envoy/cmd/merge-window
  - packages/envoy/internal/dispatch/delivery
  - packages/envoy/internal/dispatch/mergewindow
  - packages/envoy/internal/dispatch/mergebot
  - packages/envoy/internal/dispatch/prclose
  - packages/envoy/internal/contracts/github_authority_event.go
  - packages/envoy/internal/contracts/github_authority_event_test.go
  - packages/envoy/internal/contracts/github_snippet_event_compatibility_test.go
  - packages/envoy/internal/dispatch/api/deps_delivery.go
  - packages/envoy/internal/dispatch/api/testserver_delivery_test.go
  - packages/envoy/cmd/dispatch/boot_config_delivery.go
  - packages/envoy/cmd/dispatch/settings_delivery.go
  - packages/envoy/cmd/dispatch/settings_merge_window.go
  - packages/envoy/cmd/dispatch/settings_broker.go
  - packages/envoy/cmd/dispatch/settings_delivery_test.go
  - packages/envoy/cmd/dispatch/settings_merge_window_test.go
  - packages/envoy/cmd/dispatch/settings_broker_test.go
---
