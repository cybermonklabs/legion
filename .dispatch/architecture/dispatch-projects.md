---
title: Dispatch projects and access
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-store: build, envoy-listener: build, clock: build}
paths:
  - packages/envoy/internal/dispatch/access
  - packages/envoy/internal/dispatch/privacyanswer
  - packages/envoy/internal/dispatch/privateprojects
  - packages/envoy/internal/dispatch/privacyanswer
  - packages/envoy/internal/dispatch/model/projects_model.go
  - packages/envoy/internal/dispatch/api/apicode/projects_codes.go
  - packages/envoy/internal/dispatch/api/apicode/projects_conditions.go
  - packages/envoy/dispatchwire/projects
  - packages/envoy/dispatchwire/events/projects.go
---

Project and member restrictions use a shared transaction guard before their first mutation lock.
The guard stores `restricted` in the hub and waits for existing listener answers to expire before the restriction commits.
A periodic reconciler stores `open` only under the same lock, after a fresh database read and a revision-checked hub write.
Opening a restricting route requires a detached write lifetime longer than the guard's wait; the HTTP routes keep their activation refusals until that path is available.
