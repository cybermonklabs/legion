---
title: Dispatch search
parent: dispatch-server
depends_on: [dispatch-documents, dispatch-posts, dispatch-asks, dispatch-issues, dispatch-projects]
paths:
  - packages/envoy/internal/dispatch/store/searchtest
  - packages/envoy/internal/dispatch/searchorigin
  - packages/envoy/internal/dispatch/rerank
  - packages/envoy/internal/dispatch/model/search_model.go
  - packages/envoy/dispatchwire/search
  - packages/envoy/dispatchwire/events/search.go
  - packages/envoy/internal/dispatch/api/search.go
  - packages/envoy/internal/dispatch/api/deps_search.go
  - packages/envoy/internal/dispatch/api/server_search_state.go
  - packages/envoy/internal/dispatch/api/testserver_search_test.go
  - packages/envoy/cmd/dispatch/boot_config_search.go
  - packages/envoy/cmd/dispatch/settings_search.go
  - packages/envoy/cmd/dispatch/settings_meaning_vectors.go
  - packages/envoy/cmd/dispatch/settings_search_test.go
  - packages/envoy/cmd/dispatch/settings_meaning_vectors_test.go
---
