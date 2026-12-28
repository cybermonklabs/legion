---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains.
It uses a retained receipt to name each missed GitHub object, and publishes GitHub's answer on the CI lane for the intake to apply.

## What proves a loss

On the dedicated copy stream `ENVOY_CI_COPIES`, the copy durable's own deliveries prove a loss.
Each delivery carries a stream sequence and a consumer sequence, and the consumer sequence counts every message the consumer has ever delivered.
Two deliveries with consecutive consumer sequences and a jump in stream sequences therefore show that the stream no longer holds the sequences between them.
The intake records that range, and only that range, as lost.
Where the lane applied the copy above the lost one, the range is still recorded: a loss below the checkpoint is a loss.

Two conditions carry that reading, and the intake rechecks both at every watch.
The two deliveries must come from the same consumer incarnation, since a replacement consumer counts from its own start.
The consumer must deliver every message the stream stores: its filter subjects are the stream's whole subject set (`envoy.ci.copies.>`), and its delivery policy starts somewhere and then passes nothing over, so a policy such as "the last message of each subject" proves nothing.
The intake saves the stream sequence, the consumer sequence and the publish time of its last delivery, with the stream and consumer incarnation that delivery came from, so the next holder judges its first delivery against them and refuses an anchor another writer relabelled.
A holder that could not follow every delivery saves nothing and leaves the last saved anchor in place.

A jump the process cannot attribute, because the deliveries before it went to another holder or because the filter is not the whole stream, proves no loss, and it is counted with its cause (see Logs and metrics).
The intake also holds the span the jump passed over until the durable holds no unacknowledged delivery but this process's own, since another holder may still acknowledge or hand back copies of it.
A span the durable delivered in full by then is dropped.
Any other is recorded as a gap row and a loss range that the durable did not prove (reason `unattributed_delivery_jump` or `consumer_filter_not_the_whole_stream`), so the heads it may hold read as incomplete, never as whole.
A process that stops while it holds a span loses it; the jump stays counted in the log and the metric.
Each proved range is a gap row of its own: merged into another open row it would name sequences the durable delivered.

A replaced consumer counts from its own start, so it proves nothing about a copy that left the stream before its first delivery.
When the intake sees a new consumer, it records a `consumer_recreated` gap row and a loss range that the durable did not prove: from the sequence after the last copy it fetched to the stream's last sequence at that watch.
The repair reads that range only once the stream's first sequence has passed its end, and then reads only the receipts whose copies were never applied.
A copy the new consumer delivers and applies is not read, so the range can be wider than the copies truly lost without costing a read for each sequence in it.
The intake also saves the replacement's start, the last fetched copy with consumer sequence 0 and the new consumer's incarnation, as the anchor its next delivery is judged against.
The new consumer's first delivery has consumer sequence 1, so it proves every copy between the last fetched one and itself lost, including a copy published after that watch, and the anchor holds across a restart.
The intake saves that anchor only for a consumer that delivers from the first message the stream holds (`DeliverAll`, the declared policy): a consumer created to start at a later sequence or time, or with new messages only, passes over copies the stream still holds, so its first delivery proves nothing and the unproved range alone holds the span.
The intake fetches by the durable's name, so a batch fetched across a replacement can be the old consumer's.
It judges a batch only when the consumer it reads after the fetch is the one it read before it, and it keeps the consumer it read even when a later read of that watch fails.
A batch it cannot name proves nothing: the intake hands it back, and judges the new consumer's own deliveries from the replacement's start.

A copy the lane fetched and never applied leaves no jump: the durable delivered it, and once a later copy commits, the lane's checkpoint has passed it.
So the intake keeps a row for each copy it fetches from the copy durable, in `ci_copy_fetches`, written before it applies or hands back any copy of the batch, and deletes the row in the transaction that commits the copy's apply.
A held copy or one handed back keeps its row, and a batch whose rows cannot be written is handed back unapplied.
Once the durable's acknowledgement floor passes a row, the durable will not deliver that copy again: the floor passes a copy only when it is acknowledged, when its delivery limit is spent, or when the stream removed it.
The durable reports its floor past a copy whose delivery limit is spent only at its next acknowledgement, so that copy is judged once a later copy is acknowledged.
At each watch the intake deletes the rows the floor passed, and records each of their copies as lost, a `fetched_not_applied` gap row the durable proved, unless the copy's delivery has a claim of its kind with no hold pending, or the copy was parked.
A copy whose claim still waits on a hold counts as lost, so the repair reads its object once though the hold may still finish.
A copy in the batch that the watch judges keeps its row, though the floor passed it: the lane may still apply the copy it holds after the stream removed it, and a later watch judges the row if the lane hands the copy back.
As for `retention_prefix`, a run that a `ci-purge` operator row covers writes no gap row: the purge recorded that loss.
A row of an older stream incarnation is deleted unjudged: the recreation's own gap covers it.
The legacy copy durable keeps no such rows.

