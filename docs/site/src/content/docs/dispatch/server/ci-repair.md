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
A row of an older stream incarnation is deleted unjudged: the recreation's own gap covers it.
The legacy copy durable keeps no such rows.

A build before the one with `ci_copy_fetches` neither writes nor reads it, so a copy that build fetches and never applies has no row and is not proved lost.
Copies go on in production only once every Dispatch process runs that build or a later one.

The stream's first retained sequence proves nothing here: a replica reports its own retention, and a copy can leave the middle of the stream.
Neither does elapsed time: a lane that was behind longer than the copies' age limit records no gap while its durable delivered every copy.
When the durable has nothing left to deliver and the stream reports its first sequence past copies after the last one the lane holds, no later delivery proves those copies lost yet.
The intake records that tail once, as a gap row and a loss range that the durable did not prove (reason `retention_tail_unproved`), and judges the next tail from its end.
A leader that reports the first sequence too high gives a tail over copies the stream still holds; the copies that the durable later delivers apply, and the repair does not read them.
A later delivery that proves the span lost marks its loss range as the durable's proof.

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
  Each such run is one line, `messages` counts its copies, and `envoy_dispatch_ci_intake_gap_messages_total` adds them.
