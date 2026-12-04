---
title: Dispatch use cases
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going]
paths: [packages/envoy/internal/dispatch/usecases]
---
The use-cases module is the home for operations that coordinate multiple Dispatch domains without implementing their SQL or HTTP routes.
Its layer in the module order is `use cases`, above the domain modules, each of which it may import.
A use case is a package `internal/dispatch/usecases/<op>`, and none exists yet.
