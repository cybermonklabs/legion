---
title: Dispatch GitHub integration
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, clock, envoy-ci-evidence, lone-cr-diagnostics]
paths:
  - packages/envoy/internal/dispatch/githubapi
  - packages/envoy/internal/dispatch/githubreads
  - packages/envoy/internal/dispatch/githubapp
  - packages/envoy/internal/dispatch/brokertokens
  - packages/envoy/internal/dispatch/api/apicode/github_codes.go
  - packages/envoy/internal/dispatch/api/apicode/github_conditions.go
  - packages/envoy/dispatchwire/github
  - packages/envoy/dispatchwire/events/github.go
---
