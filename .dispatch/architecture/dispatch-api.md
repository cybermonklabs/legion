---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, clock, envoy-listener, claude-envoy-bridge, daemon, envoy-client, pi-envoy, pi-shared, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model, dispatch-web]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

`GET /api/v2/events/pages` reads independent event pages for 1 to 50 distinct issue keys, with one `events_limit` from 1 to 200 (default 200).
Repeated `issue_before=KEY:SEQ` parameters set exclusive per-issue cursors; events are newest first and contain only `seq`, `type`, `created_at` and the existing actor representation.
Each issue has its own page or `ISSUE_NOT_FOUND` error, and the read fetches no payload, attaches no tree and counts no total.
Authentication, read-only-token admission and cut refusals match the v2 per-issue events route.
