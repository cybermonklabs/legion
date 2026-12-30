---
title: Event outbox that publishes events to NATS
parent: dispatch-platform
depends_on:
  clock: build
  contracts: build
  dispatch-asks: build
  dispatch-asks-rows: build
  dispatch-docs: runtime
  dispatch-duty: build
  dispatch-events: build
  dispatch-graph: build
  dispatch-lib: build
  dispatch-model: build
  dispatch-posts: build
  dispatch-store: build
  dispatch-text: build
  envoy: build
  envoy-eventline: build
  envoy-listener: build
paths: [packages/envoy/internal/dispatch/outbox, packages/envoy/internal/dispatch/rolesend]
---

Delivery values are keyed by event id in `event_delivery_state`; outstanding schedules are in `event_delivery_queue`.
Settlement shares one statement with recipients and graph delivery rows.
One settlement writes every owner whose last answer is in by then, and the answers that arrive while it runs are taken before the next one.
A settlement that the database refuses for its data is written again owner by owner within the same time limit, so only the owner whose data is refused stays unrecorded.
After any other failure, every owner not yet recorded stays unrecorded.
The events of an owner left unrecorded are sent again under the same message ids.
The compatibility phase mirrors changed values to `events`; the gated state-only phase updates state alone.
In both phases settlement locks its events in id order before their state.
The store README defines the release and rollback gates.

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

Before a readable foreign pair sends its wake under the source's receipt, the publisher commits that pair's inline wake, which survives restart.
A completed inline pair is recognised only by its exact canonical wake in `published_destinations`.
A refusal or `published_at` stamp does not prove that the pair received a wake.
A private source whose pair has neither that receipt nor a target event always appends a target event, whether or not an inline wake is recorded.
The recorded inline row becomes the mapped row in the transaction of the new event, so the pair keeps one row and gets at most one target event.
The source event then owes that target nothing.
An inline wake that was stored but whose answer was lost can be followed by the target's own wake; the target reads its current task state twice, which changes nothing.
A busy pair defers its source owner without consuming a failed-send attempt or changing its retry schedule.
After a successful scan, expiry pass and retry read, the publisher retries contention after at most 50 ms of scheduled service time; failures retain their normal backoff.
An already-due stored retry waits 50 ms when the scan is contended, while an earlier future retry keeps its remaining delay.
A mapped pair or a completed legacy pair with its association returns before target locks; a pair that still needs a write is read again under the bounded locks.
The hidden-target lock probe restores its caller's exact lock timeout before appending, associating or committing the target.
Read-only backlog resolution uses the same pair planner within its repeatable-read snapshot, taking no owner lock and writing no pair or target event.
A wake that the next send appends counts there as owed by its source event, even where that event's record refuses the inline wake, and it names the target alone.
Once the append commits, the target event's queue row counts it in place of the source event, so no snapshot misses an owed wake or counts it under both.
Pending target rows are read through `outbox_task_reconciliation_queue`, which holds exactly the unpublished mapped targets and their authoritative retry schedule.
The mapping table, its queue and the trigger that schedules a mapped pair, inserted or changed from an inline one, are created in one migration after delivery state exists.
State changes refresh that membership by target id without changing the committed event.
Older publishers continue to exclude pending rows.
An activation barrier must separately exclude old writers, publishers and their in-flight sends before privacy changes; the pending marker establishes no such barrier.
