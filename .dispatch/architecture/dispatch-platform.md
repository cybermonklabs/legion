---
title: Dispatch platform
parent: dispatch-server
depends_on: {dispatch-lib: build, clock: build, contracts: build, dispatch-web: runtime, envoy-client: runtime, envoy-listener: build, weborigin: build, dispatch-auth: build, pgmigrate: build, dispatch-versions: build, dispatch-delivery: build, dispatch-docs: build, dispatch-duty: build, dispatch-embedqueue: build, dispatch-events: build, dispatch-pmdoc: build, dispatch-store: build, dispatch-telemetry: build, dispatch-text: build, envoy: build}
paths:
  - packages/envoy/internal/dispatch/accesslog
  - packages/envoy/internal/dispatch/processes
  - packages/envoy/internal/dispatch/readiness
  - packages/envoy/internal/dispatch/startup
  - packages/envoy/internal/dispatch/files
  - packages/envoy/internal/dispatch/config
  - packages/envoy/internal/dispatch/dashboard
  - packages/envoy/internal/dispatch/routes
  - packages/envoy/internal/dispatch/githuboauth
  - packages/envoy/internal/dispatch/platform/routing
  - packages/envoy/internal/dispatch/horizontest
  - packages/envoy/internal/dispatch/testlimits
  - packages/envoy/internal/dispatch/safedeletehooks
  - packages/envoy/internal/dispatch/webcaps
  - packages/envoy/internal/dispatch/benchtime
  - packages/envoy/internal/dispatch/specgraph
  - packages/envoy/internal/dispatch/specreport
  - packages/envoy/internal/dispatch/api/apicode
  - packages/envoy/internal/dispatch/model/platform_model.go
  - packages/envoy/internal/dispatch/architecture/notes
  - packages/envoy/internal/dispatch/routefile
  - packages/envoy/internal/dispatch/tables
  - packages/envoy/cmd/dispatch-route-adopt
  - packages/envoy/cmd/dispatch-modules
  - packages/envoy/cmd/dispatch-grant
  - packages/envoy/internal/tests3
---
