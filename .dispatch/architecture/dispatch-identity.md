---
title: Dispatch identity
parent: dispatch-server
<<<<<<< 45bc301013dc8f1ed3c2244badc9bb5e4ee68b6f
depends_on: [envoy-listener, dispatch-lib, dispatch-platform, dispatch-projects]
=======
depends_on: {dispatch-lib: build, dispatch-platform: build, dispatch-projects: build}
>>>>>>> 162b61e30f967444ede8e8b9fc45cd9d321f3d83
paths:
  - packages/envoy/internal/dispatch/identity
  - packages/envoy/internal/dispatch/cipher
  - packages/envoy/dispatchwire/identity
  - packages/envoy/dispatchwire/events/identity.go
---
