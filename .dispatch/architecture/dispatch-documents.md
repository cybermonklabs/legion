---
title: Dispatch documents
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-graph, dispatch-projects, dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/texttrees
  - packages/envoy/internal/dispatch/texttreefill
  - packages/envoy/internal/dispatch/specform
  - packages/envoy/dispatchblocks
  - packages/envoy/dispatchwire/documents
  - packages/envoy/dispatchwire/events/documents.go
---
The documents module serves and validates collaborative documents, maintains their text trees, and provides the document blocks shared with the daemon.
Its layer in the module order is `L3`.
