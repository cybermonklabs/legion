---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains. It reads only objects named by receipts for a proven lost prefix, and publishes GitHub's answers on the CI lane for the intake to apply.

## What proves a loss

Before advancing its committed checkpoint, the intake compares the next sequence with the notification stream's first retained sequence. A lower checkpoint proves a lost prefix only in the same stream incarnation. The stream also holds non-CI messages, so a lost sequence does not on its own name a CI object.

The intake keeps one durable cursor for each proven range. Recovery waits until the receipt intake has caught up to the retained boundary. It reads only matching, unapplied receipts in that range. An unrelated-only prefix makes no GitHub call. Evidence of an interior gap, an identity change, or insufficient 24-hour receipt coverage is reported as unknown; none starts a guessed read.

## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects. It sends object requests one at a time under the existing reconcile lease. The durable cursor resumes unfinished work; it stays open for late receipts during the coverage window.

The repository's App authorizes the read. Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; commit statuses by repository, commit and context. Duplicate receipts do not repeat a read that may have reached GitHub. Denied, rate-limited or unusable answers leave the receipt unread. Only a matching answer applied by the CI intake covers it.

## Logs and metrics

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.
- A proven prefix with incomplete receipt coverage uses the existing `dispatch-ci-intake-gap` ERROR alarm, with reason `receipt_window_incomplete`. The durable cursor records that outcome before Dispatch emits the alarm.
- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass. An empty scan is not proof that every sequence held a recoverable receipt.
- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.
- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake. Prefix recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.

The frontier migration drops only derived scheduling rows, indexes and writer triggers. It keeps the CI facts, receipts and their claims. Do not roll back to a binary that requires the retired frontier schema after applying this migration.
