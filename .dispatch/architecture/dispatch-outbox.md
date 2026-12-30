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
  dispatch-projects: build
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

Each send on an owner subject and each dependency wake is placed by a reading of its project's visibility and newest switch, made after the batch was read and used for at most five seconds.
A project whose visibility and newest switch disagree takes the private subject.
An event written while its project was private takes the private subject for good, also once the project is public again.
An event that does not say what its project was at the write goes out in public only where the project never had a switch.
Each reading has its own bus window, which refuses a write past the reading's life; the send is then decided again, and after three expired readings its event waits with no attempt counted.
An issue, project or document event carries that reading as `sent_visibility` and `sent_revision`.

A private event of these families has no public copy, and keeps the message identity of its public project-keyed subject.
Legion plan and step record payloads go to one record subject, public or private by the same rule for the issue's project, and have the message identity of the public one in both cases.
Missing visibility leaves the event owed for retry and produces no public copy.
A reading that fails, or takes longer than one second, is asked once for its batch: the sends that need it wait with no attempt counted, and copies to agents and roles go on.

A dependency wake within one project takes the lane of the event behind it.
A wake of an issue in another project takes the lane of that project, whatever the project of the event behind it.
Where the event behind it is of a public project, that event sends the wake, on the lane that the woken issue's project has at the send, and the wake names of that event only its number and time.

A private source in another project wakes a target through a genuine event owned by the target issue.
The broker allocates that event through the event table's existing insert default and commits its internal source/target association in the same transaction.
The event says whether the target's project was private at its write, and takes its lane by that and by the reading at the send, as every event of that project does.
Its wire payload has the form of every dependency wake; its `id` and `project` are those of the target event and its project, and its receipt and time also belong to that target event.
The source and target association is withheld from `dispatch_reader`.
The new event advances target history, `last_seq`, `last_event_at`, `updated_at` and the latest-event projection.
It can change list ordering and can make a conditional target write stale.
It therefore exposes the timing of target reconciliation, although it carries no source metadata.

Before a readable foreign pair sends its wake under the source's receipt, the publisher commits that pair's inline wake, which survives restart.
A completed inline pair is recognised only by its own wake in `published_destinations`, on the public or the private lane.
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

A private subject that the NATS server refuses, or that the stream does not capture, leaves its event owed with an attempt counted.
Its owner's later events wait behind it, and other owners' events go on.
