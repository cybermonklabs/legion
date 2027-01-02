---
title: Legion daemon state
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  daemon-api: runtime
  dispatch-api: build
  dispatch-delivery: build
  dispatch-duty: build
  dispatch-events: build
  dispatch-graph: build
  dispatch-issues: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-store: build
  dispatch-text: build
  dispatch-textversions: build
  envoy: build
  envoy-eventline: build
  envoy-listener: build
paths: [packages/envoy/dispatchops/earlierwork, packages/envoy/dispatchops/plans, packages/envoy/internal/dispatch/legion, packages/envoy/internal/dispatch/model/legion_model.go, packages/envoy/internal/dispatch/api/apicode/legion_codes.go, packages/envoy/internal/dispatch/api/apicode/legion_conditions.go, packages/envoy/internal/dispatch/api/core/server_fence_nohooks.go, packages/envoy/internal/dispatch/api/core/server_fence_state.go, packages/envoy/internal/dispatch/api/core/server_fence_testhooks.go, packages/envoy/internal/dispatch/api/apitest/testserver/testserver_legion.go, packages/envoy/steprecord, packages/envoy/cmd/dispatch/settings_legion.go, packages/envoy/cmd/dispatch/settings_legion_test.go, packages/envoy/cmd/dispatch/boot_config_legion.go, packages/envoy/dispatchwire/legion, packages/envoy/internal/dispatch/api/apitest/module_legion.go, packages/envoy/internal/dispatch/api/apitest/routedrives/module_legion.go, packages/envoy/internal/dispatch/api/testdata/issue_key_census/legion.txt, packages/envoy/internal/dispatch/api/tests/sight/module_legion_test.go, packages/envoy/internal/dispatch/api/tests/issues/module_legion_test.go, packages/envoy/internal/dispatch/api/tests/rest/module_legion_test.go, packages/envoy/internal/dispatch/api/tests/routes/module_legion_test.go, packages/envoy/internal/dispatch/apptest/callerfixture/module_legion.go]
---
