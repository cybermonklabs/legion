---
title: Dispatch search
parent: dispatch-server
depends_on:
  dispatch-asks: build
  dispatch-documents: build
  dispatch-issues: build
  dispatch-pmdoc: build
  dispatch-posts: build
  dispatch-projects: build
  dispatch-versions: build
paths:
  - packages/envoy/internal/dispatch/store/searchtest
  - packages/envoy/internal/dispatch/searchorigin
  - packages/envoy/internal/dispatch/rerank
  - packages/envoy/internal/dispatch/model/search_model.go
  - packages/envoy/internal/dispatch/api/apicode/search_codes.go
  - packages/envoy/internal/dispatch/api/apicode/search_conditions.go
  - packages/envoy/dispatchwire/search
  - packages/envoy/dispatchwire/events/search.go
  - packages/envoy/cmd/dispatch/settings_search.go
  - packages/envoy/cmd/dispatch/settings_meaning_vectors.go
  - packages/envoy/cmd/dispatch/settings_search_test.go
  - packages/envoy/cmd/dispatch/settings_meaning_vectors_test.go
  - packages/envoy/internal/dispatch/api/search.go
  - packages/envoy/internal/dispatch/api/search_exact_key.go
  - packages/envoy/internal/dispatch/api/search_exact_key_test.go
  - packages/envoy/internal/dispatch/api/search_exact_number.go
  - packages/envoy/internal/dispatch/api/search_exact_number_test.go
  - packages/envoy/internal/dispatch/api/deps_search.go
  - packages/envoy/internal/dispatch/api/server_search_state.go
  - packages/envoy/internal/dispatch/api/testserver_search_test.go
---
