---
title: Dispatch load tests
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-documents, dispatch-asks, dispatch-graph, dispatch-identity]
paths: [packages/envoy/loadtest]
---
The load-test module drives workloads against a running Dispatch server and measures their results.
Its layer in the module order is `load test`, beside the server's layers: no module imports it.
