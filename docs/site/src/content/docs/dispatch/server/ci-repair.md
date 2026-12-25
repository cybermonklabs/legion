---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains.
It uses a retained receipt to name each missed GitHub object, and publishes GitHub's answer on the CI lane for the intake to apply.

## What proves a loss

Before advancing its committed checkpoint, the intake compares the next sequence with the notification stream's first retained sequence.
A lower checkpoint proves a lost prefix only in the same stream incarnation.
The stream also holds non-CI messages, so a lost sequence does not on its own name a CI object.

For a lost prefix, the intake stores a durable cursor before it advances its checkpoint.
Recovery waits for the receipt intake to catch up to the retained boundary.
An unrelated-only prefix makes no GitHub call.

An unapplied receipt in the current stream can also prove loss inside the retained range:
the stream leader must report the receipt's exact raw sequence missing.
A retained copy, an unanswered lookup, or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.

Elapsed time alone does not record a known loss or authorize a GitHub request.

## What a covered range proves

The webhook listener stores each delivery's receipt in `ENVOY_CI_RECEIPTS` before it stores the copy in `ENVOY_CI_COPIES`, and answers GitHub with success only once both are stored.
A delivery it answered 5xx is asked again by Dispatch's [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/), for the GitHub App's webhook only.
No copy is stored without a receipt before it.
Before the receipt, the listener reads the copy stream's last sequence and identity: the receipt names the next sequence, and a delivery whose stream answers another identity than the listener holds is answered 5xx with nothing stored.
Each attempt at a delivery stores one receipt of its own before its copy, with no `Nats-Msg-Id`, so the receipt stream remembers no id for it and a receipt precedes its copy by no more than the length of one request.
A receipt names a lower bound of its copy's sequence: the copy takes that sequence or a later one when another copy lands first, and an attempt that finds the copy stored already names the sequence after it.
Dispatch keeps the lowest sequence any receipt of the delivery names, until the repair claims a read of the delivery's object or answers it; a receipt of an answered delivery into a replaced copy stream adds nothing.
Since the receipt's sequence is past every copy stored before the listener took the delivery, a GitHub read whose boundary reaches it was made after the delivery.
A loss range reads the object of every delivery that no copy or answer has covered and whose receipt names a sequence at or before the range's last copy, since a receipt named just before the range may have lost its copy in it; it reads them once the copy intake has applied every copy the stream retained when the range was recorded, so a copy that landed just after the range has covered its delivery by then.
A receipt whose copy was never stored names an object the repair reads once; until then, its context reads `ci_copy_not_applied`.
A status read of `ci-backfill --statuses-only` whose copy boundary, in the copy stream incarnation a receipt names, is at or past that receipt's sequence settles the receipt as the repair's own read does.
A read that settles a receipt settles the receipt's delivery, since it was made after the listener took that delivery: Dispatch records the delivery's GUID, object and context as settled, and every receipt row of that delivery reads settled, also its row in another copy stream incarnation, as when the listener took the delivery again after `ENVOY_CI_COPIES` was replaced.
Each row of a settled delivery keeps the answered sequence it had, so a later delivery's receipt into that incarnation takes no answer from one of them, and no other delivery reads the record.

