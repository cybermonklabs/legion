---
title: Dispatch search
parent: dispatch-server
depends_on: {dispatch-documents: build, dispatch-posts: build, dispatch-asks: build, dispatch-issues: build, dispatch-projects: build, dispatch-versions: build}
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
