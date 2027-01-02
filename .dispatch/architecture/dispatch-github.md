---
title: Dispatch GitHub integration
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-api: build
  dispatch-auth: build
  dispatch-duty: build
  dispatch-issues: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-platform: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
  envoy-ci-evidence: build
  envoy-listener: build
paths:
  - packages/envoy/internal/dispatch/github
  - packages/envoy/internal/dispatch/githubapi
  - packages/envoy/internal/dispatch/githubreads
  - packages/envoy/internal/dispatch/githubapp
  - packages/envoy/internal/dispatch/githuboauth
  - packages/envoy/internal/dispatch/brokertokens
  - packages/envoy/internal/dispatch/api/github
  - packages/envoy/internal/dispatch/api/apicode/github_codes.go
  - packages/envoy/internal/dispatch/api/apicode/github_conditions.go
  - packages/envoy/dispatchops/snippets
  - packages/envoy/dispatchwire/github
  - packages/envoy/dispatchwire/events/github.go
  - packages/envoy/cmd/dispatch/settings_github.go
  - packages/envoy/cmd/dispatch/settings_github_test.go
  - packages/envoy/internal/dispatch/api/github/deps_github.go
  - packages/envoy/internal/dispatch/api/core/deps_github.go
  - packages/envoy/internal/dispatch/api/core/server_github_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver_github.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_github.go
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_github.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/github.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_github_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_github_test.go
  - packages/envoy/internal/dispatch/apptest/callerfixture/module_github.go
---
