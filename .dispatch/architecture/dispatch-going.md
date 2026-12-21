---
title: Dispatch Going answers
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-documents, dispatch-search]
paths:
  - packages/envoy/going
  - packages/envoy/internal/dispatch/toolspec
  - packages/envoy/dispatchwire/going
  - packages/envoy/dispatchwire/events/going.go
---

The Dispatch server and its command-bar agent share `going/agentwire`. Its
`agent/v1` protocol uses one Unix socket connection per call, so a claim or
lease renewal can wait without holding up other calls. The package defines
the messages and their size limits; it does not start either process.
