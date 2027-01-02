---
title: CI repair
---

Dispatch repairs its CI record by reading from GitHub each object that it knows to be missing or incomplete.
It asks for lost commit statuses 20 to a query, and for the other lost objects of a commit with GitHub's lists.
Two things name such an object: the record itself, where a later event proves the object owed, and a retained receipt, where the broker no longer retains the object's copy.
Dispatch publishes GitHub's answer on the CI lane for the intake to apply.
The published answer is short: it holds only the members of GitHub's object that the CI record or the listener reads, and a check run's title and summary with at most 2,000 characters together.
It publishes only what is owed, also where a list shows more, and it reads nothing of a head whose record is whole.

## What the record proves owed

The view `ci_repair_needs` names each owed object, at the head of an open pull request, a former head of one, or the head of a pull request merged in the last 30 days.
Six things start a read:

- **An overdue object.**
  A run is not completed though its suite or its newest workflow run attempt is, or is missing or not completed though its workflow job is.
  A suite is missing or not completed though its workflow run is completed.
  A workflow run attempt is missing below a newer one, or for a completed suite.
  At a head that has been quiet for 10 minutes, which can also be a merge group's or the default branch's, an object is still open.
  No event proves that such an object should have ended, and most of them still run.
  So they go after all other owed objects, at most 10 in a pass for each installation and at most one of each head.

- **An unresolved run**, whose deliveries disagree.

- **A suite short of its newest attempt's runs.**
  The read lists that attempt alone (`/check-suites/{id}/check-runs?filter=latest`), one request for each 100 runs.

- **A re-run suite whose runs have no workflow job**, so that nothing places a run in its attempt.
  It is short of its newest attempt's runs, and the same listing places them.

- **A marker**, which the listener sends in place of an object that is too large for the hub.
  A commit status is read by its context at the commit.

