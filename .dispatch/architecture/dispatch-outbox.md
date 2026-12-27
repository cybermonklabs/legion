---
title: Event outbox that publishes events to NATS
parent: dispatch-platform
depends_on: {contracts: build, dispatch-docs: runtime, dispatch-duty: build, dispatch-events: build, dispatch-model: build, dispatch-projects: build, dispatch-store: build, dispatch-text: build, dispatch-posts: build, envoy: build, envoy-listener: build}
paths: [packages/envoy/internal/dispatch/outbox]
---

Publishing to NATS is not the final recipient authorization point.
The outbox checks the receiving registration's credential against the stored item's canonical protection; the listener checks again before relay and kept-copy release.
An unreadable verdict leaves delivery pending.
The application supplies canonical access callbacks so the platform outbox does not import the project-policy implementation.

Undelivered-role notes and summaries retain every counted source's protection, including required parties and author-only readers.
An unresolved summary stays unfilled, and bounded late-marker repair defers busy or unverifiable messages without blocking unrelated rows.