A build before the one with `ci_copy_fetches` neither writes nor reads it, so a copy that build fetches and never applies has no row and is not proved lost.
Copies go on in production only once every Dispatch process runs that build or a later one.

The stream's first retained sequence proves nothing here: a replica reports its own retention, and a copy can leave the middle of the stream.
Neither does elapsed time: a lane that was behind longer than the copies' age limit records no gap while its durable delivered every copy.
When the durable has nothing left to deliver and the stream reports its first sequence past copies after the last one the lane holds, no later delivery proves those copies lost yet.
The intake records that tail once, as a gap row of that exact extent and a loss range that the durable did not prove (reason `retention_tail_unproved`), and judges the next tail from its end.
A copy that this lane handed back for a retry does not hide the tail once the durable holds nothing for any reader: the tail starts at that copy.
Such a copy keeps its fetch row, so the intake also proves it lost once the floor passes it, and a tail of that exact extent becomes that proof, so the span counts once.
A jump in the durable's deliveries that the intake cannot attribute is held while another reader may still deliver its copies, for at most the copies' age limit after the delivery that jumped, and the held span is kept with the position, so a holder that takes over the lane records it.
A leader that reports the first sequence too high gives a tail over copies the stream still holds; while the copy stream retains such a copy, the repair's claim finds it and reads nothing, and the copies that the durable later delivers apply.
A later delivery that proves the span lost makes that tail's gap row and loss range the durable's proof, so the span counts once.

On the legacy copy durable, on the shared notification stream `ENVOY_NOTIFICATIONS`, the intake still compares its next sequence with the stream's first retained sequence before advancing its committed checkpoint.
A lower checkpoint proves a lost prefix only in the same stream incarnation.
The stream also holds non-CI messages, so a lost sequence does not on its own name a CI object.

For a lost prefix, the intake stores a durable cursor before it advances its checkpoint.
Recovery waits for the receipt intake to catch up to the retained boundary.
An unrelated-only prefix makes no GitHub call.

An unapplied receipt in the current stream can also prove loss inside the retained range:
the stream leader must report the receipt's exact raw sequence missing.
A retained copy, an unanswered lookup, or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.
Each record of a span bounds the publish time of every copy in it, so the later of two bounds holds too.
A range recorded again with a bound later than the one the repair would check it from (its bound, or the time its receipt coverage was proved through, whichever is later) takes that bound, and the repair checks its receipts again from it: a waiting or ready range whatever the new bound's age, and a range the receipt window left unknown only from a record inside the window.
A record with an earlier bound leaves the range's bound, coverage and phase as they were; a record of the exact span from the durable's own deliveries still marks the range as the durable's proof.
The repair marks a range unknown only while it still holds the bound and receipt incarnation the repair judged, so a pass that read the range before a later record does not undo it.
Only ranges the durable did not prove join a range with the same start: a range marked as the durable's proof names exactly the copies the durable passed.
A range the copy durable proved lost needs no such agreement from the stream's metadata.

Elapsed time alone does not record a known loss or authorize a GitHub request.

## What a covered range proves

