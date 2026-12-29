---
title: Dispatch platform
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-auth: build
  dispatch-duty: build
  dispatch-events: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-store: build
  dispatch-versions: build
  dispatch-web: runtime
  envoy-client: runtime
  envoy-listener: build
  pgmigrate: build
  weborigin: build
paths:
  - packages/envoy/internal/dispatch/accesslog
  - packages/envoy/internal/dispatch/processes
  - packages/envoy/internal/dispatch/readiness
  - packages/envoy/internal/dispatch/startup
  - packages/envoy/internal/dispatch/files
  - packages/envoy/internal/dispatch/config
  - packages/envoy/internal/dispatch/githuboauth
  - packages/envoy/internal/dispatch/platform/routing
  - packages/envoy/internal/dispatch/platform/absent
  - packages/envoy/internal/dispatch/platform/writequeue
  - packages/envoy/internal/dispatch/platform/apiform
  - packages/envoy/internal/dispatch/platform/threadpage
  - packages/envoy/internal/dispatch/platform/ownhistory
  - packages/envoy/internal/dispatch/horizontest
  - packages/envoy/internal/dispatch/testlimits
  - packages/envoy/internal/dispatch/safedeletehooks
  - packages/envoy/internal/dispatch/webcaps
  - packages/envoy/internal/dispatch/benchtime
  - packages/envoy/internal/dispatch/specgraph
  - packages/envoy/internal/dispatch/specreport
  - packages/envoy/internal/dispatch/api/apicode
  - packages/envoy/internal/dispatch/apirefusal
  - packages/envoy/internal/dispatch/model/platform_model.go
  - packages/envoy/internal/dispatch/architecture/notes
  - packages/envoy/internal/dispatch/routefile
  - packages/envoy/cmd/dispatch-grant
  - packages/envoy/internal/tests3
  - packages/envoy/internal/dispatch/api/core/server_events_state.go
  - packages/envoy/internal/dispatch/api/core/server_source_maps_state.go
---
