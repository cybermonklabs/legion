---
title: Dispatch reference graph
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-projects: build, dispatch-store: build, clock: build, contracts: build, pgmigrate: build, dispatch-broadcast: runtime, dispatch-versions: build}
paths:
  - packages/envoy/internal/dispatch/graphstore
  - packages/envoy/internal/dispatch/graphcensus
  - packages/envoy/internal/dispatch/prioritystore
  - packages/envoy/internal/dispatch/workflowstore
  - packages/envoy/internal/dispatch/pmdoc/schemanodes
  - packages/envoy/internal/dispatch/decisionread
  - packages/envoy/internal/dispatch/model/graph_model.go
  - packages/envoy/internal/dispatch/api/apicode/graph_codes.go
  - packages/envoy/internal/dispatch/api/apicode/graph_conditions.go
  - packages/envoy/dispatchwire/graph
  - packages/envoy/dispatchwire/events/graph.go
---

Reference counts apply the same source and intermediate-target authorization as edge lists, including a block whose containing item remains visible.
A request-role query cannot identify denied sources by subtracting rows from a table whose row security already hides them; it requires positive canonical visibility.
