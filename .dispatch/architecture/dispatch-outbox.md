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
Issue owner subjects and task dependency wakes use the target project's private lane when required by stored visibility.
A private issue event has no public legacy or canonical copy.
A dependency wake uses the target project's private lane when that project is private.
Missing source or target visibility leaves the wake owed.

A private source in another project wakes a target through a genuine event owned by the target issue.
The broker allocates that event through the event table's existing insert default and commits its internal source/target association in the same transaction.
Its wire payload contains only the target event's `id`, `issue_key`, `project` and `type`; its receipt and time also belong to that target event.
The source and target association is withheld from `dispatch_reader`.
The new event advances target history, `last_seq`, `last_event_at`, `updated_at` and the latest-event projection.
It can change list ordering and can make a conditional target write stale.
It therefore exposes the timing of target reconciliation, although it carries no source metadata.

The broker marks new dependency sources in their source transaction.
Before a readable foreign pair sends its source receipt, the publisher commits that pair's legacy send mode.
Both facts survive restart; an empty receipt set alone never classifies an older source as new.
Each pair retains its original send mode, and a completed legacy pair is recognised only by its exact canonical wake in `published_destinations`.
A refusal or `published_at` stamp does not prove that the pair received a wake.
An unresolved hidden legacy pair remains owed until the privacy transition resolves it.
Contention changes no attempt or retry state.
An already-due retry waits 50 ms after contention, while an earlier future retry keeps its delay and failures retain their normal backoff.
Pairs that need a write are read again under their locks after the snapshot plan, and completed legacy work records its association before returning.
Pending target rows are read only through their internal mapping, while older publishers continue to exclude pending rows.
An activation barrier must separately exclude old writers, publishers and their in-flight sends before privacy changes; the pending marker establishes no such barrier.
