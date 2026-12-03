---
title: Dispatch GitHub integration
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/githubapi
  - packages/envoy/internal/dispatch/githubreads
  - packages/envoy/internal/dispatch/githubapp
  - packages/envoy/dispatchwire/github
  - packages/envoy/dispatchwire/events/github.go
---
The GitHub module makes authenticated GitHub App calls, proxies GitHub reads, and records the reads Dispatch makes under its background leases.
Its layer in the module order is `L0`.
