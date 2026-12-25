---
title: Dispatch reference graph
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-projects: build, dispatch-refs: build, dispatch-store: build, clock: build, contracts: build, pgmigrate: build, dispatch-broadcast: runtime, dispatch-versions: build, dispatch-duty: build, dispatch-events: build, dispatch-pmdoc: build, dispatch-text: build}
paths:
  - packages/envoy/internal/dispatch/graphstore
  - packages/envoy/internal/dispatch/graphcensus
  - packages/envoy/internal/dispatch/prioritystore
  - packages/envoy/internal/dispatch/workflowstore
  - packages/envoy/internal/dispatch/pmdoc/schemanodes
  - packages/envoy/internal/dispatch/bootwork
  - packages/envoy/internal/dispatch/decisionread
  - packages/envoy/internal/dispatch/model/graph_model.go
  - packages/envoy/internal/dispatch/api/apicode/graph_codes.go
  - packages/envoy/internal/dispatch/api/apicode/graph_conditions.go
  - packages/envoy/dispatchwire/graph
  - packages/envoy/dispatchwire/events/graph.go
---
