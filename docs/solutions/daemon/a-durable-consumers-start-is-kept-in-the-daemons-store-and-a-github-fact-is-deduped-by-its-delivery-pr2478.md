---
title: "A durable consumer's start is kept in the daemon's store, and a GitHub fact is deduplicated by its delivery"
category: daemon
tags:
  - jetstream
  - durable-consumer
  - dedupe
  - processed-events
date: 2026-10-29
status: active
module: packages/daemon
---

# A durable consumer's start is kept in the daemon's store, and a GitHub fact is deduplicated by its delivery

- Checkpoint each durable consumer's acknowledged prefix in `intake_epochs`, independently of a
  fact's transaction. A missing durable starts at the checkpoint's next sequence. A new stream
  incarnation starts at the stream's first sequence.
- Record a retention or stream-restoration gap before recreating a durable. Hold Dispatch intake
  while its missing events are repaired; a coverage fence does not pass an unresolved gap.
  GitHub gaps use the daemon's start read. A seeded legacy position with no Dispatch event cursor
  falls back to boot listing and catch-up, and its warning names the range not re-read.
- Key a GitHub webhook fact by the envelope's `dedupe_key` (`github.<X-GitHub-Delivery>`). Not by
  `event_id`, which the listener mints per request, so a redelivery would be a new fact; and not by
  `dedupe_key` plus topic, because the listener copies one comment that mentions the trigger onto
  several topics under one key, and each copy is the same event.
- A dedupe key must outlive the ledger that holds it. `processed_events` is never pruned, and a
  checks settlement's `dedupe_key` can repeat once Envoy's CI record expires (7 days), so a
  settlement keeps its `event_id`; a reused key against a ledger that never forgets drops a real
  event.

## Evidence

- `packages/daemon/internal/intake/checkpoint_test.go` and `retention_repair_test.go`: a recreated
  consumer resumes from the completed prefix and a retained event waits for the lost events.
- `packages/daemon/internal/intake/dedupe_test.go`: a review that mentions the trigger, published
  on three topics and again with new event ids, applies once.
