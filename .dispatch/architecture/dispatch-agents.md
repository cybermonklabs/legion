---
title: Dispatch agents
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-api: build
  dispatch-asks: build
  dispatch-asks-rows: build
  dispatch-identity: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-posts: build
  dispatch-projects: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
  envoy-listener: build
paths:
  - packages/envoy/dispatchops/unsubscriberequests
  - packages/envoy/internal/dispatch/sessionanswers
  - packages/envoy/internal/dispatch/agentstream
  - packages/envoy/internal/dispatch/acpview
  - packages/envoy/internal/dispatch/podview
  - packages/envoy/internal/dispatch/model/agents_model.go
  - packages/envoy/internal/dispatch/api/apicode/agents_codes.go
  - packages/envoy/internal/dispatch/api/apicode/agents_conditions.go
  - packages/envoy/cmd/dispatch/settings_pod_view.go
  - packages/envoy/cmd/dispatch/settings_pod_view_test.go
  - packages/envoy/cmd/dispatch/boot_config_agents.go
  - packages/envoy/internal/dispatch/api/access/deps_agents.go
  - packages/envoy/internal/dispatch/api/core/deps_agents.go
  - packages/envoy/internal/dispatch/api/access/server_agents_state.go
  - packages/envoy/internal/dispatch/api/core/server_agents_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_agents.go
  - packages/envoy/internal/dispatch/api/apitest/module_agents.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/module_agents.go
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_agents.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/agents.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_agents_test.go
  - packages/envoy/internal/dispatch/api/tests/rest/module_agents_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_agents_test.go
  - packages/envoy/internal/dispatch/apptest/callerfixture/module_agents.go
---
