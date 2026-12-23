---
title: Dispatch search
parent: dispatch-server
depends_on: [dispatch-documents, dispatch-posts, dispatch-asks, dispatch-issues, dispatch-projects, dispatch-versions]
paths:
  - packages/envoy/internal/dispatch/store/searchtest
  - packages/envoy/internal/dispatch/searchorigin
  - packages/envoy/internal/dispatch/rerank
  - packages/envoy/internal/dispatch/model/search_model.go
  - packages/envoy/internal/dispatch/api/apicode/search_codes.go
  - packages/envoy/internal/dispatch/api/apicode/search_conditions.go
  - packages/envoy/dispatchwire/search
  - packages/envoy/dispatchwire/events/search.go
---
