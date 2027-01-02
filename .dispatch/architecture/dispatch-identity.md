---
title: Dispatch identity
parent: dispatch-server
depends_on:
  clock: build
  contracts: build
  dispatch-api: build
  dispatch-auth: build
  dispatch-lib: build
  dispatch-platform: build
  dispatch-projects: build
  dispatch-store: build
  envoy: build
  envoy-listener: build
  weborigin: build
paths:
  - packages/envoy/internal/dispatch/identity
  - packages/envoy/dispatchops/credentialrequests
  - packages/envoy/dispatchops/grants
  - packages/envoy/dispatchops/me
  - packages/envoy/internal/dispatch/brokercall
  - packages/envoy/internal/dispatch/cipher
  - packages/envoy/internal/dispatch/model/identity_model.go
  - packages/envoy/internal/dispatch/api/apicode/identity_codes.go
  - packages/envoy/internal/dispatch/api/apicode/identity_conditions.go
  - packages/envoy/cmd/dispatch/settings_identity.go
  - packages/envoy/cmd/dispatch/settings_auth.go
  - packages/envoy/cmd/dispatch/settings_identity_test.go
  - packages/envoy/cmd/dispatch/settings_auth_test.go
  - packages/envoy/internal/dispatch/api/access/deps_identity.go
  - packages/envoy/internal/dispatch/api/core/deps_identity.go
  - packages/envoy/internal/dispatch/api/apitest/testserver/testserver_identity.go
  - packages/envoy/cmd/dispatch/signin.go
  - packages/envoy/internal/dispatch/api/apitest/routedrives/module_identity.go
  - packages/envoy/internal/dispatch/api/testdata/issue_key_census/identity.txt
  - packages/envoy/internal/dispatch/api/tests/sight/module_identity_test.go
  - packages/envoy/internal/dispatch/api/tests/rest/module_identity_test.go
  - packages/envoy/internal/dispatch/api/tests/routes/module_identity_test.go
  - packages/envoy/internal/dispatch/apptest/callerfixture/module_identity.go
---
