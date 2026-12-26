---
title: Proof document service
parent: dispatch-documents
depends_on: {contracts: build, dispatch-duty: build, dispatch-events: build, dispatch-model: build, dispatch-platform: build, dispatch-pmdoc: build, dispatch-refs: build, dispatch-store: build, dispatch-text: build, dispatch-versions: build}
paths: [packages/envoy/internal/dispatch/docs]
---

Document work markers remain server-only even inside an admitted document write.
Narrow owner operations read and maintain them in the writer's transaction, preserving attribution from queued changes before those changes are sent.
