---
title: Dispatch search
parent: dispatch-server
depends_on: [dispatch-documents, dispatch-posts, dispatch-asks, dispatch-issues, dispatch-projects]
paths:
  - packages/envoy/internal/dispatch/store/searchtest
  - packages/envoy/internal/dispatch/store/search_items.go
  - packages/envoy/internal/dispatch/searchorigin
  - packages/envoy/dispatchwire/search
  - packages/envoy/dispatchwire/events/search.go
---
The search module maintains the keyword and meaning data used to find Dispatch items and records where search requests came from.
Its layer in the module order is `L6`.
The search items writer in `store/search_items.go` owns the keyword projection, the queue of changes to apply, and the cursor of the initial fill.
