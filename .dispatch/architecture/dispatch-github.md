---
title: Dispatch GitHub integration
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, clock, envoy-ci-evidence]
paths:
  - packages/envoy/internal/dispatch/githubapi
  - packages/envoy/internal/dispatch/githubreads
  - packages/envoy/internal/dispatch/githubapp
  - packages/envoy/dispatchwire/github
  - packages/envoy/dispatchwire/events/github.go
---

Merge-state subscription discovery reads the installation's repository catalog through the configured App client and shared paging helper.
The fresh discovery method bypasses the repository cache without replacing it; ordinary cached callers retain their shared fetch budget.
The client's existing authentication, request context, rate limits and process-wide counter apply to both paths.

