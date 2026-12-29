---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains.
It uses a retained receipt to name each missed GitHub object, and publishes GitHub's answer on the CI lane for the intake to apply.

## What proves a loss

Before advancing its committed checkpoint, the intake compares the next sequence with the first retained sequence of `ENVOY_CI_COPIES`.
A lower checkpoint proves a lost prefix only in the same stream incarnation.
A lost sequence does not on its own name a CI object.

For a lost prefix, the intake stores a durable cursor before it advances its checkpoint.
Recovery waits for the receipt intake to catch up to the retained boundary.

A retained copy or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.


## What a covered range proves

The webhook listener stores each delivery's receipt in `ENVOY_CI_RECEIPTS` before it stores the copy in `ENVOY_CI_COPIES`, and answers GitHub with success only once both are stored.
A delivery it answered 5xx is asked again by Dispatch's [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/), for the GitHub App's webhook only.
No copy is stored without a receipt before it.
Before the receipt, the listener reads the copy stream's last sequence and identity: the receipt names the next sequence, and a delivery whose stream answers another identity than the listener holds is answered 5xx with nothing stored.
Each attempt at a delivery stores one receipt of its own before its copy, with no `Nats-Msg-Id`, so the receipt stream remembers no id for it and a receipt precedes its copy by no more than the length of one request.
A receipt names a lower bound of its copy's sequence: the copy stream's last sequence as that attempt read it, plus one, so the copy takes that sequence or a later one when another copy lands first, and an attempt that finds the copy stored already names a sequence after it.
Dispatch keeps the lowest sequence any receipt of the delivery names, whatever order the receipts are applied in; a receipt row holds no claim or answer of its own, so nothing on it stops a lower bound.
A receipt of the delivery into a replaced copy stream is a debt of its own, which nothing proved in the earlier stream covers.
A listener of an earlier release stores its receipt after the copy, naming the copy's own sequence.
Since the receipt's sequence is past every copy stored before the listener took the delivery, a GitHub read whose boundary reaches it was made after the delivery.
A loss range reads the object of every delivery that no copy or answer has covered and whose receipt names a sequence at or before the range's last copy, since a receipt named just before the range may have lost its copy in it; where the stream retained copies past the range when the range was recorded, it reads them once the copy intake has applied through those copies or the stream holds none of them any more, so a copy that landed just after the range has covered its delivery by then or is lost itself.
The intake's committed position is the highest copy it committed, which can pass a copy it handed back for a retry, so the repair also needs the copy durable's acknowledgement floor at or past those copies, from the durable the position records, delivering every copy with explicit acknowledgements and no delivery limit as the topology declares it.
A receipt whose copy was never stored names an object the repair reads once where a covered loss range reaches the sequence the receipt names; until it does, its context reads `ci_copy_not_applied`.
Before it reads, the repair checks the copies the stream retains up to the read's boundary, past the copy durable's acknowledgement floor and the receipt's lower bound, under the object's repository and kind.
Where one of them is the receipt's own delivery, or more than 256 are there to check, the copy intake can still apply that copy, so the repair claims and reads nothing for the receipt in that pass, and reads it once its copy is gone.
GitHub matches status contexts without case, so an unanswered status receipt also withholds a stored status whose context matches the receipt's without case.
A receipt of a commit status names that status's `created_at` and GitHub id (`status_created_at`, `status_id`), and a read settles it only where its answer holds a status of that context, spelled as the receipt spells it, that GitHub created at or after that time: a read whose boundary reaches the receipt began after the listener took the delivery, but GitHub's list can still answer the status held before it.
A status of the receipt's own second settles it only with an id at or above the receipt's.
The loss repair reads such a receipt's context from the first page of the commit's REST status list, newest first, which names each status with its GitHub id, so one request settles it whatever second its status has.
Only where that page holds no status of the context, spelled as the receipt spells it, does it read the context through GitHub's GraphQL, which names the context's current status and no numeric id, so that answer settles only a receipt of an earlier second.
An id-less read of a stored status's second replaces nothing, whatever position its read began at, and confirms the stored status only where its read began at or after the context's last message and it gives the same state, description and target.
Such a read never clears a body-omitted marker of its context, since the marker dropped its status's id and GitHub documents no order within one second: a read that names the stored status by its id as the context's newest, a newer status, or a later delivery clears it, and until then the stored status is not served.
No read or delivery of a status older than the stored one clears a marker.
The repair keeps what a read proves on the key the read names, not on receipt rows: the copy stream and its epoch, the repository, kind, object id, context and attempt, and the head for a commit status alone.
A verified answer adds a proof to its key at the answer's head (`ci_receipt_proofs`): its copy boundary and, for a commit status, the newest status version it showed.
A receipt of the key at or below both is covered, whether it was stored before or after the answer.
Two answers that each prove what the other does not both stay.
A status answer read through GraphQL names no id, so it covers no receipt of its own second.
A read runs under a claim of its key (`ci_receipt_repairs`), with a generation and a lease of 30 minutes, and the request's deadline is the claim's end, so a read paused past its lease sends nothing.
The CI intake ends the claim of the read's own generation when it applies the answer; an answer of an older generation still adds its proof and leaves a newer claim alone.
A read whose answer is lost is read again once the lease ends.
Before it publishes an answer, the read stores it in `ci_repair_outbox`, in a transaction that first locks its key's claim row.
A covering answer, and a 404, 410, 422 or too-large answer, then holds the claim for a day from its first store, so an answer the intake has not applied yet costs at most one more read of its key a day for each stored answer, counted by `envoy_dispatch_ci_repair_rereads_total{reason="stored_answer"}`.
A second store of the same answer leaves the claim's end where the first store put it, and a store holds only the claim of its own generation.
Each pass first publishes the answers that earlier passes stored and did not publish, as when a process stopped between the store and the publish, under the message ids they were stored with, so the notification stream keeps one copy of each.
A terminal answer ends reads of its status version only once the broker has stored it, and then releases its claim.
A pass publishes at most 1000 stored answers, those whose publish failed the fewest times first.
Where a publish fails, the stored answers of its subject wait 5 minutes, twice as long after each further failure and at most an hour, and the pass goes on with other subjects until 3 subjects fail in a row.
No pass publishes an answer stored 71 hours or more before, past what the stream's 72-hour duplicate window remembers, or stored before the notification stream was replaced: it deletes the answer, and the claim's lease ends 30 minutes after the store at the latest, so the key is read again.
An answer stored for a copy stream incarnation that was since replaced is deleted, and its claim released.
An answer that does not decode to the message its row names is set aside, logged at ERROR, and its claim's lease ends the same way.
The pass runs under the reconcile lease, so its NATS calls do not wait for a lost connection: it ends at the first call that lost it, and the stored answers wait for the next pass.
A claim hides no receipt: while it lives, the key's receipts stay owed and in the loss scan, and only a second read of the key waits.
A read whose first request the pass's request budget refuses sends nothing, releases its claim and counts as no read.
Once any request of a read went out, its claim stays until the lease ends, also where the budget refuses a later request of the read.
A denied, rate-limited or server-error answer tells nothing of the object, so the receipt is read again once the claim's lease ends.
A 404, 410 or 422 answer, or a body too large for the GitHub client or for the hub (which then stores the answer with no body), ends reads of the receipt's status version through the answer's boundary (`ci_receipt_ends`): the receipt is no longer owed, and it stays uncovered evidence, its context reading `ci_copy_not_applied`.
An answer that shows neither the receipt's object nor its status version counts one read of that version, and after 3 such reads reads of the version end the same way.
A proof added later starts the count again for a version it proves only where its copy boundary reaches every receipt of that version, so a late proof through an earlier copy leaves the count of a later receipt.
A GraphQL read after the status list that the pass's request budget refuses is never sent and counts as none of the three; the status list request went out, so the claim stays until its lease ends.
A receipt of an earlier release names no creation time and settles as before.
A delivery receipted by a listener of this release and one of the release before takes the version from whichever receipt names it.
Learning or changing a row's status version drops the mark the loss scan wrote on it (`covered_seq`), in the database, so a write by the release before drops it too, and the row is owed and in the loss scan again; the coverage an applied copy gives is not a debt and stays.
Each Dispatch process of this release records that it repairs receipts by key (`server_process_ci_receipt_repair`).
While a live process of the release before serves, the receipt coverage reads that release's rule (`answered_through`) and the repair pass of this release does nothing.
Once none is left, the coverage reads only the proofs, the marks and the facts, and a mark the release before wrote covers nothing.
A rollback needs no step: a process of the release before registers nothing, and the coverage reads that release's rule again while the process lives.
A status read of `ci-backfill --statuses-only` whose copy boundary, in the copy stream incarnation a receipt names, is at or past that receipt's sequence settles the receipt as the repair's own read does.

