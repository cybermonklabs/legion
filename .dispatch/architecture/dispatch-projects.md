---
title: Dispatch projects and access
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-store: build, envoy: build, envoy-listener: build, clock: build}
paths:
  - packages/envoy/internal/dispatch/access
  - packages/envoy/internal/dispatch/privateprojects
  - packages/envoy/internal/dispatch/privacyanswer
  - packages/envoy/internal/dispatch/model/projects_model.go
  - packages/envoy/internal/dispatch/api/apicode/projects_codes.go
  - packages/envoy/internal/dispatch/api/apicode/projects_conditions.go
  - packages/envoy/dispatchwire/projects
  - packages/envoy/dispatchwire/events/projects.go
---
