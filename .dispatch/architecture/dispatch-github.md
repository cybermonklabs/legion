---
title: Dispatch GitHub integration
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, clock, envoy-ci-evidence]
paths:
  - packages/envoy/internal/dispatch/githubapi
  - packages/envoy/internal/dispatch/githubreads
  - packages/envoy/internal/dispatch/githubapp
  - packages/envoy/internal/dispatch/brokertokens
  - packages/envoy/dispatchwire/github
  - packages/envoy/dispatchwire/events/github.go
  - packages/envoy/internal/dispatch/api/deps_github.go
  - packages/envoy/internal/dispatch/api/server_github_state.go
  - packages/envoy/internal/dispatch/api/testserver_github_test.go
  - packages/envoy/cmd/dispatch/boot_config_github.go
  - packages/envoy/cmd/dispatch/settings_github.go
  - packages/envoy/cmd/dispatch/settings_github_test.go
---
