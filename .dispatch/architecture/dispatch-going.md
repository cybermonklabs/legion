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
  - packages/envoy/internal/dispatch/api/deps_going.go
  - packages/envoy/internal/dispatch/api/core/deps_going.go
  - packages/envoy/internal/dispatch/api/server_going_state.go
  - packages/envoy/internal/dispatch/api/core/server_going_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_going.go
---