A loss range is covered once Dispatch has applied every receipt stored up to a time at or after it observed the range (phase `ready` or `finished`, with a receipt stream incarnation).
Dispatch takes that proof only from the receipt durable `dispatch-ci-receipts` as the topology declares it, delivering every retained receipt (`DeliverAll`) with explicit acknowledgements and no delivery limit; a durable re-created with `DeliverNew`, another acknowledgement policy or a delivery limit can show a floor past receipts it never delivered or that Dispatch never applied, so no range covers until it is created as declared.
The intake records each receipt it commits, and when the durable's acknowledgement floor passes a retained receipt it never committed, it marks the floor unproved (`ack_unproved_at`): a limit set and removed again in place leaves its moved floor behind, so no range covers until the durable is created again from the topology.
That ledger starts where the intake's position stood when it first watched the durable, after the durable was created again, or on the first watch of this release (`ledger_from`), and the receipts below its start were never checked, so a range covers only once the receipt stream's first retained receipt is past that start: after an upgrade, create `dispatch-ci-receipts` again from the topology, or wait out the receipt stream's 72-hour retention.
Every copy the range lost was stored before that time, so its receipt was stored and applied too.
A receipt is stored up to a minute before its copy, and each hub server's clock may be up to the 5-minute margin off the database's, so the receipt stream's clock may run ten minutes behind the copy stream's: the first proof of a range also needs `ENVOY_CI_RECEIPTS` to hold every receipt it stored from eleven minutes before the range's earliest copy, counted from the copy stream's creation for a range that starts at its first sequence; a stream that dropped a receipt stored before that time (its first retained receipt is later) leaves the range unknown, and a stream that dropped none proves it however short its age limit.
A listener of an earlier release could store a copy and stop before its receipt, so a range covers only under the CI lane's latest activation, when that activation's generation is above the highest one at the release's migration, its control was published more than 5 minutes after that migration, and the range's earliest copy came more than 5 minutes after the activation, the margin a fact needs to count as after an activation.
A control published before that, or applied by a build before the migration, never qualifies, however late it is applied.
A range that starts at a copy stream's first sequence counts its earliest copy from the stream's creation, since Dispatch may first observe the stream long after its first copies.
A listener that stores each receipt before its copy marks every receipt of `ENVOY_CI_RECEIPTS` `receipt_first`; Dispatch records the latest receipt of any kind without that mark, and while one was stored from 5 minutes before the latest activation on, no range covers under that activation.
Dispatch then logs that a listener that stores copies before their receipts wrote under the latest activation, and no lane gap clears until the lane is suspended and activated again more than 5 minutes after every such listener has gone.
Activate the lane only once every listener that stores copies, and every Dispatch process, runs this release or later, and more than 5 minutes after the last listener of an earlier release stored anything; before rolling either back past it, switch the lane to legacy, suspend it and drain the copy writers ([CI lane](/legion/dispatch/server/ci-lane/), "A planned shutdown of the copies").
Roll Dispatch before the listener: a Dispatch of an earlier release decodes `receipt_first` but keeps its own rules, which keep a delivery's first receipt and take a receipt's sequence for its copy's.
The gate compares the activation's database time with the copy stream's time of the range's earliest copy, so activate after the roll has finished, not while it runs.
While the roll runs, a Dispatch process of an earlier release reads a status's freshness from its last message, so it could project a merge-window pass on a status GitHub created before a lane gap, at the same gap end this release reads; this release marks its own views (`lane_gap_rule`) and refuses an unmarked view while the head holds a status known before the live gap end, so no such pass is served and this release's views are never refused for it, at the cost of one re-read of a head for each earlier-release view of it that an earlier process wrote.
A receipt stored in `ENVOY_CI_RECEIPTS` before an operator replaces that stream is gone, and a copy stored while `ENVOY_CI_COPIES` is replaced can land with only a receipt that names the stream it replaced, so turn the copies off and suspend the lane before replacing either stream, and activate it again afterwards ([CI lane](/legion/dispatch/server/ci-lane/), "The evidence record").
A lane gap that a covered range holds whole stops marking statuses `status_before_lane_gap`:
a context with no receipt in it had no delivery, so its stored status is current, and a context with a receipt the repair has not answered reads `ci_copy_not_applied` until it does.
A gap that no covered range holds still marks every status stored before its end: one whose range is waiting, unknown or on the legacy stream, one of copies stored before the activation, and one whose extent is unknown.
The intake records a gap's extent when it measures a lost prefix, and the purge command records the extent of what it removes; a gap recorded for a message left unworked past the stream's age limit, for a consumer or a stream re-created under it, and every gap row a build before this one wrote other than an operator purge's, has an unknown extent.
A gap recorded for a copy left unworked past the age limit names the first copy the copy durable had not acknowledged (`unapplied_from`), and a lost prefix measured later that holds that copy proves it lost, so the gap takes that copy as its extent and the range that covers the prefix clears it; a prefix that does not hold that copy, as after a copy handed back below the applied position, leaves the gap's extent unknown.
The merge window's view of a head stops being current when a covered range moves the gap end back, as when a new gap moves it forward.
The intake keeps two measured losses with an applied copy between them as two gap rows, so the loss range of each can clear its own.

## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects.
It sends object requests one at a time under the existing reconcile lease.
The durable cursor resumes unfinished work; it stays open for late receipts during the coverage window.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; a commit status whose receipt names its version from the first page of the commit's REST status list, and any other commit status, or one that page does not hold, by repository, commit and context through GraphQL.
The receipts of one key share one claim, so duplicate receipts repeat no read while the claim lives.
A read the request budget refuses before it is sent is tried again in a later pass.
A denied, rate-limited or server-error answer is read again once its claim's lease ends.
A terminal answer (404, 410, 422 or a body too large) ends reads of its status version.
An answer without the object or the receipt's status version is read again in a later pass, three reads in all for a status version.
Each pass inspects at most 8 loss ranges, the least recently inspected first, and moves every range it inspects to the back, so ranges it defers cannot starve another.
No pass stores that a range is finished: a range is finished once its receipt window is complete and no receipt of it is owed, which each pass reads after its scan.
A range whose recorded receipt window is complete stays in discovery after its receipts age out of the receipt stream.
The receipt of a copy on `ENVOY_CI_COPIES` is covered only by a matching answer or by its own delivery, applied by the CI intake; a full backfill does not cover it.

The down file of migration `20261223055212_ci_stub_rows` serves only a rollback of Dispatch below its [rollback floor](/legion/dispatch/server/processes/), which is not supported.

