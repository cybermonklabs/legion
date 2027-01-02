---
title: Dispatch documents
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-api: build
  dispatch-asks: build
  dispatch-asks-rows: build
  dispatch-docs: build
  dispatch-duty: build
  dispatch-graph: build
  dispatch-issues: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-projects: build
  dispatch-refs: build
  dispatch-store: build
  dispatch-text: build
  dispatch-versions: build
  envoy-listener: build
paths:
  - packages/envoy/internal/dispatch/texttrees
  - packages/envoy/internal/dispatch/texttreefill
  - packages/envoy/internal/dispatch/specform
  - packages/envoy/internal/dispatch/model/documents_model.go
  - packages/envoy/internal/dispatch/api/apicode/documents_codes.go
  - packages/envoy/internal/dispatch/api/apicode/documents_conditions.go
  - packages/envoy/cmd/dispatch/settings_text_trees.go
  - packages/envoy/cmd/dispatch/settings_text_trees_test.go
  - packages/envoy/cmd/dispatch/boot_config_documents.go
  - packages/envoy/cmd/dispatch/settings_documents.go
  - packages/envoy/cmd/dispatch/settings_documents_test.go
  - packages/envoy/internal/dispatch/api/documents/deps_documents.go
  - packages/envoy/internal/dispatch/api/core/deps_documents.go
  - packages/envoy/internal/dispatch/api/documents/server_documents_state.go
  - packages/envoy/internal/dispatch/api/core/server_documents_nohooks.go
  - packages/envoy/internal/dispatch/api/core/server_documents_state.go
  - packages/envoy/internal/dispatch/api/core/server_documents_testhooks.go
  - packages/envoy/internal/dispatch/api/apitest/testserver_documents.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_documents.go
  - packages/envoy/dispatchops/artifacts
  - packages/envoy/dispatchwire/documents
  - packages/envoy/internal/dispatch/api/apitest/module_documents.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/module_documents.go
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_documents.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/documents.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_documents_test.go
  - packages/envoy/internal/dispatch/api/tests/documents/module_documents_test.go
  - packages/envoy/internal/dispatch/api/tests/legion/module_documents_test.go
  - packages/envoy/internal/dispatch/api/tests/rest/module_documents_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_documents_test.go
  - packages/envoy/internal/dispatch/apptest/callerfixture/module_documents.go
---
