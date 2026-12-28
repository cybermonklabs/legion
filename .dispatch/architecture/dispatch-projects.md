---
title: Dispatch projects and access
parent: dispatch-server
depends_on: {contracts: build, dispatch-lib: build, dispatch-platform: build}
paths:
  - packages/envoy/internal/dispatch/access
  - packages/envoy/internal/dispatch/privateprojects
  - packages/envoy/internal/dispatch/model/projects_model.go
  - packages/envoy/internal/dispatch/api/apicode/projects_codes.go
  - packages/envoy/internal/dispatch/api/apicode/projects_conditions.go
  - packages/envoy/dispatchwire/projects
  - packages/envoy/dispatchwire/events/projects.go
  - packages/envoy/internal/dispatch/api/deps_projects.go
  - packages/envoy/internal/dispatch/api/testserver_projects_test.go
  - packages/envoy/cmd/dispatch/boot_config_projects.go
  - packages/envoy/cmd/dispatch/settings_projects.go
  - packages/envoy/cmd/dispatch/settings_projects_test.go
---