To roll back past migration `20261229043658_ci_repair_outbox`, first roll back every Dispatch process of this release.
The down file then ends the lease of each stored answer's claim 30 minutes after the store at the latest, so the release before reads the key again, and drops the table.

## Logs and metrics

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage uses the existing `dispatch-ci-intake-gap` ERROR alarm, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch emits the alarm.

- `dispatch ci loss recovery: scan`: the proven range, the receipt rows scanned and processed in the pass, the reads started (`reads_started`), the covered rows marked (`marked`), and whether the range is finished.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.
  The repair reads its object again only once the claim's lease ends, and not after a terminal answer or 3 answers that do not show the receipt's version.

- `dispatch ci loss recovery: publish stored answers` (ERROR): the pass could not read the stream incarnations or publish the stored answers; it goes on with its reads.

- `dispatch ci loss recovery: a stored answer's publish failed, and its subject's answers wait` (WARN), and `dispatch ci loss recovery: stored answers wait for the next pass` (WARN) after 3 subjects failed in a row.

- `dispatch ci loss recovery: a stored answer is dropped` (WARN): an answer stored too long ago, before the notification stream was replaced, or for a copy stream incarnation that was since replaced (`reason`).

- `dispatch ci loss recovery: a stored answer does not decode to its row's message and is set aside` (ERROR).

- `dispatch ci loss recovery: a process of the release before serves; the pass waits for it to drain`: the repair pass does nothing until every live Dispatch process repairs receipts by key.

- `envoy_dispatch_ci_repair_rereads_total{reason}`: reads of a key whose earlier claim lapsed.
  Reason `lease` counts a read whose earlier answer was lost; reason `stored_answer` counts one whose earlier answer was stored and no intake applied within a day.
  This is the bound on an answer the intake never applies: at most one reread of a key a day for each stored answer.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.
