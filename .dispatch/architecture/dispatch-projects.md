---
title: Dispatch projects and access
parent: dispatch-server
depends_on:
  clock: build
  dispatch-duty: build
  dispatch-events: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-store: build
  dispatch-telemetry: build
  envoy: build
paths:
  - packages/envoy/internal/dispatch/access
  - packages/envoy/internal/dispatch/privateprojects
  - packages/envoy/internal/dispatch/accesslist
  - packages/envoy/internal/dispatch/model/projects_model.go
  - packages/envoy/internal/dispatch/api/apicode/projects_codes.go
  - packages/envoy/internal/dispatch/api/apicode/projects_conditions.go
  - packages/envoy/cmd/dispatch/settings_projects.go
  - packages/envoy/cmd/dispatch/settings_projects_test.go
  - packages/envoy/cmd/dispatch/settings_access_list.go
  - packages/envoy/cmd/dispatch/settings_access_list_test.go
  - packages/envoy/internal/dispatch/api/deps_projects.go
  - packages/envoy/internal/dispatch/api/core/deps_projects.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_projects.go
---
