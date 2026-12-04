---
title: Dispatch projects and access
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/access
  - packages/envoy/dispatchwire/projects
  - packages/envoy/dispatchwire/events/projects.go
---
The projects module decides which project a request reaches and which project resources its caller may read or change.
Its layer in the module order is `L0`.
