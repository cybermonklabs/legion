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

A jump the process cannot attribute, because the deliveries before it went to another holder or because the filter is not the whole stream, is not a loss and records no gap.
It is counted instead, with its cause (see Logs and metrics).
Each proved range is a gap row of its own: merged into another open row it would name sequences the durable delivered.

A replaced consumer counts from its own start, so it proves nothing about a copy that left the stream before its first delivery.
When the intake sees a new consumer, it records a `consumer_recreated` gap row and a loss range that the durable did not prove: from the sequence after the last copy it fetched to the stream's last sequence at that watch.
The repair reads that range only once the stream's first sequence has passed its end, and then reads only the receipts whose copies were never applied.
A copy the new consumer delivers and applies is not read, so the range can be wider than the copies truly lost without costing a read for each sequence in it.
The intake also saves the replacement's start, the last fetched copy with consumer sequence 0 and the new consumer's incarnation, as the anchor its next delivery is judged against.
The new consumer's first delivery has consumer sequence 1, so it proves every copy between the last fetched one and itself lost, including a copy published after that watch, and the anchor holds across a restart.
The intake fetches by the durable's name, so a batch fetched across a replacement can be the old consumer's.
It judges a batch only when the consumer it reads after the fetch is the one it read before it, and it keeps the consumer it read even when a later read of that watch fails.
A batch it cannot name proves nothing: the intake hands it back, and judges the new consumer's own deliveries from the replacement's start.

The stream's first retained sequence proves nothing here: a replica reports its own retention, and a copy can leave the middle of the stream.
Neither does elapsed time: a lane that was behind longer than the copies' age limit records no gap while its durable delivered every copy.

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
When a range the receipt window left unknown is recorded again with a bound inside the window, it opens again: each bound precedes every copy of the span, so the repair rechecks the receipts from the later one.
A range that still waits takes the later bound the same way once its own has left the window, so the repair never marks it unknown from the older bound.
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
  Each may hide copies that left the stream, so each is an alarm; neither is the lost-messages line, and neither writes a gap row.