A loss range is covered once Dispatch has applied every receipt stored up to a time at or after it observed the range (phase `ready` or `finished`, with a receipt stream incarnation).
Dispatch takes that proof only from the receipt durable `dispatch-ci-receipts` as the topology declares it, delivering every retained receipt (`DeliverAll`) with explicit acknowledgements and no delivery limit; a durable re-created with `DeliverNew`, another acknowledgement policy or a delivery limit can show a floor past receipts it never delivered or that Dispatch never applied, so no range covers until it is created as declared.
The intake records each receipt it commits, and when the durable's acknowledgement floor passes a retained receipt it never committed, it marks the floor unproved (`ack_unproved_at`): a limit set and removed again in place leaves its moved floor behind, so no range covers until the durable is created again from the topology.
That ledger starts where the intake's position stood when it first watched the durable, after the durable was created again, or on the first watch of this release (`ledger_from`), and the receipts below its start were never checked, so a range covers only once the receipt stream's first retained receipt is past that start: after an upgrade, create `dispatch-ci-receipts` again from the topology, or wait out the receipt stream's 72-hour retention.
Every copy the range lost was stored before that time, so its receipt was stored and applied too.
A receipt is stored up to the length of the listener's request before its copy, so the first proof of a range also needs `ENVOY_CI_RECEIPTS` to retain every receipt stored from a minute before the range's earliest copy, counted from the copy stream's creation for a range that starts at its first sequence; otherwise the range is unknown.
A listener of an earlier release could store a copy and stop before its receipt, so a range covers only under the CI lane's latest activation, when that activation's generation is above the highest one at the release's migration, its control was published more than 5 minutes after that migration, and the range's earliest copy came more than 5 minutes after the activation, the margin a fact needs to count as after an activation.
A control published before that, or applied by a build before the migration, never qualifies, however late it is applied.
A range that starts at a copy stream's first sequence counts its earliest copy from the stream's creation, since Dispatch may first observe the stream long after its first copies.
A listener that stores each receipt before its copy marks every receipt of `ENVOY_CI_RECEIPTS` `receipt_first`; Dispatch records the latest receipt of any kind without that mark, and while one was stored from 5 minutes before the latest activation on, no range covers under that activation.
Dispatch then logs that a listener that stores copies before their receipts wrote under the latest activation, and no lane gap clears until the lane is suspended and activated again more than 5 minutes after every such listener has gone.
Activate the lane only once every listener that stores copies, and every Dispatch process, runs this release or later, and more than 5 minutes after the last listener of an earlier release stored anything; before rolling either back past it, switch the lane to legacy, suspend it and drain the copy writers ([CI lane](/legion/dispatch/server/ci-lane/), "A planned shutdown of the copies").
The gate compares the activation's database time with the copy stream's time of the range's earliest copy, so activate after the roll has finished, not while it runs.
A receipt stored in `ENVOY_CI_RECEIPTS` before an operator replaces that stream is gone, and a copy stored while `ENVOY_CI_COPIES` is replaced can land with only a receipt that names the stream it replaced, so turn the copies off and suspend the lane before replacing either stream, and activate it again afterwards ([CI lane](/legion/dispatch/server/ci-lane/), "The evidence record").
A lane gap that a covered range holds whole stops marking statuses `status_before_lane_gap`:
a context with no receipt in it had no delivery, so its stored status is current, and a context with a receipt the repair has not answered reads `ci_copy_not_applied` until it does.
A gap that no covered range holds still marks every status stored before its end: one whose range is waiting, unknown or on the legacy stream, one of copies stored before the activation, and one whose extent is unknown.
The intake records a gap's extent when it measures a lost prefix, and the purge command records the extent of what it removes; a gap recorded for a consumer or a stream re-created under it has an unknown extent, and so has a gap row that holds none, which a build before this one wrote outside an operator purge.
A gap recorded for a copy left unworked past the copy stream's maximum age sits at a guessed sequence, the one after the intake's fetch, so its extent is unknown until the intake measures a lost prefix, after it, that starts at or before the first copy the durable had not acknowledged then and reaches past that copy: every copy that gap could have lost has left the stream by then, so the gap takes that prefix's extent.
A prefix that starts past that copy, as when the intake's checkpoint has passed it, leaves the gap's extent unknown, and so does every gap of a message left unworked on the notification stream, where the intake measures no prefix.
The merge window's view of a head stops being current when a covered range moves the gap end back, as when a new gap moves it forward.
The intake keeps two measured losses with an applied copy between them as two gap rows, so the loss range of each can clear its own.

## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects.
It sends object requests one at a time under the existing reconcile lease.
The durable cursor resumes unfinished work; it stays open for late receipts during the coverage window.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; commit statuses by repository, commit and context.
Duplicate receipts do not repeat a read that may have reached GitHub.
Denied, rate-limited or unusable answers leave the receipt unread.
Only a matching answer applied by the CI intake covers it.

## Logs and metrics

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage uses the existing `dispatch-ci-intake-gap` ERROR alarm, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch emits the alarm.

- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.
