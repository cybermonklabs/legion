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
  while its missing events are repaired; a coverage fence does not pass an unresolved gap. The
  repair reads Dispatch's global log from below its checkpoint's event id to past the first message
  the stream still holds, by creation time (`dispatchReorderWindow`), since Dispatch publishes the
  events of different issues out of id order; `processed_events` drops what applied already. Its
  low bound is the window below the consumer's chain start too, not the chain start: an event
  created before the consumer and published after it is the consumer's to apply. Skip, though, an
  issue event (created, updated, closed) older than an issue event of that issue already applied
  (`dispatch_issues.applied_seq`): a Dispatch fact applies its own event's issue, and an
  unrecorded issue has no record to fence an older one. Never skip any other event by that
  sequence: it counts issue events alone, so it says nothing of whether an ask's answer or a
  document's approval below it is stale. Count an event created before the window that the
  consumer would apply (decoded as its live delivery is) and close the gap as given up, never skip
  it in silence.
  GitHub gaps use the daemon's start read, counting a pull request GitHub answers 404 or 410 for as
  covered. Never give a Dispatch gap up while no read of its log past the failing events answers:
  its events would be lost with no record; back off and keep the gate shut. Judge that by a read
  past the run, never by the log's first event, which answers through a partial outage and fails
  for one bad event; read past every event first, at an id drawn anew each time so no cached answer
  stands in, so a log that answers nothing costs one read, not a doubling through ids no event has.
  Give up only a failing event, or the run of events a failing page narrows to, each with its own
  record that counts its tries. Apply nothing past the first run not given up, since a later event
  can follow one of its events (an ask's answer its ask); read on past it only to note the later
  runs, so their bounds count down together, and apply from the run's start on the next pass. Keep
  how far the passes got and read on from there; count a page's events only once the page is done,
  so a page read again counts nothing twice; give up a run longer than a page in parts of a page,
  since a replay reads its run in one read. A run a read past it answers with an event is real
  wherever it starts; one only an empty page past the log's end marks may end at ids the log never
  held, so give up no part of it that starts past the first Dispatch event the stream holds after the
  gap, and believe no such end past the newest one, the largest Dispatch event id the stream holds
  past the gap (not its last message's: Dispatch publishes out of id order): hold that gap as
  waiting for the outbox, not as the log down. Read that newest from the reorder window before the
  stream's last Dispatch message that names an event alone (a fleet start's announcement names
  none), where the window's own assumption puts it, so its cost does not grow with the gap's age
  or the daemon's restarts. Search no further than 2^20 ids past it,
  and fail the pass on a read of it that fails, never reading it as none. Keep the repair's
  last error and that held case on the gap, so the state says why it is open. Give up at once a
  stored event that does not decode: every try reads the same bytes.
  A GitHub repair that keeps failing is given up, and the state shows the given-up gap for a day.
  A Dispatch gap with no event cursor stops intake; the restart's boot listing and catch-up cover it.
- Start a durable's fetch and register its stop under the mutex that closes its gate: a gap closed
  between them finds nothing to stop, and the old handle pulls the durable made again by name.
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
