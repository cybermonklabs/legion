---
title: Shared domain model
parent: dispatch-server
depends_on: {contracts: build, dispatch-auth: build, dispatch-store: build, envoy-listener: build}
paths: [packages/envoy/internal/dispatch/model, packages/envoy/internal/dispatch/asks, packages/envoy/internal/dispatch/rank, packages/envoy/internal/dispatch/identity]
---
The shared domain model of Dispatch, with three small packages that many writers share. `model` defines the entities that Dispatch stores and sends, which the API, the document service and the other packages of the server share. `asks` holds what every writer of an ask shares: the followers of an ask and the one writer of its answer state (`Settle`). `rank` makes the sortable fractional keys that set the order of issues. `identity` finds the person of a Dispatch request, named by a lowercase email, and checks that a person who signed in can still use Dispatch (`Membership`).
