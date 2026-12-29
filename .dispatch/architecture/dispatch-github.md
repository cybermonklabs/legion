---
title: Dispatch GitHub integration
parent: dispatch-server
depends_on: {dispatch-lib: build, dispatch-platform: build, clock: build, envoy-ci-evidence: build, dispatch-store: build}
paths:
  - packages/envoy/internal/dispatch/githubapi
  - packages/envoy/internal/dispatch/githubreads
  - packages/envoy/internal/dispatch/githubapp
  - packages/envoy/internal/dispatch/githuboauth
  - packages/envoy/internal/dispatch/brokertokens
  - packages/envoy/internal/dispatch/api/apicode/github_codes.go
  - packages/envoy/internal/dispatch/api/apicode/github_conditions.go
  - packages/envoy/dispatchwire/github
  - packages/envoy/dispatchwire/events/github.go
<<<<<<< efa3892449f462ae17882c480f27da0b25634d52
  - packages/envoy/dispatchwire/events/github.go
=======
  - packages/envoy/cmd/dispatch/settings_github.go
  - packages/envoy/cmd/dispatch/settings_github_test.go
  - packages/envoy/internal/dispatch/api/deps_github.go
  - packages/envoy/internal/dispatch/api/server_github_state.go
  - packages/envoy/internal/dispatch/api/testserver_github_test.go
>>>>>>> 778a55f7524c0bae9b25a2ae50c98260bdcf159b
---
