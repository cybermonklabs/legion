---
title: HNSW freeze live proofs
parent: dispatch-app
depends_on:
  dispatch-app: build
  dispatch-auth: build
  dispatch-hnsw-freeze: build
  dispatch-legion: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-refs: build
  dispatch-store: build
  dispatch-upkeep: build
  envoy: build
paths:
  - packages/envoy/internal/dispatch/hnswfreeze/freezetest
  - packages/envoy/cmd/dispatch-freeze-test
---
