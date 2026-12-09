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

The merge bot's staging contracts add contents-write and actions-write token
methods, a commit-root-tree reader, and check-run lookup and completion methods.
These methods return unsupported errors and send no request. Check-run contracts
also carry status and external identity; existing completed-check posts are unchanged.
