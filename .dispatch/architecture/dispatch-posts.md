---
title: Dispatch posts
parent: dispatch-server
depends_on: [dispatch-asks]
paths:
  - packages/envoy/internal/dispatch/outbox/copyrule
  - packages/envoy/dispatchbody
  - packages/envoy/dispatchwire/posts
  - packages/envoy/dispatchwire/events/posts.go
---
The posts module holds the rules for copying and rendering the bodies of Dispatch comments and messages.
Its layer in the module order is `L5`.
