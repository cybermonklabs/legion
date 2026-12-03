---
title: Dispatch identity
parent: dispatch-server
depends_on: [dispatch-lib, dispatch-platform, dispatch-projects]
paths:
  - packages/envoy/internal/dispatch/identity
  - packages/envoy/internal/dispatch/cipher
  - packages/envoy/dispatchwire/identity
  - packages/envoy/dispatchwire/events/identity.go
---
The identity module resolves callers to people and agents, manages sessions and credentials, and connects Dispatch to the secrets broker.
Its layer in the module order is `L0`, beside `projects`, which it may import.
