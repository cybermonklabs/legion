---
title: HNSW freeze live proofs
parent: dispatch-app
depends_on:
  dispatch-app: build
  dispatch-hnsw-freeze: build
  dispatch-legion: build
  dispatch-platform: build
  dispatch-pmdoc: build
  dispatch-store: build
paths:
  - packages/envoy/internal/dispatch/hnswfreeze/freezetest
  - packages/envoy/cmd/dispatch-freeze-test
---