The webhook listener stores each delivery's receipt in `ENVOY_CI_RECEIPTS` before it stores the copy in `ENVOY_CI_COPIES`, and answers GitHub with success only once both are stored.
A delivery it answered 5xx is asked again by Dispatch's [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/), for the GitHub App's webhook only.
No copy is stored without a receipt before it.
Before the receipt, the listener reads the copy stream's last sequence and identity: the receipt names the next sequence, and a delivery whose stream answers another identity than the listener holds is answered 5xx with nothing stored.
Each attempt at a delivery stores one receipt of its own before its copy, with no `Nats-Msg-Id`, so the receipt stream remembers no id for it and a receipt precedes its copy by no more than the length of one request.
A receipt names a lower bound of its copy's sequence: the copy stream's last sequence as that attempt read it, plus one, so the copy takes that sequence or a later one when another copy lands first, and an attempt that finds the copy stored already names a sequence after it.
Dispatch keeps the lowest sequence any receipt of the delivery names, whatever order the receipts are applied in, also while the repair has claimed a read of the delivery's object or answered it, so a claim given back without a read leaves the lowest bound; a lower bound cannot open an answered debt again, and a receipt of an answered delivery into a replaced copy stream adds nothing.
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
A read the pass's request budget refuses before it is sent gives its claim back and counts as no read.
A sent read whose answer is denied, rate-limited or too large, or does not hold the receipt's object, keeps its claim: the repair does not read that receipt again, and its context reads `ci_copy_not_applied` until an applied answer settles it.
A status answer that holds the object but does not settle the receipt's status version gives the claim back, and the repair reads the same status version again in a later pass, three counted reads in all: the third keeps the claim.
A GraphQL read after the status list that the pass's request budget refuses is never sent, gives the claim back, and counts as none of the three.
A claim covers the receipts of the status version it reads, not the other versions of the context.
A receipt of an earlier release names no creation time and settles as before.
A delivery receipted by a listener of this release and one of the release before takes the version from whichever receipt names it.
An answer applied before the row named a version proved nothing about it, so learning the version opens the debt again, to the loss scan as well; the coverage an applied copy gives is not a debt and stays.
The database moves the answer of a receipt row that names a status version only in a transaction that says it settles by the status version, which this release's settle and prune do; a Dispatch rolled back past this release leaves such a row unanswered, its context reading `ci_copy_not_applied`, until this release reads it again.
Such a Dispatch can still claim the row, and its claim would keep the row out of every loss scan, so a claim written outside such a transaction is marked as not this release's (`claim_versioned` false), and each loss pass takes such claims back from rows that name a status version and reads them again.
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
The intake records a gap's extent when the copy durable proves a lost range, and the purge command records the extent of what it removes; a gap recorded for a message of the notification stream left unworked past its age limit, for a consumer or a stream re-created under it, and every gap row a build before this one wrote other than an operator purge's, has an unknown extent.
The merge window's view of a head stops being current when a covered range moves the gap end back, as when a new gap moves it forward.
The intake keeps each range the copy durable proved as a gap row of its own extent, so the loss range that records that range can clear it.

## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects.
It sends object requests one at a time under the existing reconcile lease.
The durable cursor resumes unfinished work; it stays open for late receipts during the coverage window.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; a commit status whose receipt names its version from the first page of the commit's REST status list, and any other commit status, or one that page does not hold, by repository, commit and context through GraphQL.
Duplicate receipts do not repeat a read that may have reached GitHub.
A read the request budget refuses before it is sent is tried again in a later pass.
A sent read whose answer is denied, rate-limited, too large or without the object leaves the receipt unread and is not read again.
A status answer that holds the object but does not settle its receipt is read again in a later pass, three reads in all for a status version.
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

- `dispatch ci intake: a jump in the durable's deliveries this process cannot attribute`: a jump that proves nothing, with its cause.
  `envoy_dispatch_ci_intake_gap_unproved_total{durable, reason}` counts each such jump, and `envoy_dispatch_ci_intake_gap_unproved_open{durable, reason}` is 1 while this process has seen one since it bound that durable.
  The causes are `unattributed_delivery_jump` (the deliveries before the jump went to another holder) and `consumer_filter_not_the_whole_stream`.
  Each may hide copies that left the stream, so each is an alarm, and a span it passed over that the durable never delivers is recorded as a gap row and an unproved loss range under the same reason (see What proves a loss).

- `dispatch ci intake: messages left the stream before Dispatch read them`: each gap row the lane records, with its reason.
  `retention_prefix` is a range the durable's deliveries proved lost.
  `consumer_recreated` and `stream_recreated` mark a replaced consumer or stream.
  `retention_tail_unproved` is a tail past the last copy the lane holds that no delivery has proved lost yet, and `unattributed_delivery_jump` and `consumer_filter_not_the_whole_stream` are spans a jump passed over that the durable never delivered.
  `fetched_not_applied` is a run of consecutive copies the lane fetched and never applied, which the copy durable's floor then passed.
  The stream may still hold them, as after a spent delivery limit.
  Each such run is one gap row and one line, and, as for every gap row, `envoy_dispatch_ci_intake_gap_messages_total` adds 1 for it (see ci-intake.md).
