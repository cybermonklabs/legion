---
title: Event outbox that publishes events to NATS
parent: dispatch-platform
depends_on: {contracts: build, dispatch-docs: runtime, dispatch-duty: build, dispatch-events: build, dispatch-model: build, dispatch-store: build, dispatch-text: build, dispatch-posts: build, envoy-eventline: build, envoy-listener: build}
paths: [packages/envoy/internal/dispatch/outbox, packages/envoy/internal/dispatch/rolesend]
---

Legion plan and step record payloads go to one record subject selected by the issue project's stored visibility.
Private records use `private.<PROJECT>.notifications.dispatch.record.<PROJECT>.<KEY>.<type>`, while public records keep their public subject.
Missing visibility leaves the record owed for retry and produces no public record.
Each record keeps its existing independent outbox lane and message identity.
Plan records also keep their body-free task dependency wakes.
