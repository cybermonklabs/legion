---
title: Shared domain model
parent: dispatch-server
depends_on: [contracts, envoy-listener, dispatch-lib]
paths: [packages/envoy/internal/dispatch/model, packages/envoy/internal/dispatch/modeltest, packages/envoy/internal/dispatch/displaymodel, packages/envoy/internal/dispatch/specsource]
---

Force start's request and result models preserve the existing runtime wire shape.
`ForceStartStarted`, `ForceStartRefused` and `ForceStartPending` state the complete arms that the OpenAPI item-union registry publishes.
A refusal requires a nonempty prerequisite code and message.
Started carries no refusal fields, and pending carries only its request id, issue and state.
Request ids declare UUID format.
Persisted grant rows belong to the store, while `ForceStartGrant` remains the API's holder/person/token projection.
