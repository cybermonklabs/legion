---
title: Dispatch API handlers
parent: dispatch-server
depends_on: {contracts: build, clock: build, envoy-listener: build, envoy-ci-evidence: build, claude-envoy-bridge: runtime, daemon: runtime, envoy-client: runtime, pi-envoy: runtime, pi-shared: runtime, dispatch-lib: build, dispatch-platform: build, dispatch-live: build, dispatch-projects: build, dispatch-identity: build, dispatch-github: build, dispatch-graph: build, dispatch-issues: build, dispatch-documents: build, dispatch-docs: build, dispatch-pmdoc: build, dispatch-architecture: build, dispatch-priorities: build, dispatch-deploys: build, dispatch-delivery: build, dispatch-store: build, dispatch-legion: build, dispatch-asks: build, dispatch-posts: build, dispatch-checks: build, dispatch-agents: build, dispatch-search: build, dispatch-going: build, dispatch-usecases: build, dispatch-model: build, dispatch-versions: build, dispatch-web: runtime, dispatch-refs: build, dispatch-auth: build, dispatch-duty: build, dispatch-embedqueue: build, dispatch-events: build, dispatch-outbox: build, dispatch-telemetry: build, dispatch-text: build, dispatch-push: build}
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/draftstream, packages/envoy/internal/dispatch/inbox, packages/envoy/internal/dispatch/issuetree, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer, packages/envoy/internal/dispatch/prioritystore/prioritytest, packages/envoy/cmd/dispatch/settings_writing.go, packages/envoy/cmd/dispatch/settings_writing_test.go]
---

# Serialization invariants

Tree-bearing plan, workflow and event reads return every text and tree occurrence by streaming one immutable shaped value.
Content-derived validators include the selected content coding and compressor completion; a nonmatching conditional read streams that same value without another read or reshaping.
Routes with their own validators keep those rules.
Historical event omission acts on payload members without retaining the expanded answer.
The activity-feed cache bounds each streamed encoding it retains, not the response it returns.

The live relay and socket queues retain structured events and shared tree fragments.
Each event is one text WebSocket message.
An expired access epoch prevents output, and event progress advances only after successful message completion.
The existing replay allowance counts encoded event bytes without the socket wrapper and does not limit live delivery.
