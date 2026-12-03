---
title: Dispatch issues
parent: dispatch-server
depends_on: [dispatch-graph, dispatch-projects, dispatch-identity, dispatch-github, dispatch-lib, dispatch-platform]
paths: [packages/envoy/dispatchwire/issues, packages/envoy/dispatchwire/events/issues.go]
---
The issues module is the home for issue operations and wire types.
Its layer in the module order is `L2`.
Issue handlers still run in the legacy API package.
