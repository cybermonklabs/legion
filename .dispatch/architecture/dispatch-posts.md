---
title: Dispatch posts
parent: dispatch-server
depends_on:
  contracts: build
  dispatch-api: build
  dispatch-asks: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-outbox: build
  dispatch-pmdoc: build
  dispatch-text: build
  release-engineering: build
paths:
  - packages/envoy/internal/dispatch/outbox/copyrule
  - packages/envoy/internal/dispatch/releaseonepin
  - packages/envoy/internal/contracts/release_one_frames_test.go
  - packages/envoy/internal/dispatch/model/posts_model.go
  - packages/envoy/internal/dispatch/api/apicode/posts_codes.go
  - packages/envoy/internal/dispatch/api/apicode/posts_conditions.go
  - packages/envoy/dispatchbody
  - packages/envoy/dispatchwire/posts
  - packages/envoy/internal/dispatch/api/conversations/deps_posts.go
  - packages/envoy/internal/dispatch/api/core/deps_posts.go
  - packages/envoy/internal/dispatch/api/conversations/server_comments_state.go
  - packages/envoy/internal/dispatch/api/core/server_comments_state.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_posts.go
---
