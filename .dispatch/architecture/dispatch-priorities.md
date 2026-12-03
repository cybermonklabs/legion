---
title: Dispatch priorities
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-graph, dispatch-lib, dispatch-platform]
paths: [packages/envoy/dispatchwire/priorities, packages/envoy/dispatchwire/events/priorities.go]
---
The priorities module is the home for priorities and their wire types, including the links between a priority and the work that advances it.
Its layer in the module order is `L3`.
