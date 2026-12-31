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
Each observation of the copy lane that names copies the repair can work, a lost prefix or the guarded span of a replaced `dispatch-ci`, gets a loss range of exactly its extent (`ci_loss_recovery`), in the same transaction as its gap row.
The intake only inserts loss ranges: an observation of an extent that already has a range writes no second one and changes nothing of it, and two observations of different extents keep two ranges.
An operator purge's gap row of the copy position's stream epoch gets a range at the repair's next pass, one for each extent, from the newest lower bound the purges of that extent recorded.
Recovery waits for the receipt intake to catch up to the retained boundary.
A range starts `unknown` with reason `publish_bound_unknown` when its copies' lower publish bound is unknown ([CI intake](/legion/dispatch/server/ci-intake/)): it stores the stream's creation time as its earliest copy, which no receipt coverage proves.
Each pass first moves back to `waiting` every range that a gap row of the same extent bounds with a later sound `gap_from` than the range was judged under, from that bound, with its receipt coverage cleared and its cursor kept; a range that was covered marks every open head owed.
The pass judges the locked row as it stands, so a coverage proved meanwhile at or after the new bound wins.

A retained copy or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.


## What a covered range proves

The webhook listener stores a receipt in `ENVOY_CI_RECEIPTS` before publishing a copy to `ENVOY_CI_COPIES`.
The receipt names the copy stream incarnation and the sequence after the last copy the listener saw.
Another delivery can take that sequence before the copy arrives.
JetStream checks that the copy stream still holds the writer's marker for that incarnation before accepting the copy.
The listener then stores the broker's accepted sequence before answering GitHub with success.
The [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/) retries 5xx answers for the GitHub App's webhook.

Dispatch uses the accepted sequence to prove the delivery belongs to a lost range before it asks GitHub for the object.
A receipt from a copy-first listener already names the accepted sequence.
A receipt with only a lower bound leaves its object incomplete until a redelivery, an applied copy, or a matching answer supplies the missing evidence.
A retained copy of the same delivery still takes precedence over a recovery read, and the repair waits for it without reading a copy: the first pass that would read a receipt keeps the copy stream's last sequence as the receipt's copy wait (`copy_wait_through`), and the repair claims and reads nothing for the receipt until Dispatch's committed copy position (`last_applied_seq` of `dispatch-ci-copies` at the receipt's stream epoch) reaches that sequence or the stream's first sequence passes it.
The copy intake has then applied every copy up to it, its own copy among them, or the stream no longer holds it.
A copy stored after that first pass, a redelivery, is not waited for, and costs the one read the receipt needs anyway.
The wait sends no request to the hub: the pass reads the copy stream once, and the committed position is a database row.
Where the intake holds no position at the receipt's stream epoch, the repair's claim is refused, and the receipt waits until the intake holds one.
A position that is too far makes the repair read the receipt now, once, possibly while its copy is still held.
A position that is too short leaves the receipt until the stream's first sequence passes the wait.
GitHub matches status contexts without case, so an unanswered status receipt also withholds a stored status whose context matches the receipt's without case.
A receipt of a commit status names that status's `created_at` and GitHub id (`status_created_at`, `status_id`), and a read settles it only where its answer holds a status of that context, spelled as the receipt spells it, that GitHub created at or after that time: a read whose boundary reaches the receipt began after the listener took the delivery, but GitHub's list can still answer the status held before it.
A status of the receipt's own second settles it only with an id at or above the receipt's.
The loss repair uses one GraphQL query for the named context.
The answer contains the current status's creation time and lacks its numeric status ID, so it settles a versioned receipt only when that receipt names an earlier second.
A `RepairBodyOmitted` answer begun at or after the marker can clear it and update the status under the held ID when GitHub returns the same second without an ID.
Receipt settlement still requires a newer second or a sufficient numeric ID.
A read the pass's request budget refuses before it is sent gives its claim back and counts as no read.
A sent read keeps its claim through its copy boundary, including when its answer leaves a receipt unsettled.
Another version of the same context within that boundary cannot trigger another read.
An unsettled status receipt keeps the context incomplete until an applied answer or delivery settles it.
A receipt of an earlier release names no creation time and settles as before.
A delivery receipted by a listener of this release and one of the release before takes the version from whichever receipt names it.
Dispatch saves the greatest status version proved by the GitHub answer when it advances a receipt's coverage, even for an unversioned receipt.
The proof keeps an absent numeric ID empty and is separate from the version the webhook receipt names.
Learning the receipt's version opens the debt again so the loss scan can apply the version rule.
Coverage from an applied copy stays.
The database moves the answer of a receipt row that names a status version only in a transaction that says it settles by the status version, which this release's settle and prune do; a Dispatch rolled back past this release leaves such a row unanswered, its context reading `ci_copy_not_applied`, until this release reads it again.
Such a Dispatch can still claim the row, and its claim would keep the row out of every loss scan, so a claim written outside such a transaction is marked as not this release's (`claim_versioned` false), and each loss pass takes such claims back from rows that name a status version and reads them again.
A `ci-backfill --statuses-only` answer can settle a same-second receipt when it names a sufficient status ID and its copy boundary reaches the receipt in the same copy stream incarnation.

