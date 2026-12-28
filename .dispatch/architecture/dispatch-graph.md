---
title: Dispatch reference graph
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-projects: build, dispatch-store: build, clock: build, contracts: build, pgmigrate: build, dispatch-broadcast: runtime, dispatch-versions: build, dispatch-pmdoc: build}
paths:
  - packages/envoy/internal/dispatch/graphstore
  - packages/envoy/internal/dispatch/specquery
  - packages/envoy/internal/dispatch/conversationnodes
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

`specquery` uses `graphstore` to read the ordered specification and its approval record.
The graph writer locks the issue head and the heads that display its requirements in issue-key order.
Each dependent head tracks the number of facts it has seen on each external requirement, so an older writer can change an unmarked ancestor without making the child reuse a revision.
The counters record no source text or access rights.
A saved answer includes proposed nodes and source text. Only settled requirements and checks contribute to the approval digest.
