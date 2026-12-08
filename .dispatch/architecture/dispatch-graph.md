---
title: Dispatch reference graph
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-text]
paths:
  - packages/envoy/internal/dispatch/graphstore
  - packages/envoy/internal/dispatch/graphcensus
  - packages/envoy/internal/dispatch/prioritystore
  - packages/envoy/internal/dispatch/workflowstore
  - packages/envoy/internal/dispatch/pmdoc/schemanodes
  - packages/envoy/internal/dispatch/decisionread
  - packages/envoy/dispatchwire/graph
  - packages/envoy/dispatchwire/events/graph.go
---

`workflowstore` refuses a fix check that PostgreSQL's text cannot hold (`text.Storable`), which is why it imports `text` (`dispatch-text`).
