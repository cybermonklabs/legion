---
title: Dispatch API handlers
parent: dispatch-server
depends_on: [contracts, clock, envoy-listener, envoy-ci-evidence, claude-envoy-bridge, daemon, envoy-client, pi-envoy, pi-shared, dispatch-lib, dispatch-platform, dispatch-live, dispatch-projects, dispatch-identity, dispatch-github, dispatch-graph, dispatch-issues, dispatch-documents, dispatch-docs, dispatch-pmdoc, dispatch-architecture, dispatch-priorities, dispatch-deploys, dispatch-delivery, dispatch-store, dispatch-legion, dispatch-asks, dispatch-posts, dispatch-checks, dispatch-agents, dispatch-search, dispatch-going, dispatch-usecases, dispatch-model, dispatch-web]
paths: [packages/envoy/internal/dispatch/api, packages/envoy/internal/dispatch/openapifiles, packages/envoy/internal/dispatch/reviewer]
---

Force start uses the issue-event outbox, not a Dispatch-to-daemon mutation connection.
The collection POST creates `/issues/{key}/force-start-requests` and returns HTTP 201 with its id, issue and current state.
Its state is started, refused or pending, and pending reports no terminal outcome.
The existing item-state kind handles the daemon's PUT to `…/{request_id}/state`, with a body union keyed by state.
No new route kind or shape-rule exception is needed.
`force_start.go` records the resolved credential's authorization and `issue.force_start_requested` in one transaction.
The request stores the actual appended sequence, raw labels, canonical actor and act, credential kind, scopes and deadline.
`credentialPerson` shares ordinary act construction without requiring the unrelated person scope.
The operation requires only force-start, and an unconfigured project creates no request.

The daemon publishes its durable decision to the decision PUT.
`ownProjectDaemon` is the same exact own-project broker-session predicate the controller publisher uses.
It applies regardless of compatibility settings.
A decision is write-once, and delayed publication does not expire an existing daemon decision.
POST waits through the cross-process event relay with subscribe-before-read and durable rereads.
The existing `request_keys` recovery point binds the request id in the same transaction as authorization.
GET recovers `{request, result}` under issue read access without creating another action.

The grant inventory reads the actual explicit grants with only holder, giver and time.
Its `AllCredentialsRead` declaration admits every authenticated credential to that read alone.
A read-only token that carries a cut is still refused `403 AS_OF_TOKEN_NOT_SERVED`, as on every read that holds no past answer.
It writes nothing and grants no authority to another route.

The OpenAPI `itemUnions` registry describes both Force start result types as closed unions of their complete state arms.
It therefore requires the refusal's prerequisite, excludes refusal fields from started, and excludes every outcome field from pending.
The request id's UUID format matches the client schema.
The grant inventory projects store-owned audit rows into `model.ForceStartGrant`; credential and startup callers normalize logins before the store boundary.