- **A recorded gap in the CI lane**, which holds each commit status from before it at the current head of an open pull request.
  A newer status may have been lost in the gap, so the record counts the old one for nothing until something newer than the gap proves it.
  The repair reads each such status by its context, with the number `12` as its `need`; the recovery's own reads carry `11`.
  It reads them also where a covered loss range holds the gap, though the record then counts those statuses whole ([What a covered range proves](#what-a-covered-range-proves)).
  These reads wait while the gap can still grow and until the receipts of its range are matched.
  A gap can no longer grow once the intake has applied a copy that was published after the loss was last seen (`gap_to`), or once a fetch of the intake found nothing: the pass closes the gap in the first case, the intake in the second.
  Where every copy that nothing had read has expired and none comes, a gap ends with the next copy, since an empty stream alone does not end it.
  A loss after that is a gap of its own, and each status older than it is read again.
  While one copy stays open for longer than the stream keeps copies, the intake can record that loss again after each pass, with a row and an ERROR line of its own; no status is read again for it.
  A status whose own receipt nothing has answered is left to the recovery.
  Their 24 hours count from the first pass that finds such a status after the gap.
  A status at a merge group's head is not read: only a newer status of its context ends that hold.

The read waits 2 minutes after the event that proves the object owed, as the object's own delivery can still arrive, and none for an unresolved run, a marker or a recorded gap.
For an object of a quiet head it waits 12 minutes after that object's own newest event.
An answer that leaves the object owed is asked for again, at the earliest 10 minutes later, and each wait doubles up to 6 hours.
24 hours after the event the repair gives up on an object that it has read: the head then shows the gap `repair_gave_up`, and the pass owes the check states of its pull requests.

While a copy waits for the intake, a pass reads only what fell due before the oldest copy that the intake has not applied, since that copy can complete the object.
Where the intake has committed nothing for 2 minutes and copies wait, the pass reads no owed object.
While the loss recovery owes a receipt at a head, the owed objects there wait: each of them while the receipt names anything but a commit status, and a commit status while the receipt names its own context.
The recovery owes a receipt in a proven lost range or a recorded purge that it can still read, until the intake has applied its answer.
So one lost copy starts one read, not two, and no head waits longer for that, because a head stays incomplete until the record has the answer.
An answer such as a 404 settles no receipt: the objects then wait 10 minutes from the start of that read (`Waits.W`), and longer while the answer is still in `ci_repair_outbox` or the intake has not taken every answer of that time.
A receipt that the recovery will never read holds nothing back.
A pass decides all this before it publishes the stored answers.

An owed object has no claim and its answer is not stored in `ci_repair_outbox`.
Where the process stops between the read and the publish, or the intake has not applied the answer when the next pass starts, the next pass reads the object again.

## How a pass finds the owed objects

The whole view takes more than a minute once the record is full, so a pass reads it only for the commits that can owe something new.
What makes an object owed changes a row of its commit, and each such change raises the commit's generation in the same transaction.
Time alone only makes an owed object due.

- The repair's scope is the heads of open pull requests, their former heads, the heads of pull requests merged in the last 30 days, and the commits of merge queue groups and of pushes to the default branch whose workflow runs are at most 3 days old.
  A commit that still owes something stays in the scope.

- The table `ci_repair_looks` holds, for each commit that a pass looked at, what it read by: the commit's generation, the repository's id, whether it was a pull request's head, whether an object of a quiet head could be owed there, and the rules.
  It also says whether the look found anything owed.
  The rules are a hash over the definitions of the view and of each function and view that it reaches, so a migration that changes one of them makes every look old.

- A pass compares every commit in the scope with its look.
  It reads the view again for a commit that has none, for one that changed since, and for one that owed something.
  It reads 500 commits with one statement.

- The first 1,000 of them are commits that no pass looked at, those of open pull requests first.
  Then come the commits that changed or owed something, the one looked at longest ago first, and then the others without a look.
  No statement starts later than 15 seconds after the first one, and what is left waits for the next pass.

- Two kinds of owed objects are read for all commits at once: a workflow run attempt that its suite's end leaves open, which can stand at any commit, and a commit status that a gap in the lane holds, which no change of its commit shows.

A look can be deleted at any time: the commit is then read once more.
A pass deletes the looks that are 30 days old and whose commit left the scope.

PostgreSQL ends each of these reads after 20 seconds (`cievents.CIRepairNeedsReadLimit`), and the pass goes on without that answer, so a slow view does not stop the publish of the stored answers or the reads of the lost objects.

## How full the stream of the answers may get

The answers go to the stream that webhooks come in on, `ENVOY_NOTIFICATIONS`.
It keeps every message for 72 hours, read or not, and at its byte limit it refuses every new one, webhooks included.
So the pass asks NATS how many bytes the stream holds before each request, and before it publishes answers of lost objects:

- At 60% of the limit (`CIRepairStreamCeiling`) it reads no lost object and publishes no answer of one, neither a new answer nor one from `ci_repair_outbox`.
  Everything stays owed.
  An answer whose read was out at that moment waits in `ci_repair_outbox`, and one that is a server error is dropped, so its object is read again after its claim.

- At 65% (`CIRepairNeedsStreamCeiling`) it also reads nothing more of what the record proves owed.
  Those reads go on for longer because open pull requests wait for them, and the stream gets emptier only by age.

- Where NATS does not answer within 10 seconds, both stop.

A stop holds until the end of the pass, and the next pass asks again.
A stream without a limit has no stop.
`dispatch ci-backfill` stops at 55% ([CI backfill](/legion/dispatch/server/ci-backfill/)).

## What proves a loss

Before advancing its committed checkpoint, the intake compares the next sequence with the first retained sequence of `ENVOY_CI_COPIES`.
A lower checkpoint proves a lost prefix only in the same stream incarnation.
A lost sequence does not on its own name a CI object.

For a lost prefix, the intake stores a durable cursor before it advances its checkpoint.
Recovery waits for the receipt intake to catch up to the retained boundary.

A retained copy or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.


## What a covered range proves

The webhook listener stores a receipt in `ENVOY_CI_RECEIPTS` before publishing a copy to `ENVOY_CI_COPIES`.
The receipt names the copy stream incarnation and the sequence after the last copy the listener saw.
Another delivery can take that sequence before the copy arrives.
JetStream does not check the incarnation: a stream replaced between the receipt and the publish takes the copy.
So after the broker acknowledges the copy, the listener reads the copy stream's incarnation from its leader again; where it changed, the listener answers 503 and stores no accepted sequence, and the redelivery copies the delivery again.
Otherwise the listener stores the broker's accepted sequence before answering GitHub with success.
A copy that lands in a replacement this way has no receipt of that incarnation at or below it, only the redelivery's receipt that names its accepted sequence; the rule below on replacing either stream excludes it.
The [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/) retries 5xx answers for the GitHub App's webhook.

Dispatch uses the accepted sequence to prove the delivery belongs to a lost range before it asks GitHub for the object.
A receipt from a copy-first listener already names the accepted sequence.
A receipt with only a lower bound holds no context.
A loss range's membership, order and cursor use the exact copy sequence (`ci_receipt_exact_copy_seq`): the sequence the stream accepted, or the receipt's own sequence for a receipt that names its copy's.
A receipt whose copy the stream has not accepted (`copy_seq` 0) has no exact copy sequence, so it is in no range, and the loss pass never reads it.
Such a receipt holds no context, in the check selection or in any reader, and it changes no head's check states: main publishes its one receipt only after the broker accepts the copy, so at that position of the receipt stream main's record holds no receipt.
The receipt of the accepted copy names the copy (`copy_seq` above 0) and holds its context from its commit until the copy applies, as main's receipt does.
Where the broker never accepts the copy, main stores no receipt, and the first receipt stays with no accepted copy, so it holds nothing.
The delivery reconcile's prune deletes a receipt row with no accepted copy 72 hours (`contracts.GitHubCIReceiptTTL`) after it was stored, at the next pass that reaches the prune.

While a receipt of an accepted copy holds, need 12 leaves its context out, as it leaves out the context of main's receipt, and the reads after a gap do not wait for it; once it stops holding, need 12 reads the status that a recorded lane gap holds once, as on main.
A held receipt of an accepted copy of another kind than a commit status leaves its head's checks not whole, so the merge bot lists the head's workflow runs (for a held `workflow_run` receipt) and the GitHub proxy reads the head's check runs and workflow runs from GitHub, with the App's installation token, as for main's receipt.
A held receipt that appears during a landing can make the landing wait or start again once.
The intake can apply a later receipt before a handed-back receipt of the accepted copy, or before one that it applies alone after its batch; the context then serves until that receipt is applied, as on main, whose one receipt stands at the same place in the receipt stream.
Where the listener could not publish the receipt of an accepted copy, main could not publish its one receipt either, at the same step: the listener answers an error, and the redelivery copies the delivery again.
An answer whose copy boundary is at or past the receipt's lower bound settles the receipt before the receipt of the accepted copy is applied; where the copy took a later sequence than that boundary, main's receipt stays owed there, so the context serves until the receipt of the accepted copy is applied, and is then owed again, as on main.
A redelivery's first receipt keeps the row's lower bound at the lowest either names, and, while the row names no accepted copy, moves its `received_at` to the redelivery's publish: main stores its one receipt at the attempt whose copy the broker accepts.
When the stream later accepts a copy of the receipt's delivery, as after a redelivery, the receipt takes that copy's sequence as its own, as the receipt of a copy-first listener names it, and owes the copy: a claim or an answer that reached only the receipt's lower bound does not reach the copy, so need 12 leaves its context out again until the copy is applied or the loss pass answers it.
A receipt that names only a lower bound never lowers the sequence of a row that holds an exact copy, also when the intake applies it after the copy's receipt.
A receipt row of another copy stream refuses no receipt of the same delivery, also where its answer reached its copy: as on main, the redelivery's receipt in a replaced stream is stored, and its copy is owed there once the stream accepts it.
A receipt that a redelivery stores after the prune of applied deliveries removed the delivery's row holds from its own publish, so no delivery holds its context past 144 hours after the first.
The loss pass reads a receipt-first row as soon as its range is ready, as it reads every other row.
It does not wait for the copy intake to apply a copy that the stream still holds: such an early read costs at most one more request.
GitHub matches status contexts without case, so an unanswered status receipt also withholds a stored status whose context matches the receipt's without case.
A receipt of a commit status names that status's `created_at` and GitHub id (`status_created_at`, `status_id`), and a read settles it only where its answer holds a status of that context, spelled as the receipt spells it, that GitHub created at or after that time: a read whose boundary reaches the receipt began after the listener took the delivery, but GitHub's list can still answer the status held before it.
A status of the receipt's own second settles it, except one with a lower id where the answer and the receipt both name an id: GitHub answers a read with the context's newest status, so a read begun after the delivery answers an older status only from a stale copy of its data, and GitHub documents no order among the statuses of one second.
The loss repair reads commit statuses through GitHub's GraphQL ([Lost commit statuses](#lost-commit-statuses)).
Its answer holds the current status's creation time and no numeric status ID, so it settles a versioned receipt that names the same second or an earlier one.
A `RepairBodyOmitted` answer begun at or after the marker can clear it and update the status under the held ID when GitHub returns the same second without an ID.
Receipt settlement refuses only an answer that holds an older status.
A read whose request never went out gives its claim back, so its receipt stays owed ([How it reads](#how-it-reads)).
A sent read keeps its claim through its copy boundary, including when its answer leaves a receipt unsettled.
Another version of the same context within that boundary cannot trigger another read.
An unsettled status receipt keeps the context incomplete until an applied answer or delivery settles it.
A receipt of an earlier release names no creation time and settles as before.
A delivery receipted by a listener of this release and one of the release before takes the version from whichever receipt names it.
Dispatch saves the greatest status version proved by the GitHub answer when it advances a receipt's coverage, even for an unversioned receipt.
The proof keeps an absent numeric ID empty and is separate from the version the webhook receipt names.
Learning the receipt's version opens the debt again so the loss scan can apply the version rule.
A second receipt of the same delivery that names the status version the row's answer already held does not open the row again.
Coverage from an applied copy stays.
The database moves the answer of a receipt row that names a status version only in a transaction that says it settles by the status version, which this release's settle and prune do; a Dispatch rolled back past this release leaves such a row unanswered, its context reading `ci_copy_not_applied`, until this release reads it again.
Such a Dispatch can still claim the row, and its claim would keep the row out of every loss scan, so a claim written outside such a transaction is marked as not this release's (`claim_versioned` false).
A pass gives a fresh `claimed_at` to such a claim when its lease has ended (`claimed_at` is `infinity`), its row names a status version, and `ci_repair_outbox` holds no answer for it.
The pass then frees it like any other lapsed claim, after `CIRepairClaimLease` (30 minutes), and moves its loss cursors back, so the row is read again.
A `ci-backfill --statuses-only` answer can settle a receipt that an older answer left unsettled when its copy boundary reaches the receipt in the same copy stream incarnation.
A read that settles a receipt settles its delivery: it marks the delivery's receipt rows of the same object in the other copy stream incarnations (`delivery_settled_at`), as when GitHub redelivers after `ENVOY_CI_COPIES` is replaced, and a receipt of the delivery that arrives in another incarnation after the read is stored as main stores it, already marked, so it holds nothing unread and the repair does not read the object again, where main reads it again.
A delete of an answered row marks the same rows (the trigger `ci_receipt_debts_settle`), so the prune at the end of the receipt window keeps them settled, the prune of a release before this one included.
A status receipt stays owed until an answer proves its status version: the mark covers no row whose receipt names a later version, and a second receipt that names the status version of a marked row that named none takes the mark back, unless the delivery's row in another incarnation proves that version; the trigger `ci_receipt_debts_unsettle` does the same where a release before this one applies that receipt during the roll.
An answer at a copy boundary the row's answer already reached leaves that proof as it is, so a later receipt that names a newer version than the proof stays owed and is read again, as main reads it.
Each row of a settled delivery keeps the answered sequence it had, so a later delivery's receipt into that incarnation takes no answer from one of them, and the mark settles no other delivery.
A receipt that GitHub redelivers after every row of its delivery was deleted, 72 hours after it was received, is owed again.

A loss range is ready for its reads once Dispatch has applied every receipt stored up to a time at or after it observed the range (phase `ready` or `finished`, with a receipt stream incarnation): the receipt durable's acknowledgement floor and the intake's position reach the receipt stream's last receipt, and the stream still holds receipts from the range's earliest copy on.
A range covers the lane gaps it holds only when the receipt ledger also proves that coverage, which Dispatch records in `receipt_ledger_covered_at`; the reads never wait for it.
Dispatch takes that ledger proof only from the receipt durable `dispatch-ci-receipts` as the topology declares it, delivering every retained receipt (`DeliverAll`) with explicit acknowledgements and no delivery limit; a durable re-created with `DeliverNew`, another acknowledgement policy or a delivery limit can show a floor past receipts it never delivered or that Dispatch never applied, so no range covers a gap until it is created as declared.
The intake records each receipt it commits and marks the acknowledgement floor unproved (`ack_unproved_at`) if it passes a receipt without a commit, so no range covers a gap until the durable is created again from the topology.
This includes a refused receipt and a receipt that expired before the intake read it.
If a retained receipt would be refused again, resolve the cause or wait until it expires before you recreate the durable.
Each proof records the stream incarnation, the durable's creation time, and the acknowledgement floor the watcher checked.
Only commit markers from an intake that distinguishes committed receipts from refused receipts count toward that proof.
The watcher starts a ledger at the floor it observes on first bind, after durable replacement, or when it takes over from an intake that lacks this proof (`ledger_from`).
A range covers a gap only once the receipt stream's first retained receipt is past the start of that ledger: after an upgrade, recreate `dispatch-ci-receipts` from the topology or wait for the stream's 72-hour retention to advance past the start.
The intake may apply a report of an accepted sequence after it first observes the range.
A receipt is stored up to a minute before its copy, and each hub server's clock may be up to the 5-minute margin off the database's, so the receipt stream's clock may run ten minutes behind the copy stream's: the first ledger proof of a range also needs `ENVOY_CI_RECEIPTS` to hold every receipt it stored from eleven minutes before the range's earliest copy, counted from the copy stream's creation for a range that starts at its first sequence; a stream that dropped a receipt stored before that time (its first retained receipt is later) leaves the range's gaps uncovered, though its reads go on, and a stream that dropped none proves it however short its age limit.
A listener of an earlier release could store a copy and stop before its receipt, so a range covers only under the CI lane's latest activation, when that activation's generation is above the highest one at the release's migration, its control was published more than 5 minutes after that migration, and the range's earliest copy came more than 5 minutes after the activation, the margin a fact needs to count as after an activation.
A control published before that, or applied by a build before the migration, never qualifies, however late it is applied.
A range that starts at a copy stream's first sequence counts its earliest copy from the stream's creation, since Dispatch may first observe the stream long after its first copies.
A listener that stores each receipt before its copy marks every receipt of `ENVOY_CI_RECEIPTS` `receipt_first`; Dispatch records the latest receipt of any kind without that mark, and while one was stored from 5 minutes before the latest activation on, no range covers under that activation.
Dispatch then logs that a listener that stores copies before their receipts wrote under the latest activation, and no lane gap clears until the lane is suspended and activated again more than 5 minutes after every such listener has gone.
Activate the lane only once every listener that stores copies, and every Dispatch process, runs this release or later, and more than 5 minutes after the last listener of an earlier release stored anything; before rolling either back past it, switch the lane to legacy, suspend it and drain the copy writers ([CI lane](/legion/dispatch/server/ci-lane/), "A planned shutdown of the copies").
Roll Dispatch before the listener: a Dispatch of an earlier release decodes `receipt_first` but keeps its own rules, which keep a delivery's first receipt and take a receipt's sequence for its copy's.
To roll back past this release, reverse that order and fence the receipt stream at the broker, since the intake of the release before reads a first receipt's lower bound as its copy's sequence and would hold its context:

1. Switch the lane to legacy and suspend it.
2. Drain the receipt writers: unset `ENVOY_GITHUB_CI_COPIES` on every webhook listener of this release and restart them, as [Recreating `ENVOY_CI_COPIES`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/deploy/README.md#recreating-envoy_ci_copies) does, so that no delivery stores a receipt. The listener is the only writer of `ENVOY_CI_RECEIPTS` (`internal/webhook/ci_copy.go`).
   A restart does not end a publish that the broker already has: a publish can end without the broker's answer while the stream still stores the receipt (`ErrUnacknowledged`, `internal/bus/nats.go`). So steps 4 to 6 fence the stream itself.
3. Prove that the receipt intake settled every receipt the stream holds. Read the stream's incarnation (its creation time) and last sequence L, then the `dispatch-ci-receipts` consumer: its creation time, a filter of the receipt subjects, and an acknowledgement floor at or past L. Then check that its position row holds the same incarnation and consumer, has applied through L and has a whole ledger:
   `select last_applied_seq >= <L> and ack_unproved_at is null and ledger_from < <first sequence> from ci_event_positions where durable = 'dispatch-ci-receipts' and worker = 0 and stream_epoch = <incarnation> and consumer_created = <consumer creation>`, which is the check the loss pass makes (`readReceiptCoverage`).
   A receipt the intake refused is settled too: it is acknowledged on that consumer and the intake stores nothing for it, in this release as in the one before.
4. Delete `ENVOY_CI_RECEIPTS`. A deleted stream takes no more messages and drops each message that it has not stored yet, so a receipt that reached the broker after step 3's read goes with the stream, and no first receipt is left to deliver. A purge does not do this: the stream stays and stores what the broker still holds. From the system account, send `$SYS.REQ.SERVER.PING.JSZ` with the body `{"accounts":true,"streams":true}` until every server of the cluster has replied and none lists `ENVOY_CI_RECEIPTS`.
5. At least one minute after step 4 passes, make the stream again with `envoy-infra topology apply`. Send the same request until every server has replied and each one that lists `ENVOY_CI_RECEIPTS` shows the new stream's `created`. The wait lets a message that one server forwarded to another before step 4 arrive while no server holds the stream, so no stream stores it. The release before marks a loss range that starts before the new stream's creation `CIReceiptWindowIncomplete`, as it does for any receipt stream created after a range's start.
6. Stop Dispatch and run the rollback files (`20270102101102`'s deletes each receipt row with no accepted copy). Then send the request of step 4 again: every server that lists `ENVOY_CI_RECEIPTS` must show the stream of step 5 with `state.last_seq` 0. With the copies off, no listener stores a receipt, so any message there is a late receipt of this release; if one is there, do steps 4 to 6 again. Only then start the release before, with `ENVOY_GITHUB_CI_COPIES` still unset on its listeners and the lane still legacy, and turn the copies and the lane back on only by that release's own procedure ([CI lane](/legion/dispatch/server/ci-lane/)).
   The fence leaves one window open: a first receipt that a listener of this release sent before step 2's restart, and that a broker connection or a link between servers still holds after step 6's check, can reach the new stream, which has the same name and subjects (the publish names only the stream, `internal/bus/nats.go`).
   The release before then stores it as a receipt of a copy that never applies, unless the database still holds an applied copy of the same delivery and kind that waits for nothing (an `applied_deliveries` row with no `ci_event_held` row).
   Until its repair answers the receipt, the repair reads it from GitHub, and once that release serves from events again, the GitHub proxy reads the receipt's head from GitHub, as for any receipt whose copy never applies.
   At most one such receipt comes from each webhook request of a listener of this release that sent a first receipt and had no acknowledgement of it before step 2's restart, also a request that had already answered 503.
   A restart of every broker server while the stream is absent, with a census of the new server identities and of the connections on the receipt path, closes the window; this procedure does not require that restart.
The gate compares the activation's database time with the copy stream's time of the range's earliest copy, so activate after the roll has finished, not while it runs.
While the roll runs, a Dispatch process of an earlier release can write a merge-window view by its own rules.
The window still takes no view that shows a status as passed, failed or running when nothing proved that status after the live gap end, whichever release wrote the view.
Suspend the lane and drain copy writers before replacing either stream so operators can account for the data the replacement removes.
A lane gap that a covered range holds whole stops marking statuses `status_before_lane_gap`:
a context with no receipt in it had no delivery, so its stored status is current, and a context with a receipt the repair has not answered reads `ci_copy_not_applied` until it does.
A gap that no covered range holds still marks every status that nothing proved after its end: one whose range is waiting, unknown or on the legacy stream, one of copies stored before the activation, and one whose extent is unknown.
A status receipt with no accepted copy (`copy_seq` 0) also keeps a range from covering while it can stand for a copy of the range (`ci_first_receipt_may_hold`): one of the range's copy stream incarnation, unanswered, of a delivery that no applied copy covers, whose lower bound is at or below the range's last copy, and whose latest first receipt was stored no more than eleven minutes before the range's earliest copy.
Such a receipt holds no context, but its copy may be a status the broker accepted and lost before the intake applied it, where the listener stopped before it stored the receipt of the accepted copy; main keeps the gap and marks the stored status there, and so does the range.
The range covers again once the receipt names its accepted copy, so that the loss pass reads it, or once a redelivery's copy of the delivery applies; a receipt whose latest first receipt is older than that margin holds no later range back.
The delivery reconcile's prune deletes such a receipt 72 hours after its latest first receipt, and in the same statement records its copy stream incarnation, lower bound and latest first receipt (`ci_first_receipts_pruned`); a range that a recorded receipt could stand for, by the same test, does not cover, also one captured after the prune.
The intake records a gap's extent when it measures a lost prefix, and the purge command records the extent of what it removes; a gap recorded for a message left unworked past the stream's age limit, for a consumer or a stream re-created under it, and every gap row a build before this one wrote other than an operator purge's, has an unknown extent.
A gap recorded for a copy left unworked past the age limit names the first copy the copy durable had not acknowledged (`unapplied_from`), and a lost prefix measured later that holds that copy proves it lost, so the gap takes that copy as its extent and the range that covers the prefix clears it; a prefix that does not hold that copy, as after a copy handed back below the applied position, leaves the gap's extent unknown.
A merge-window view stamped with a gap end later than the live one is not current, so a covered range that moves the gap end back makes the window read the head again.
A measured loss extends the newest open measured gap row, as an earlier release extends the newest open row, so losses that the intake sees before it applies a copy from after them are one gap; no one loss range holds a row of two losses whole, so that row keeps marking statuses until the gap closes.

## How it reads

Each delivery reconcile pass reads each App installation's missed objects apart, one read at a time for each installation, and installations run side by side.
Five numbers bound what it sends GitHub for one installation:

- **100 requests in a pass** (`cievents.CIRepairReadsPerPass`), REST and GraphQL together, with token mints, redirects and the lookups of which installation covers a repository.
  `GET /rate_limit` draws on neither limit and does not count, but the token mint that it can need does.
  A lookup counts before it goes, and for every installation, because its answer can name any of them.

- **40 of them at most for the objects that the record proves owed** (`cievents.NeedReadsPerPass`), and at most 10 of those by GraphQL (`cievents.NeedGraphQLReadsPerPass`).
  The 40 hold only while a lost object is owed that the pass can read; with nothing lost they may take the whole pass.
  At most 10 of them ask about an object of a quiet head (`cievents.SilentRunReadsPerPass`), and only where no other owed object of the installation can go.
  Objects that were never read go before those that were, the earliest due first.
  A list of a suite's runs that takes several requests starts only where the pass and GitHub's limit have room for all of them; until then the objects after it go.

- **55% of each limit** (`cievents.CIRepairUsedCeiling`), REST core and GraphQL each on its own.
  A request goes out only while the highest used count that GitHub named in the last 5 minutes, with the repair's own requests that are not yet in it, is under 55% of the limit that it draws on.

- **17 passes in 65 minutes** (`cievents.CIRepairPassesPerHour`) that send a request.
  A pass counts itself once, right before its first request, in the table `ci_repair_passes` and as a use of the share `ci-repair-passes` in `github_send_allowances`.
  An older Dispatch process counts in the first table alone, so the stricter count decides.
  The second table counts whole minutes, so a use there leaves after 66 minutes.
  Where either holds 17 passes, the pass sends nothing, leaves every object and receipt owed, and logs that.
  Where the write fails, it sends nothing either.

- **6 MB of answers in a pass for lost objects** (`cievents.CIRepairAnswerBytesPerPass`) **and 4 MB for the objects that the record proves owed** (`cievents.CIRepairNeedAnswerBytesPerPass`).
  An answer counts once, with its subject, headers and body, as the notification stream counts its message.
  The answer of a lost object counts when the pass stores it in `ci_repair_outbox`, so it counts also while no publish goes through, and not again when a later pass publishes it.
  The other answers count when they are published.
  A kind at its limit sends nothing more in this pass and leaves the rest owed; the other kind goes on.
  The pass asks before a read and not before each of its pages, so the last read can go over the limit: by one page for lost objects, and by all pages of a suite's runs for an owed object.

A pass sends its last request at most 5 minutes after its start, so any 60 minutes hold the requests of at most 17 passes: 17 times `CIRepairReadsPerPass` for one installation, whatever other callers do, and across restarts and lease moves.
66 minutes touch at most 16 periods of the reconcile's lease, so a pass that a deploy cut short, and whose period another process runs again, still sends.
Each installation has a budget of its own, so none pays for another's reads.

### Whose turn it is

Each installation has one loop that sends one read after the other, and three kinds of read take turns in it:

| Kind | Of ten requests that draw on one limit |
| --- | --- |
| Objects that the record proves owed | 4 |
| Lost objects at the heads of open pull requests | 4 |
| The lost objects that are owed the longest | 2 |

- Each request counts that draws on the limit: a page of a list, a query for 20 statuses, a second try.
  A token mint, an installation lookup and the App's own lists count only in the hundred.

- A kind that has nothing to send at its turn leaves it to the next one, and has no claim to more turns later.

- The two limits take turns too: after a REST request a GraphQL query goes, where both have something to send.

- The turns go on in the next pass and in the next process.
  The table `ci_repair_turns` holds them, one row for each installation, and a pass writes that row at its end, also when a deploy cuts it.
  So a kind gets its turn even where each pass has room for one request.
  A process that is killed repeats a few turns.

- Open pull requests go one head after the other, the one with the oldest receipt first, read or not.
  A head stays first until all its lost objects are read, also over several passes.

Where each read takes one request, an open pull request waits for at most 3 requests of the other kinds on that limit, the oldest object for at most 4, and an object that the record proves owed for at most 2.
Where reads take more, a kind waits for at most 7 times the longest read.

### What a full limit leaves

A full limit stops only the reads that draw on it.
A commit status is read with a GraphQL query, and every other object with REST.
At 55% of GraphQL the pass reads no more statuses and goes on with the REST objects, and at 55% of REST it goes on with the statuses.
The pass leaves the receipts of a full limit out, and does not count them against the rows it may scan.
The range's cursor stays before the first of them, so once the limit has room they are read first, and none waits for the range to start again.
A range that holds only such receipts is not finished, however old it is.

### Lost commit statuses

A pass asks GitHub for the lost commit statuses of an installation 20 to a GraphQL query, over all of its repositories.
A query takes the 20 oldest owed statuses of one lost range, whatever stands between them, so only the last query of a range holds fewer.
A query for the head of an open pull request takes the statuses of that head first and fills up with the oldest others, so it can hold statuses of several ranges.
GitHub prices a query at 1 point.
Each status keeps its own receipt, claim and answer, as if it had been read alone.

- A pass sends at most 13 such queries for an installation (`statusQueriesPerPass`).
  Statuses past those go alone, one query for each.

- Where such a query fails, each of its statuses goes alone, one in each turn, and so does every later status of the pass.
  A rate limit, the ceiling or the end of the pass is no such failure: the claims go back and the statuses stay owed.

- At most 4 passes in 65 minutes send a status alone for one installation (`passesWithStatusesAlone`).
  A pass counts that before the first one, in its row of `ci_repair_passes` and in the share `ci-repair-statuses-alone:<installation>` of `github_send_allowances`, and the stricter count decides.
  A pass that may not do so leaves the statuses owed, goes on with the other objects and logs that.
  So GitHub's failures cost an installation at most 621 points in those minutes, across restarts.

- A status that GitHub's answer does not hold, or holds with an error, keeps its claim for 30 minutes, and is then asked for again.

### Lost objects of one commit

When a pass comes to any other lost object, it takes the other owed objects that the same page of a list shows, and asks GitHub for that page:

| What is owed | The list | Entries to a page |
| --- | --- | --- |
| Workflow runs | the runs of the repository that were created in the time of the owed ones | 100 |
| Check suites | the suites of the commit | 30 |
| Check runs, and jobs, which have the id of their check run | the check runs of the commit, of every attempt | 100 |
| Jobs that nothing proves to be of their run's first attempt | the jobs of that run, of every attempt | 30 |

A page takes one request of the pass, and the objects that it answers take none.
Each object keeps its own receipt, claim and answer, and the answer is the one of its single read.

- A list goes out only where it shows two owed objects or more.
  One lost object is read alone.

- The page is the one that shows the oldest owed object.
  The pass finds it among the ids that the record and the receipts hold for the commit.
  Where the page answers some of the objects, leaves out two or more, and the list goes on, the pass asks for the next page.

- An object that the list does not show is read alone, at a later turn.
  So are the attempts of a run that was started again, because a list shows only the newest one, and the suites past the newest 1,000 of a commit.

- Where a run of the commit is owed too, the runs go first, because the list of check runs does not say which attempt a job belongs to.
  That list answers a job only where one of two times proves that the job is of attempt 1: a list of the repository's runs named the run at attempt 1 at least 2 minutes after the job's first receipt was stored, or attempt 1 of the run changed after that receipt was stored.
  The process keeps the time of such a list in memory until the commit owes no job.
  After a restart, or where another process runs the pass, a job that only that list proved comes from the list of its run's jobs, or is read alone.

- Where a list fails, its objects give their claims back, and each goes alone at a turn of its own while the pass has requests.
  The next list still goes out.

The loop mints a repository's token, when it must, before its first read there.
A read of one object may send up to 11 requests, more than the GitHub client's redirect limit lets one read send, and each of them takes its own place of the hundred.
Each request of the read, a redirect's follow-up included, waits its turn and passes its own checks, so the pass's deadline, the check against the ceiling just before it goes out, or a recorded rate-limit hold can refuse a follow-up.
A query for several statuses takes one of the pass's requests, and so does a page of a list.
A redirect's follow-up that is refused leaves the read's object unrequested, so the read counts as not sent.
A receipt that the pass finds covered by another receipt's claim is marked checked only when the pass is not reading that object itself; one covered by a claim this pass may still release waits for a later pass.
No count shows what other callers send after GitHub named it, so more of a limit can be used when a request leaves than the pass knows.
The ceiling is 55% to leave those callers the rest of the limit.
The reconcile waits between 4 minutes 30 seconds and 5 minutes after a pass ends, its 5-minute interval less a random part of a tenth of it (`duty.JitteredWithin`), so passes start more than 4 minutes 30 seconds apart.

Each request checks the budget in its turn, just before it goes out.
It checks the recorded rate-limit holds, so a hold another process recorded while the request waited refuses it, and then the count of the counter the request draws on: the REST core counter, or the GraphQL counter for a commit status, which the repair reads with one GraphQL query.
The count the check compares for a counter is the highest that the process keeps for it: each GitHub answer that names a used count above 0 (`X-RateLimit-Used`) keeps that count at the answer's own reset (`X-RateLimit-Reset`), to the second, until that reset passes, and each reset keeps the highest count named for it and the last time an answer named that count.
That count's age runs from the last time an answer named it, not from the newest answer of the counter.
An answer whose reset conflicts with the window's, more than five minutes from it, is not taken into the window, but its count is kept at its own reset as any other, and the check takes the highest count kept, so a conflict never leaves the check with a lower count than GitHub named for a reset that has not passed.
Where no GitHub answer named that count in the last minute (`cievents.CIRepairQuotaAskAfter`), or the counter has no count kept, the pass asks GitHub that installation's REST core and GraphQL counts (`GET /rate_limit` with the installation's token) before its first read of that limit, one reading a pass for each installation, whichever of its owner groups asks first.
The highest count is good for 5 minutes (`cievents.CIRepairQuotaFresh`), also where the reading failed or named a lower one: GitHub keeps two counters for one limit, and its answers can go on naming the lower one.
A limit without such a count is unknown.
Its reads stop for this pass, and those of the other limit go on: the pass leaves out the receipts of an unknown limit as it does those of a full one.
A reading that fails is tried again every 10 seconds (`cievents.CIRepairCountRetryPace`) for a minute (`cievents.CIRepairCountRetryFor`), but only while one of the two limits is unknown and not full.
Otherwise the wait itself could make a good count too old.
The process keeps the reading's counts as it keeps an answer's, a count of 0 included, so the request goes out under the highest count, GitHub's reading or an answer's, whatever reset each names.
A pass takes at most one such reading for each installation, and passes start more than 4 minutes 30 seconds apart, so a process takes a reading at most 14 times an hour.
A restart, or a move of the lease to another process, can add one.
A reading that answers at once sends one `GET /rate_limit`, and one that never answers sends at most 7.
A cold credential can also require a grant lookup and a token mint, and both take places of the hundred.
Redirects can add HTTP requests.
The quota endpoint is exempt from primary limits and can count against secondary limits.
The pass logs each unknown limit, with the count's reset, used count and age where a count is kept, the reading's error where the reading failed, and how many passes in a row the limit was unknown.
Its reads wait until an answer names that count again, or the count's reset passes, at most an hour later.
In one step under one lock, the check takes that count and adds the repair's charges for the installation whose token signs the request and the counter it draws on, across every owner group whose repositories that installation signs: its requests admitted and not yet ended, and those that GitHub may have charged but whose answer showed no rise of its own.
The counts come from every GitHub answer any caller in the process got, whose `X-RateLimit-Used` counts every caller of the installation, and the pass sends nothing more that draws on that limit once the count and those charges reach the ceiling: another caller's burst, or headers newer than the pass's, stop it there.
Where the request waited for the pass's reading of GitHub's count, it checks the recorded holds once more after the reading, just before it is admitted, so a hold recorded while the reading ran refuses the request.
The check and the charge of the request it admits are one step, so two owner groups of one installation never both admit the request that reaches the ceiling.
A request's charge is paid once its own answer shows a rise: a used count above the highest the process kept for that answer's reset before the answer came.
An answer pays for its own request alone, so of two requests whose answers report one count, the second's answer shows no rise and its request stays charged.
A request that may have reached GitHub and whose answer showed no rise of its own, as one answered with a 304, with a 404 and no rate headers, or with no or partial rate headers, or one whose answer was lost, stays charged, in this pass and the next ones the same process runs, until an hour after its attempt ended.
GitHub can keep two counters for one installation, each with its own count and reset, and a lost answer can leave the charge on one whose reset the process has not seen, but every counter the request could have spent resets within that hour.
A request refused before it was written gives its charge back.
The charges are the process's own: a restart, or a process that takes over the delivery reconcile's lease, does not know the requests admitted and not yet ended or those still charged, and the part of the limit above the 55% ceiling covers them.
The process forgets each count once its reset passes, and each charge once its answer pays it, it is given back, or its hour has passed, those of an installation GitHub replaced included.
The process records an answer's count and settles its request's charge in one step under the same lock, so a check counts the request once, in the count or as a charge, never twice and never not at all.
Requests of other callers that GitHub has not answered yet are not in the window, so a burst of theirs still in flight can take the window past the ceiling, into the part that is left for them.
A read GitHub refuses with a rate limit stops the installation's reads for the pass and releases its claim, so its receipt stays owed.
The client records the wait the refusal names, its `Retry-After`, or with no request left the time to its `X-RateLimit-Reset`, as a hold of the installation, which each later request checks before it goes, so no later pass sends that installation's requests before then.

A pass looks for each installation's owed receipts apart, on each limit apart, and for open pull requests and the oldest objects apart.
Each of these four searches looks at no more than 4 receipt rows for each of the installation's `CIRepairReadsPerPass` requests over the whole pass, and fetches no page larger than 4 rows for each request that the pass has left.
Rows of an object that the pass has read already, or of a repository that it found it cannot read, do not count.
A read's claim covers the object's later receipts, but receipts of one object that a search meets before the read stay in its rows: GitHub sends up to three deliveries of one workflow job or run attempt (queued, in progress, completed) and two of a check run, and a commit status can have many more.
Four rows a request is a ceiling on the search, not a number of receipts each read needs: where one object's receipts or receipts the pass cannot read fill the rows, the pass reads fewer objects than it may send requests.
Each status of a query counts once.
Of the objects that a list asks for together, only the one that the list goes out for counts.
A lookup or token mint that the deadline, the budget or a rate limit refuses leaves the receipt that needed it owed, and the last stops the installation's reads for the pass.
The pass checks the ceiling before it mints a repository's token, so a repository whose installation is known to be at the ceiling costs its lookup and no token.
A later repository that names another installation, as after a reinstall, ends the account's reads of that kind for the pass, lost objects or owed ones.
A repository the App is not installed on costs lost objects one lookup a pass and no reads.
Of an account's repositories that owe an object by the record, the pass looks up only the first one that the App is not installed on.
It then reads the App's own lists, names every other such repository in one line, and sends no request for them.
Where GitHub does not answer those lists, the pass looks up each such repository, and each lookup counts in the share of the objects that the record proves owed.
A lookup that fails another way costs one request a pass and leaves the repository's receipts unread until the range comes round again, as any receipt whose read failed.
Every installation's loop runs at once, so one installation's slow lookup does not hold up another's reads.
With one read at a time, a moment in which GitHub fails costs one claim, which holds its object for 30 minutes, and not one for each read in flight.
Each request of an installation after its first, token mints, lookups and redirects' follow-ups included, goes at least 100 ms after the one before, counted from when the one before passed its check of the holds: at most 600 a minute.
Two accounts of one installation share this pace.
A lookup and a token mint go in the same loop, so an account has one request in flight at a time.
GitHub documents its secondary limits as no more than 100 concurrent requests across REST and GraphQL, no more than 900 points a minute for REST API endpoints, where a read is 1 point, and 2,000 for the GraphQL endpoint, and no more than 90 seconds of CPU time per 60 seconds, which it says to estimate from total response time: 600 reads a minute stay under that last limit while GitHub answers them in under 150 ms on average.
A request whose turn would pass the repair's deadline, one pass interval after it starts, is not sent.
At 300 ms an answer, an installation's reads go out at about 200 a minute, so `CIRepairReadsPerPass` of them fit into the 5-minute pass.
The place of a range is where the next pass begins in it: the first receipt that is still owed.
The pass asks the database for it after the reads of every installation, also when a deploy cuts the pass, and writes it only while its process holds the reconcile's lease.
So no place passes a receipt that no loop reached, whether its installation ran out of requests or its limit was full.
A receipt whose read failed in another way, or whose repository the pass could not read, does not hold the place: it waits until the range comes round again, and the range is not finished before that.
A read whose object request never went out, its first request refused or a redirect's follow-up refused, releases its claim, so its receipt stays owed, and so does a read GitHub refused with a rate limit; a read whose object request may have reached GitHub otherwise keeps its claim.
A claim records when its write ran (`claimed_at`, the database's `clock_timestamp()`, so a claim that waited on the object's lock starts its lease when it took the lock) and the boundary of the claim that time belongs to (`lease_through`).
It also records the earliest time the claim's read answer can have been stored (`answer_after`): for a claim this release takes, the same clock reading as `claimed_at`, and none where that time is unknown.
A receipt that inherits a claim takes its boundary, its time, `lease_through` and `answer_after` together from one receipt of the object, the one with the greatest boundary, so a claim's boundary never meets another claim's time.
A new receipt of a status also takes the answer of the object's receipt with the greatest answered boundary whose answer holds no status older than the one the new receipt names (`answered_through` with its answered status), as main's receipt takes every answer of its context.
A receipt that names its copy's exact sequence, the receipt of the accepted copy or the one receipt of a copy-first listener, takes that answer again when it finds the delivery's row, as main's one receipt would at that moment: a read can answer the object while the first receipt's row is not yet committed, and that answer cannot settle the row.
The read stores GitHub's answer in `ci_repair_outbox`, unless GitHub answered with a server error, in the transaction that ends the claim's lease (`claimed_at` becomes `infinity`), and only then publishes it; it deletes the row once the broker has stored the answer.
The claim then stays for as long as the receipt is kept, so an object that GitHub answers with 404, or with more than the client reads, is not read again.
Each pass first publishes the answers the outbox still holds, oldest first, until none is left or a quarter of the pass's time is over, which it checks after every 50, under the message ids they were stored with, which the notification stream's 72-hour duplicate window keeps to one copy, and logs `dispatch ci loss recovery: published a stored answer` for each.
A publish that fails ends that turn, and the answers left stay stored for the next pass.
So a process that stops after its read's answer is stored, before or after the broker stores it, costs no second GitHub read of the object.
A read whose answer proves neither its boundary nor its object stores nothing and keeps its lease, so its object is read again once the lease lapses.
An answer GitHub gave with a server error (5xx) goes to the broker without the outbox, settles no receipt and keeps its lease, so its object is read again once the lease lapses.
A claim with no lease of its own, one with no time or whose time belongs to another boundary, gets the pass's time and no `answer_after` at the next pass, so it lapses like any other: an older release leaves each claim it takes so, since it writes the boundary alone.
Each pass, before its reads, gives back the claims whose lease is 30 minutes or more old, the longest lapsed first, 100 to a transaction, so their receipts are owed again and their objects read once more.
The claims of a query or a list are written as if their 30 minutes were over, so where the process stops before the answer, the next pass gives them back.
A pass does not look for an answer in the stream: an answer is stored together with the end of its claim, before it is published, so a claim that still has a lease has none there that settles it.
A pass gives claims back for a quarter of the time that it has left at most, its search for them included, and the rest waits for the next pass.
An answer through a boundary settles each receipt of its object at or before that boundary, whatever claim the receipt holds when the CI intake applies it: none, its read's own, or a later read's.
Where the pass does not get the locks of 100 claims within 10 seconds, those claims stay for the next pass.
The release of a lapsed claim moves each range's cursor that has passed a released receipt back to just before the earliest of them, so its object is read again when it is the oldest one owed.
The release takes the object's lock.
A receipt that inherits an object's claim takes the same lock and copies the claim again from the object's other receipts, so a receipt that arrives during the release does not keep the released claim.
A range stays open for late receipts during the coverage window.
The ready ranges go in the order of their stream sequences, the oldest first, and the pass finds out which ones are ready before its first read.
A pass reads objects of at most 8 ranges for each installation (`lossRangesPerPass`), and only a range that it sent a request for counts, so a range with nothing to send hides none behind it.
The objects that a list or a query takes along do not count: they can come from any ready range, and they take no request.
A range ends once it was found 72 hours ago, holds no owed receipt, and no read of it is without an answer.
After the reads the pass counts and reports what each installation still owes, within 30 seconds.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; commit statuses by repository, commit and context.
A query for commit statuses asks for its own cost (`rateLimit` `cost`), so it is priced in points from its own answer, not from the change in the installation's observed total, which another caller's queries move too.
Duplicate receipts do not repeat a read that may have reached GitHub.
Denied, rate-limited or unusable answers leave the receipt unread.
A receipt stays for as long as nothing covers it.
Once its own message is applied, the next delivery reconcile pass deletes it, with three exceptions.
A receipt whose message is still held in part stays until the rest is applied.
A receipt whose object a repair has read stays until it is 72 hours old, so that a later receipt of the object does not repeat the read.
A receipt whose message was applied more than 4 days ago stays until it is 72 hours old too, because Dispatch could forget that message before the stream stops sending the receipt again.
The receipt of a copy on `ENVOY_CI_COPIES` is covered only by a matching answer or by its own delivery, applied by the CI intake; a full backfill does not cover it.

A read GitHub refuses with a rate limit reaches the repair as that limit and not as GitHub's answer, so the repair publishes nothing for it.
Such a refusal is any 429, with or without rate-limit headers, a 403 whose headers or body name the limit, or a status query answered 200 whose errors entries name the limit or whose headers ask for a wait while it holds no status.
A 403 or 429 counts whether its body arrived whole or was cut off, once what names the limit has arrived, even inside a string GitHub cut off, and a cut-off answer at any other status counts once a whole top-level message or a whole type or message of an errors entry names the limit.
A body is cut off when GitHub ends the transfer before its declared length, or when the JSON object it starts does not parse to its end, so a cut-off 200 whose only sign of a limit is a wait header holds nothing.
Every refusal is judged on the decoded text of its body when the body is JSON, up to where GitHub cut it off inside a string, and on its bytes otherwise.
Wording in a body that is not JSON names a limit only at a 403 or 429.
The error of a cut-off 403 or 429 says how many bytes of its body arrived, and no reader takes those bytes for GitHub's whole refusal.
The client records a hold that later requests under the same limit check before they go out.
The hold lasts the refusal's `Retry-After`, else the time to its `X-RateLimit-Reset` when no request is left, else a minute.
A secondary limit that a query sent with an installation token meets also holds the App's queries for that wait, and strikes the installation: the installation's requests are held for at least a minute, even when `Retry-After` names less.
Each further strike within an hour of the last doubles that minute, up to 64 minutes, and a strike never shortens a hold already recorded.
A status query GitHub answers with its data while asking for a wait before the next query, as it answers the query that spends the last point, is read, and the wait holds the next query.

A rollback to a release without `ci_repair_looks` runs `envoy-dispatch ci-lane legacy` first if the lane serves.
That release searches the whole view, and on a full record the search ends at its limit, so nothing would complete the record that Dispatch still answers from.

A rollback of Dispatch to a release without `ci_repair_outbox` runs the down files of three migrations, in this order, once no process of the newer release serves:

- `20261230123000_ci_repair_gap_reads`: the view `ci_repair_needs` stops reading the columns that the next file drops.

- `20261230050800_ci_status_gap_proof`: without it, a commit status that the older release stores is held once a gap is recorded.
  With it, the older release judges a status by the time of its last message again, so it can take as passed a status that the newer release held after a gap.

- `20261230040354_ci_repair_outbox`: it frees each claim that no published answer settles: one whose answer the outbox still holds, and one that still has its lease because its read stored no answer or got a server error.
  It also opens each finished range again that holds such a claim.
  The older release never reads a claimed object again and reads only open ranges, so without this file it would read none of these objects.

What `20270101070000_ci_repair_looks`, `20261230052500_ci_repair_passes` and `20261230040353_ci_receipt_claim_lease` add can stay: the older release does not use the tables and columns, and the changed function `ci_evidence_repository_id` serves it as well.
To take these three back as well, run the down file of `20270101070000` first, that of `20261230052500` right after that of `20261230123000`, and that of `20261230040353` last.

## Logs and metrics

- `dispatch ci repair: owed objects`: for each installation's account with owed objects due in the pass, how many were `due`, how many it `read`, the `requests` that took, and how many are `left` for a later pass.

- `dispatch ci repair: an owed object remains unread`: the read got no answer, or its answer was not published, so the next pass reads the object again.
  The line names the object and the `need` that started the read.

- `dispatch ci repair: a repository's owed objects remain unread`: the App cannot read the repository, or its lookup failed.
  The pass spends one lookup on it and its objects stay owed.

- `dispatch ci repair: the App does not cover some repositories of an account; their owed objects remain unread` (WARNING): the App's own lists leave out `count` repositories of `account` (`repos`) that owe an object.
  Install the App on them, or leave them: the pass sends no request for them.

- `dispatch ci repair: the App's repositories of an account were not listed; each of them that owes an object is asked for` (WARNING): GitHub did not answer the App's own lists, so this pass looks up each repository that owes an object, within those objects' share of its requests.

- `dispatch ci repair: the intake is stuck or holds no position; no owed object is read this pass`: copies wait and the intake has committed nothing for 2 minutes, or it has recorded no position on the copy stream.

- `dispatch ci repair: gave up`: an object's repair gave up, once for each object in a process, with the object, its `need`, and the event's time (`origin`).
  A new process logs those of the last 24 hours again.

- `dispatch ci repair: report the objects that gave up` and `dispatch ci repair: list the owed objects` (ERROR): a database or broker read failed, so the pass leaves that part out and the next one tries again.

- `dispatch ci repair: a read of the owed objects ran out of time, so the pass goes on without it` (WARNING): a statement on the view `ci_repair_needs` or on the gaps reached its limit (`limit_seconds`), and the next pass tries again.
  Where `read` is `gap_ends`, a gap that the intake is past stays open, so this pass reads no status that a gap holds.
  Where it is `comparison`, the pass does not know which commits changed, so it reads no owed object but those that are read for all commits at once.
  Where it is `all_commits`, those are the ones that it leaves out.
  Where it is `group`, it leaves out the 500 commits of that statement, and the next pass reads them after the others.
  Where it is `gap_reads`, the pass reads no status that a gap holds.
  An object that gave up at a commit that the pass could not read keeps its place in the gauge.

- `envoy_dispatch_ci_repair_needs_read_timeouts_total{read}`: how often that line was written, for each `read`.
  While it rises for `comparison` or `group` in every pass, the owed objects of some or all commits are not read, and heads that lack one stay not whole.
  The lost objects are still read and the stored answers are still published.

- `dispatch ci repair: searched the needs`: how many `commits` the pass had to look at, how many are `left` for a later one and how many of those it read are `owing`, with the time of the comparison (`comparison_ms`) and of the looks (`looks_ms`).
  After this release, and after each migration that changes the rules, every commit needs a first look, so `left` starts high and falls from pass to pass.
  What those commits owe is not read before their look.
  A commit that owes something is read in each pass, so once `left` is 0, `owing` counts all of them.
  An object that gave up still counts.

- `dispatch ci repair: the stream of the answers is too full, so these reads stop for this pass` (WARNING): once in a pass for each stop, with `reads` (`lost` or `owed`), the bytes that the stream holds (`stream_bytes`), its limit (`stream_limit`) and the share in percent (`stop_percent`).
  The gauge `envoy_dispatch_ci_repair_stream_stop` is 1 for each `reads` that the last pass stopped, else 0.

- `dispatch ci repair: the pass cannot ask how full the stream of the answers is, so these reads stop` (ERROR): NATS gave no answer; the gauge is 1 here too.

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage writes the ERROR line of a gap, `dispatch ci intake: messages left the stream before Dispatch read them`, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch writes the line.

- `dispatch ci repair: the reads after a gap started`: a recorded gap can no longer grow and holds a commit status at the head of an open pull request; `heads` counts those heads.
  While the gap can still grow the repair reads nothing for it and writes no line, so only the gap's own ERROR line shows that time.

- `dispatch ci repair: the reads after a gap ended`: no such status is owed a read any more; `heads` counts the heads of open pull requests that the gap still holds, and the line is an ERROR where any is left.
  For those, GitHub gave no answer for 24 hours, or the recovery cannot read the receipt.
  Each start has one such line, whichever process writes it.
  A merge group's head is in neither number.

- `dispatch ci loss recovery: scan`: the place of a proven range after a pass, and the receipt rows of the range that the pass looked at (`scanned`).
  The next pass begins at the receipt of `after_seq`, 0 stands for the start of the range, and `finished` tells whether the range has ended.
  A line that shows no movement is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: owed`: after each pass, one line for each installation that unread receipts in a proven range still name: the installation and its account, the distinct objects owed, its `allowance`, the reads it sent, the spacing of passes, the seconds the owed objects take to read at that allowance (one spacing for each allowance's worth; at an allowance of 0, from the window's reset at `CIRepairReadsPerPass` a pass), and the REST core window.
  The `allowance` is what that window had left under 55% when the pass named the installation, at most `CIRepairReadsPerPass`, and that number where the process had not seen it; the estimate does not look at the GraphQL limit.
  The spacing is the longer of the time between this process's last two passes and the pass interval plus the pass's own time.
  A receipt stays owed until a read claims it or another receipt's claim covers it, and is owed again once a claim whose read did not end is released.

- `dispatch ci loss recovery: the pass sends nothing, as the most that may send have begun`: `passes` passes that sent a request began in the last `minutes` minutes, so this one sends none and every receipt stays owed.
  It needs a pass that a deploy cut short and another process ran again, more than once in 65 minutes.

- `dispatch ci loss recovery: record the pass before its first request; it sends none` (ERROR): the write to `ci_repair_passes` or `github_send_allowances` failed, so the pass sends nothing and the next one tries again.

- `dispatch ci loss recovery: publish stored answers` (ERROR): the database or NATS failed while the pass published the answers that earlier reads stored, so the rest stays stored for the next pass.

- `dispatch ci loss recovery: release lapsed claims` (ERROR): the pass could not read the claims of reads that did not end, so it gives none back and the next pass tries again.

- `dispatch ci loss recovery: released lapsed claims`: the pass gave back `claims` claims whose reads did not end within 30 minutes, so their receipts are owed again, and `waiting` claims wait for the next pass.

- `dispatch ci loss recovery: lapsed claims stay for the next pass` (WARNING): the write that gives back `claims` claims failed.

- `dispatch ci repair: no recent answer of GitHub names the highest count of this limit; the reads that draw on it wait for the next pass` (WARNING): once in a pass for each limit (`resource`) of an `installation` whose count is unknown.
  No answer named its highest count in the last 5 minutes, or the process keeps none.
  Where a count is kept, `stale_reset`, `stale_used` and `stale_age` give its reset, its used count and its age; where the pass's reading failed, `probe_error` gives its error; `passes_held` counts the passes in a row in which this limit was unknown.
  A full limit writes no such line.

- `dispatch ci loss recovery: published a stored answer`: a pass published an answer that a read stored and did not see the broker store, as after a process that stopped between the two.

- `dispatch ci loss recovery: a stored answer does not decode and stays unpublished` (ERROR): a row of `ci_repair_outbox` does not decode, so no pass publishes it, and its claim holds no lease, so no pass reads its object again.
  An operator deletes the row and sets `claimed_at` to `now()` on the receipts whose claim it names (its object, `stream_epoch`, `raw_stream` and `claimed_through`); the first pass 30 minutes later releases the claim and reads the object again.

- `dispatch ci loss recovery: receipts of a repository remain unread`: the App is not installed on a repository, or its installation is suspended, so the pass reads none of its receipts and the cursor moves past them.

- `dispatch ci loss recovery: a request for several objects failed, so each of them goes alone` (WARNING): the query for `objects` commit statuses of `account`, or the list for that many other objects, got no usable answer.
  After a query, the pass sends no other query for several statuses; after a list, the next lists still go out.

- `dispatch ci loss recovery: the pass reads no status alone, as the most passes that may have done so; the rest waits` (WARNING): `passes` passes of the last `minutes` minutes read statuses of the `installation` one by one, so the ones that this pass has left stay owed.

- `dispatch ci loss recovery: record that the pass reads statuses one by one; it reads none so` (ERROR): the write to `ci_repair_passes` or `github_send_allowances` failed, so the statuses stay owed.

- `dispatch ci loss recovery: a repository names another installation than the pass's; the account waits for the next pass` (WARNING): GitHub covers `repo` with `installation`, and the pass began the reads of `account` with `pass_installation`, as after the App was installed again.
  Only the kind of read that met it stops, lost objects or owed ones.

- `dispatch ci loss recovery: count owed objects` (ERROR): the count after the reads failed or took more than 30 seconds, so the pass writes no `owed` line and the two gauges below keep the numbers of the pass before.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer, or the lookup of its repository's installation failed.
  An object GitHub answered is not read again for that loss, whatever the answer, except a server error, a rate-limit refusal or an answer without the status that a query asked for.
  So after this line, expect a new read only where the request was never sent, GitHub refused it with a rate limit, or the claim's lease lapsed with no answer stored that settles it.

- `envoy_dispatch_ci_repair_owed_objects{account, installation}` and `envoy_dispatch_ci_repair_drain_seconds_estimate{account, installation}`: the owed objects and seconds of the line above, from the process's last pass.
  An installation owed nothing has no series, an installation the pass has not named has an empty `installation` label, and a process whose last pass began two pass intervals ago reports none.
  While the delivery reconcile's lease moves between processes, two processes can report; the newest pass is the one to read.

- `envoy_dispatch_ci_repair_gave_up_objects{can_hold, head_open}`: the objects whose repair gave up, by whether they can hold the listener's settlement and whether their head is an open pull request's.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake, and a listing whose answers could not be published, as `failed`.
  Owed objects use the needs `1` to `10` and `12` of `ci_repair_needs`, and receipt recovery uses need `11`.
  Both send the `envoy-dispatch-ci-repair` user agent and count under the caller `ci_repair`.
