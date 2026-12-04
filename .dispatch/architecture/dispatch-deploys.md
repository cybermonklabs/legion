---
title: Dispatch deploys and delivery
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-github, dispatch-lib, dispatch-platform]
paths:
  - packages/envoy/internal/dispatch/deliveryaudit
  - packages/envoy/internal/cistore/reader.go
  - packages/envoy/dispatchwire/deploys
  - packages/envoy/dispatchwire/events/deploys.go
---
The deploys module tracks pull requests, workflows, and deployments, and reads CI records to decide whether a pull request can advance through the merge window.
Its layer in the module order is `L3`.
