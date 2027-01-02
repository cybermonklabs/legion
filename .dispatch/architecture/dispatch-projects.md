---
title: Dispatch projects and access
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-api: build
  dispatch-duty: build
  dispatch-events: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-store: build
  envoy: build
  envoy-listener: build
paths:
  - packages/envoy/dispatchops/people
  - packages/envoy/dispatchops/projects
  - packages/envoy/internal/dispatch/access
  - packages/envoy/internal/dispatch/privateprojects
  - packages/envoy/internal/dispatch/model/projects_model.go
  - packages/envoy/internal/dispatch/model/access_groups_testhooks.go
  - packages/envoy/internal/dispatch/api/apicode/projects_codes.go
  - packages/envoy/internal/dispatch/api/apicode/projects_conditions.go
  - packages/envoy/cmd/dispatch/settings_projects.go
  - packages/envoy/cmd/dispatch/settings_projects_test.go
  - packages/envoy/internal/dispatch/api/access/deps_projects.go
  - packages/envoy/internal/dispatch/api/core/deps_projects.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_projects.go
  - packages/envoy/dispatchwire/projects
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_projects.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/projects.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_projects_test.go
  - packages/envoy/internal/dispatch/api/tests/rest/module_projects_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_projects_test.go
  - packages/envoy/internal/dispatch/apptest/callerfixture/module_projects.go
---
