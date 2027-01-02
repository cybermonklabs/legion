---
title: Dispatch Going answers
parent: dispatch-server
depends_on:
  contracts: build
  dispatch-api: build
  dispatch-documents: build
  dispatch-graph: build
  dispatch-issues: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-pmdoc: build
  dispatch-projects: build
  dispatch-search: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
paths:
  - packages/envoy/going
  - packages/envoy/agentloop
  - packages/envoy/internal/dispatch/goingapi
  - packages/envoy/internal/dispatch/websearch
  - packages/envoy/internal/dispatch/changeplan
  - packages/envoy/internal/dispatch/goingagent
  - packages/envoy/internal/dispatch/goingplan
  - packages/envoy/internal/dispatch/goingrun
  - packages/envoy/internal/dispatch/goingtools
  - packages/envoy/internal/dispatch/toolspec
  - packages/envoy/internal/dispatch/api/apicode/going_codes.go
  - packages/envoy/internal/dispatch/api/apicode/going_conditions.go
  - packages/envoy/cmd/dispatch/settings_command_bar.go
  - packages/envoy/cmd/dispatch/settings_decision.go
  - packages/envoy/cmd/dispatch/settings_command_bar_test.go
  - packages/envoy/cmd/dispatch/boot_config_going.go
  - packages/envoy/cmd/dispatch/settings_decision_test.go
  - packages/envoy/cmd/dispatch/agent_main.go
  - packages/envoy/cmd/dispatch/agent_quota_test.go
  - packages/envoy/cmd/dispatch/agent_supervisor.go
  - packages/envoy/cmd/dispatch/agent_supervisor_linux.go
  - packages/envoy/cmd/dispatch/agent_supervisor_other.go
  - packages/envoy/cmd/dispatch/agent_supervisor_test.go
  - packages/envoy/internal/dispatch/api/going
  - packages/envoy/internal/dispatch/api/core/goingkit/deps_going.go
  - packages/envoy/internal/dispatch/api/server_going_state.go
  - packages/envoy/internal/dispatch/api/core/goingkit/server_going_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_going.go
  - packages/envoy/internal/dispatch/api/apitest/module_going.go
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_going.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/going.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_going_test.go
  - packages/envoy/internal/dispatch/api/tests/issues/module_going_test.go
  - packages/envoy/internal/dispatch/api/tests/rest/module_going_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_going_test.go
  - packages/envoy/internal/dispatch/apptest/callerfixture/module_going.go
---
