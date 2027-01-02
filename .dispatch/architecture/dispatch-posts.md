---
title: Dispatch posts
parent: dispatch-server
depends_on:
  contracts: build
  dispatch-api: build
  dispatch-asks: build
  dispatch-attempts: build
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
  - packages/envoy/internal/dispatch/api/apitest/module_posts.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/module_posts.go
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_posts.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/posts.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_posts_test.go
  - packages/envoy/internal/dispatch/api/tests/delivery/module_posts_test.go
  - packages/envoy/internal/dispatch/api/tests/documents/module_posts_test.go
  - packages/envoy/internal/dispatch/api/tests/issues/module_posts_test.go
  - packages/envoy/internal/dispatch/api/tests/legion/module_posts_test.go
  - packages/envoy/internal/dispatch/api/tests/rest/module_posts_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_posts_test.go
  - packages/envoy/internal/dispatch/apptest/callerfixture/module_posts.go
---
