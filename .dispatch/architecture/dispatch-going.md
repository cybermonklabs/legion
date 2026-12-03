---
title: Dispatch Going answers
parent: dispatch-server
depends_on: [dispatch-issues, dispatch-documents, dispatch-search]
paths:
  - packages/envoy/going
  - packages/envoy/internal/contracts/dispatch_tools_generated.go
  - packages/envoy/dispatchwire/going
  - packages/envoy/dispatchwire/events/going.go
---
The Going module asks language models to answer questions using Dispatch items and holds the generated catalogue of Dispatch tools those models can call.
Its layer in the module order is `L6`.
