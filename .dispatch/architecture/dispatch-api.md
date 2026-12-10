---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-docs, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

The merge-bot reports use the read-only `MergeBotRecords` dependency, composed
from the shadow, staging and tree-check readers. Each report helper retains its
own narrow reader rather than depending on bot state transitions.
