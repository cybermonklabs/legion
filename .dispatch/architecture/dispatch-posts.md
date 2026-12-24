---
title: Dispatch posts
parent: dispatch-server
depends_on: {dispatch-asks: build}
paths:
  - packages/envoy/internal/dispatch/outbox/copyrule
  - packages/envoy/internal/dispatch/model/posts_model.go
  - packages/envoy/internal/dispatch/api/apicode/posts_codes.go
  - packages/envoy/internal/dispatch/api/apicode/posts_conditions.go
  - packages/envoy/dispatchbody
  - packages/envoy/dispatchwire/posts
  - packages/envoy/dispatchwire/events/posts.go
  - packages/envoy/internal/dispatch/api/deps_posts.go
  - packages/envoy/internal/dispatch/api/server_comments_state.go
  - packages/envoy/internal/dispatch/api/testserver_posts_test.go
---
