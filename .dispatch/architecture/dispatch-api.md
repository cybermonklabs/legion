---
title: Dispatch API handlers
parent: dispatch-server
depends_on: {contracts: build, clock: build, envoy-listener: build, envoy-ci-evidence: build, claude-envoy-bridge: runtime, daemon: runtime, envoy-client: runtime, pi-envoy: runtime, pi-shared: runtime, dispatch-lib: build, dispatch-platform: build, dispatch-live: build, dispatch-projects: build, dispatch-identity: build, dispatch-github: build, dispatch-graph: build, dispatch-issues: build, dispatch-documents: build, dispatch-docs: build, dispatch-pmdoc: build, dispatch-architecture: build, dispatch-priorities: build, dispatch-deploys: build, dispatch-delivery: build, dispatch-store: build, dispatch-legion: build, dispatch-asks: build, dispatch-posts: build, dispatch-checks: build, dispatch-agents: build, dispatch-search: build, dispatch-going: build, dispatch-usecases: build, dispatch-model: build, dispatch-versions: build, dispatch-web: runtime, dispatch-refs: build}
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/draftstream, packages/envoy/internal/dispatch/inbox, packages/envoy/internal/dispatch/issuetree, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

Credential resolution attempts to record a proven or writer-named session's first project and users before the request writes content.
A failed record leaves the request usable only when authoritative deployment status shows public projects and full members; a later request retries that use.
A broker-proved session's person tie uses a short lock wait, then retries under the transaction bound unless the deployment is known public; that public bypass stays uncached, while other tie failures retain their existing refusal.
That bookkeeping never changes the session-owner ties used to address deliveries.
Every session-use transaction has a PostgreSQL time limit of at most five seconds and a shorter lock limit, preserving stricter active limits.

Agent control replies check the named session before validating the requested turn and refresh the recipient's access after the producer answers.
An admitted stop still records its withdrawals before that final response check, even if the caller disconnects or loses access.

Live delivery keeps raw settings, populations, job names and the generation's freshness verdict separate from recipient-visible answers.
Viewer-specific selection uses local projected display text, while job matching and grouping use the raw values.
Encoded answers and expiry results belong to the viewer-keyed cache; standalone freshness is projected at the frame writer.
The frame writer rejects an obsolete access epoch, and the all-public path adds no projection reads.

A committed empty document-removal answer remains replayable after its source row is physically removed.
Only the same caller, key, method and original path can select that retained answer, under its complete stored protection and the caller's current access.
The replay path rechecks the key and source absence after the ordinary caller and scope gates; it never claims a new key or invokes a write.

Background Rewrite and recovered Define context is read under a common-subject viewer while access is restricted, not under the system role that owns their execution.
Subjects admit only their recorded project, without person or session exceptions; a subject with no project fails before the model call.
Reader vocabulary is filtered to the recorded subject project before aggregation, and unplaced vocabulary is omitted.
First-attempt Define keeps the caller's own viewer, and the all-public background path keeps its system-reader input.
