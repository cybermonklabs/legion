---
title: Seeded corpora of the issue list and the lists
parent: dispatch-store
depends_on: [dispatch-events, dispatch-model, dispatch-refs]
paths: [packages/envoy/internal/dispatch/store/storetest/issuelistseed, packages/envoy/internal/dispatch/store/storetest/listseed]
---
The corpora that the issue list's and the lists' tests and load runs read, each written into a migrated Dispatch database through no Go writer of the server.
`issuelistseed` writes the issue list's corpus in production's shape by `COPY` and SQL in one transaction, at production's sizes, as an access tree, or as one project of a given size, and answers what it wrote, so a test or the load mix reads by key.
`listseed` writes the lists' corpus by set-based SQL inserts: a roster of sessions with their events and asks, people with marks of every kind and direct threads to sessions, an issue with many comments and events, and a document with many comments.
The `D/api` tests seed both, and the load harness's `loadgen` seeds both on the stack (`seed-issue-lists`, `seed-lists`).
