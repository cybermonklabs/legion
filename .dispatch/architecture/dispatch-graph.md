---
title: Dispatch reference graph
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-agreements: build
  dispatch-api: build
  dispatch-asks-rows: build
  dispatch-broadcast: runtime
  dispatch-docs: build
  dispatch-duty: build
  dispatch-events: build
  dispatch-going: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-projects: build
  dispatch-refs: build
  dispatch-store: build
  dispatch-text: build
  dispatch-versions: build
  envoy: build
  envoy-ci-evidence: build
  pgmigrate: build
paths:
  - packages/envoy/dispatchops/references
  - packages/envoy/internal/dispatch/graphstore
  - packages/envoy/checks/graph-kinds
  - packages/envoy/internal/dispatch/graphcensus
  - packages/envoy/internal/dispatch/prioritystore
  - packages/envoy/internal/dispatch/workflowstore
  - packages/envoy/internal/dispatch/treelocks
  - packages/envoy/internal/dispatch/pmdoc/schemanodes
  - packages/envoy/internal/dispatch/decisionread
  - packages/envoy/internal/dispatch/model/graph_model.go
  - packages/envoy/internal/dispatch/api/apicode/graph_codes.go
  - packages/envoy/internal/dispatch/api/apicode/graph_conditions.go
  - packages/envoy/internal/dispatch/api/graph/deps_graph.go
  - packages/envoy/internal/dispatch/api/core/deps_graph.go
  - packages/envoy/internal/dispatch/api/graph/server_questions_state.go
  - packages/envoy/internal/dispatch/api/core/server_questions_nohooks.go
  - packages/envoy/internal/dispatch/api/core/server_questions_state.go
  - packages/envoy/internal/dispatch/api/core/server_questions_testhooks.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_graph.go
  - packages/envoy/internal/dispatch/api/apitest/module_graph.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/module_graph.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/graph.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_graph_test.go
  - packages/envoy/internal/dispatch/api/tests/documents/module_graph_test.go
  - packages/envoy/internal/dispatch/api/tests/issues/module_graph_test.go
  - packages/envoy/internal/dispatch/api/tests/rest/module_graph_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_graph_test.go
---
