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

Replay checks the complete set of recorded sources against one current-reader snapshot.
A denied source withdraws the answer rather than disappearing from that set.
Stored plan outcomes retain their copied plan and target protection.
Credential-reference validation and later-write detection use separate narrow owner operations; a hidden later writer is not named in the reversal answer.
