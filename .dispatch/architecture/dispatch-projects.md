---
title: Dispatch projects and access
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-store: build}
paths:
  - packages/envoy/internal/dispatch/access
  - packages/envoy/internal/dispatch/privateprojects
  - packages/envoy/internal/dispatch/model/projects_model.go
  - packages/envoy/internal/dispatch/api/apicode/projects_codes.go
  - packages/envoy/internal/dispatch/api/apicode/projects_conditions.go
  - packages/envoy/dispatchwire/projects
  - packages/envoy/dispatchwire/events/projects.go
---

Inline credential resolution keeps the same visibility argument as ordinary viewer resolution.
Its deployment-wide privacy fact comes from a Boolean owner-run function in the protected statement's snapshot, not from the request-filtered project rows.
The function returns no project identity and grants no project content.
