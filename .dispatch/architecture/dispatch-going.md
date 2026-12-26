---
title: Dispatch Going answers
parent: dispatch-server
depends_on: {dispatch-issues: build, dispatch-documents: build, dispatch-search: build, dispatch-graph: build, dispatch-store: build, dispatch-lib: build}
paths:
  - packages/envoy/going
  - packages/envoy/internal/dispatch/goingplan
  - packages/envoy/internal/dispatch/goingrun
  - packages/envoy/internal/dispatch/goingtools
  - packages/envoy/internal/dispatch/toolspec
  - packages/envoy/internal/dispatch/api/apicode/going_codes.go
  - packages/envoy/internal/dispatch/api/apicode/going_conditions.go
  - packages/envoy/dispatchwire/going
  - packages/envoy/dispatchwire/events/going.go
---

Replay checks the complete set of retained inputs from `going_request_sources`, Going `item` events and both `going_request_posts` arms against one current-reader snapshot through `refs.ShortCardSourcesReadable`.
Retained evidence rows and `item` event payloads enforce stored canonical source and copy protection for `dispatch_app` and are excluded from the read login; a narrow credential-bound owner rule (`store.OwnerReadsGoingReplayEvidence`) enumerates the complete internal input set so a denied or unknown source withdraws the whole answer without exposing raw identities.
Actual item authorization always runs as the caller under the shared snapshot.
An open stream retains only its original admitted run and credential.
If a later snapshot hides that run, the owner boundary reads only its ending sequence and the stream emits a synthetic withdrawal, never stored frames.
Stored plan outcomes retain their copied plan and target protection.
Credential-reference validation and later-write detection use separate narrow owner operations; a hidden later writer is not named in the reversal answer.
