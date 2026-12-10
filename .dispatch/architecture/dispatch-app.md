---
title: Dispatch application assembly
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-api, dispatch-model]
paths:
  - packages/envoy/cmd/dispatch
  - packages/envoy/cmd/merge-bot-check
  - packages/envoy/cmd/dispatch-seed
  - packages/envoy/internal/dispatch/app
  - packages/envoy/internal/dispatch/api/apitest
  - packages/envoy/internal/dispatch/cmd/seed-issue-shape
---

`TestMergeBotStagingRuntime` runs the Dispatch server, conflict worker, checker and operator
CLI against private Postgres, NATS, a local git origin and recorded GitHub responses.
Its `group`, `red`, `tree`, `tell`, `recovery`, `inactive` and `refs` subtests retain process,
HTTP and CLI traces plus `assertions.json` under the test's undeclared outputs directory.
`-control <name>` builds one deliberately faulty executable through a Go source overlay;
the assertions and the independent git-patch oracle stay unchanged.
Only `red`, `tree` and `recovery` use `merge_bot_runtime_fast`: one-second bot ticks,
two-second staging polls and a ten-second run-start grace, preserving the production ratios.
