---
title: Dispatch asks
parent: dispatch-server
depends_on: [dispatch-documents, dispatch-issues, dispatch-graph, dispatch-projects, dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/asks
  - packages/envoy/internal/dispatch/answerswindow
  - packages/envoy/dispatchwire/asks
  - packages/envoy/dispatchwire/events/asks.go
---
The asks module tracks who follows a question and provides the shared read window for answers.
Its layer in the module order is `L4`.
