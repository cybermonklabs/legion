---
title: Dispatch search
parent: dispatch-server
depends_on:
  contracts: build
  dispatch-api: build
  dispatch-asks: build
  dispatch-asks-rows: build
  dispatch-documents: build
  dispatch-embedqueue: build
  dispatch-issues: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-posts: build
  dispatch-projects: build
  dispatch-refs: build
  dispatch-store: build
  dispatch-text: build
  dispatch-textversions: build
  dispatch-versions: build
  envoy: build
  envoy-listener: build
paths:
  - packages/envoy/internal/dispatch/store/searchtest
  - packages/envoy/internal/dispatch/searchbound
  - packages/envoy/internal/dispatch/searchorigin
  - packages/envoy/internal/dispatch/rerank
  - packages/envoy/internal/dispatch/model/search_model.go
  - packages/envoy/internal/dispatch/api/apicode/search_codes.go
  - packages/envoy/internal/dispatch/api/apicode/search_conditions.go
  - packages/envoy/cmd/dispatch/settings_search.go
  - packages/envoy/cmd/dispatch/settings_meaning_vectors.go
  - packages/envoy/cmd/dispatch/settings_meaning_prewarm.go
  - packages/envoy/cmd/dispatch/settings_search_test.go
  - packages/envoy/cmd/dispatch/settings_meaning_vectors_test.go
  - packages/envoy/cmd/dispatch/settings_meaning_prewarm_test.go
  - packages/envoy/internal/dispatch/api/search/search.go
  - packages/envoy/internal/dispatch/api/search/searchkit/search_exact_key.go
  - packages/envoy/internal/dispatch/api/tests/search/search_exact_key_test.go
  - packages/envoy/internal/dispatch/api/search/searchkit/search_exact_number.go
  - packages/envoy/internal/dispatch/api/tests/search/search_exact_number_test.go
  - packages/envoy/internal/dispatch/api/search/deps_search.go
  - packages/envoy/internal/dispatch/api/core/deps_search.go
  - packages/envoy/internal/dispatch/api/search/server_search_state.go
  - packages/envoy/internal/dispatch/api/core/server_search_nohooks.go
  - packages/envoy/internal/dispatch/api/core/server_search_state.go
  - packages/envoy/internal/dispatch/api/core/server_search_testhooks.go
  - packages/envoy/internal/dispatch/api/apitest/testserver_search.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_search.go
---