A loss range is covered once Dispatch has applied every receipt stored up to a time at or after it observed the range (phase `ready` or `finished`, with a receipt stream incarnation).
Dispatch takes that proof only from the receipt durable `dispatch-ci-receipts` as the topology declares it, delivering every retained receipt (`DeliverAll`) with explicit acknowledgements and no delivery limit; a durable re-created with `DeliverNew`, another acknowledgement policy or a delivery limit can show a floor past receipts it never delivered or that Dispatch never applied, so no range covers until it is created as declared.
The intake records each receipt it commits, and when the durable's acknowledgement floor passes a retained receipt it never committed, it marks the floor unproved (`ack_unproved_at`): a limit set and removed again in place leaves its moved floor behind, so no range covers until the durable is created again from the topology.
That ledger starts where the intake's position stood when it first watched the durable, after the durable was created again, or on the first watch of this release (`ledger_from`), and the receipts below its start were never checked, so a range covers only once the receipt stream's first retained receipt is past that start: after an upgrade, create `dispatch-ci-receipts` again from the topology, or wait out the receipt stream's 72-hour retention.
The intake may apply a report of an accepted sequence after it first observes the range.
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
Suspend the lane and drain copy writers before replacing either stream so operators can account for the data the replacement removes.
A lane gap that a covered range holds whole stops marking statuses `status_before_lane_gap`:
a context with no receipt in it had no delivery, so its stored status is current, and a context with a receipt the repair has not answered reads `ci_copy_not_applied` until it does.
A gap that no covered range holds still marks every status stored before its end: one whose range is waiting, unknown or on the legacy stream, one of copies stored before the activation, and one whose extent is unknown.
A measured legacy gap with no recorded reason keeps its own `gap_to` until one covered range of its epoch contains the whole gap.
For measured gaps with a recorded reason, covered ranges of the same stream epoch can jointly release their copies.
The per-copy cutoff rule below applies only to those rows.
Each held copy holds the lane until the earliest `gap_to` among the rows that name it, so a later observation of a copy with a later end does not move the lane gap later.
The intake records a gap's extent when it measures a lost prefix, and the purge command records the extent of what it removes.
A gap recorded for a stream re-created under the intake, for a replaced `dispatch-ci` that does not deliver from the stream's first copy, for a message left unworked past the stream's age limit that names no first unacknowledged copy, and every unmeasured gap row a build before this one wrote with none, has an unknown extent and holds the lane until a full backfill of each head ([CI backfill](/legion/dispatch/server/ci-backfill/)).
A replaced `dispatch-ci` that delivers from the stream's first copy guards the copies after the fetched position: its gap clears once the covered ranges of its epoch hold that span, and at once when the span is empty.
A gap recorded for a copy left unworked past the age limit names the first copy the copy durable had not acknowledged (`unapplied_from`).
It clears only when a covered range of its epoch holds that copy and a durable proof of the same epoch names that copy lost (`durable_proved`): a measured prefix, an operator purge's row, and a row of another epoch never clear it.
This release writes no durable proof, so such a gap holds until a later release proves its copy lost or a full backfill covers the head.
A gap row that a build before this one promoted to the copy at its anchor keeps that extent.
The merge window's view of a head stops being current when a covered range moves the gap end back, as when a new gap moves it forward.

## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects.
It sends object requests one at a time under the existing reconcile lease.
Before it reads or writes the copy lane, the pass takes the lane as its writer ([CI lane](/legion/dispatch/server/ci-lane/), "Writers of the copy lane"), and while a writer of a later release holds the lane the pass ends with an error and writes nothing.
A pass takes at most 8 loss ranges, the least recently checked first, and moves each range it visits to the back of that order, also one it passes by because the stream still holds its copies or its receipts are not ready, so such ranges keep no later range out of a pass.
The durable cursor of each range resumes unfinished work; it stays open for late receipts during the coverage window.
A pass that paged a range before a later pass moved it back to `waiting` changes nothing of it, even where another pass made it ready again at the same cursor.
A claim of a receipt holds only while the range the pass paged it for is still ready under the bound the pass paged with: the claim takes that range's row for share, so a range moved back meanwhile makes the claim wait, and then claim nothing.
On the dedicated copy stream, a range can claim a receipt that names a sequence below its first copy, since a receipt names only a lower bound of its copy's sequence.

The repository's App authorizes the read.
The repair reads check runs, suites and workflow jobs by object ID and workflow runs by ID and attempt.
It reads a commit status by repository, commit and context through one GraphQL query.
Duplicate receipts do not repeat a read that may have reached GitHub.
A read the request budget refuses before it is sent is tried again in a later pass.
A sent read that leaves the receipt unsettled keeps its claim.
A GraphQL status query asks for its own cost (`rateLimit` `cost`) so the repair charges the points from that answer to its own request budget.
Each HTTP redirect spends from the same pass request budget. If the budget refuses a redirect after the first request was sent, that read keeps its claim.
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

The down file of migration `20261223055212_ci_stub_rows` serves only a rollback of Dispatch below its [rollback floor](/legion/dispatch/server/processes/), which is not supported.

## Logs and metrics

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage uses the existing `dispatch-ci-intake-gap` ERROR alarm, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch emits the alarm, once for each incomplete window: a later range of the same first copy and reason logs no second line.
  This line is its own alarm, apart from the count of copies of possible loss ([CI intake](/legion/dispatch/server/ci-intake/)).

- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.
  After a request for a lost object may have reached GitHub, the repair does not ask again for that loss, whatever GitHub answered.
  So after `dispatch ci loss recovery: receipt remains unread`, expect a new read only where the request was never sent.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.
