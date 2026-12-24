---
title: Delivery timeline intake and reconcile
parent: dispatch-deploys
depends_on: [contracts, envoy, clock, envoy-listener, envoy-ci-evidence, daemon-api, dispatch-architecture, dispatch-checks, dispatch-github, dispatch-duty, dispatch-events, dispatch-graph, dispatch-issues, dispatch-legion, dispatch-model, dispatch-platform, dispatch-refs, dispatch-store, dispatch-text]
paths:
  - packages/envoy/cmd/merge-window
  - packages/envoy/cmd/merge-groups
  - packages/envoy/internal/dispatch/cievents
  - packages/envoy/internal/dispatch/lanerepair
  - packages/envoy/internal/dispatch/delivery
  - packages/envoy/internal/dispatch/mergewindow
  - packages/envoy/internal/dispatch/mergebot
  - packages/envoy/internal/dispatch/prclose
  - packages/envoy/internal/dispatch/verification
  - packages/envoy/mergegroupcancel
  - packages/envoy/internal/dispatch/api/apicode/delivery_codes.go
  - packages/envoy/internal/dispatch/api/apicode/delivery_conditions.go
  - packages/envoy/internal/contracts/github_authority_event.go
  - packages/envoy/internal/contracts/github_authority_event_test.go
  - packages/envoy/internal/contracts/github_snippet_event_compatibility_test.go
---
