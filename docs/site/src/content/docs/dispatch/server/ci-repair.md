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
A status of the receipt's own second settles it only with an id at or above the receipt's, or, where the answer names no id, from a read that began at least 30 minutes after that second.
The loss repair uses one GraphQL query for the named context.
The answer contains the current status's creation time and lacks its numeric status ID, and GitHub documents no order of a context's statuses within one second.
GitHub creates no status of a second once that second is over, so an answer whose read began at least 30 minutes after the second it names holds the last status of that second, and an answer from an earlier read may not.
A late answer settles every receipt of its second within the read's copy boundary, and it replaces a stored status of that second that differs, whatever id the stored one has.
No delivery of that second then replaces what the late answer stored or confirmed, since it can only be of the same status or an earlier one; a later read that names ids, as a backfill's does, still can.
An early answer settles the receipts of earlier seconds alone, replaces no stored status of its own second, and confirms the stored status only where its read began at or after the context's last message and it gives the same state, description and target.
So the repair reads the context of a status receipt no earlier than 30 minutes after the `created_at` that the receipt names, or after the receipt's own storing where it names none.
It reads at once where the record holds a status of that context from a later second than the receipt's, since the answer then names a later second too.
Until its read the receipt stays owed, and its loss range comes back to it.
A body-omitted marker dropped its status's time and id, so GitHub's answer can name the stored status while it does not show the marker's newer one yet.
So an id-less answer of the stored status's second clears a marker only where its read began at least 30 minutes after the marker was stored.
A read that names the stored status by its id as the context's newest, a newer status, or a later delivery clears it at once, and until then the stored status is not served.
No read or delivery of a status older than the stored one clears a marker.
A read the pass's request budget refuses before it is sent gives its claim back and counts as no read.
A read claims every receipt of its context within its copy boundary that is due, and a sent read keeps those claims, including when its answer leaves a receipt unsettled, so none of them triggers another read.
A receipt that is not due yet is not claimed and gets a read of its own, and so does one that Dispatch applies after the read, unless it names a status that the read claimed.
Two receipts that name no status each get a read of their own, since each is due at its own time; only a claim that an earlier release made covers both.
An unsettled status receipt keeps the context incomplete until an applied answer or delivery settles it.
A receipt of an earlier release names no creation time and settles as before.
A delivery receipted by a listener of this release and one of the release before takes the version from whichever receipt names it.
An answer applied before the row named a version proved nothing about it, so learning the version opens the debt again, to the loss scan as well; the coverage an applied copy gives is not a debt and stays.
The database moves the answer of a receipt row that names a status version only in a transaction that says it settles by the status version, which this release's settle and prune do; a Dispatch rolled back past this release leaves such a row unanswered, its context reading `ci_copy_not_applied`, until this release reads it again.
Such a Dispatch can still claim the row, and its claim would keep the row out of every loss scan, so a claim written outside such a transaction is marked as not this release's (`claim_versioned` false), and each loss pass takes such claims back from rows that name a status version and reads them again.
A `ci-backfill --statuses-only` answer can settle a same-second receipt when it names a sufficient status ID and its copy boundary reaches the receipt in the same copy stream incarnation.
A read that settles a receipt records the delivery's GUID, object, and context.
Matching receipt rows use that record across copy stream incarnations, including when GitHub redelivers after `ENVOY_CI_COPIES` is replaced.
A status receipt stays owed until an answer proves its status version.
A newer answer can extend that proof at the same copy boundary.
Each row of a settled delivery keeps the answered sequence it had, so a later delivery's receipt into that incarnation takes no answer from one of them, and no other delivery reads the record.

A loss range is covered once Dispatch has applied every receipt stored up to a time at or after it observed the range (phase `ready` or `finished`, with a receipt stream incarnation).
Dispatch takes that proof only from the receipt durable `dispatch-ci-receipts` as the topology declares it, delivering every retained receipt (`DeliverAll`) with explicit acknowledgements and no delivery limit; a durable re-created with `DeliverNew`, another acknowledgement policy or a delivery limit can show a floor past receipts it never delivered or that Dispatch never applied, so no range covers until it is created as declared.
The intake records each receipt it commits and marks the acknowledgement floor unproved (`ack_unproved_at`) if it passes a receipt without a commit.
This includes a refused receipt and a receipt that expired before the intake read it.
Recreate the durable to start a new ledger.
If a retained receipt would be refused again, resolve the cause or wait until it expires before you recreate the durable.
Each proof records the stream incarnation, the durable's creation time, and the acknowledgement floor the watcher checked.
Only commit markers from an intake that distinguishes committed receipts from refused receipts count toward that proof.
The watcher starts a ledger at the floor it observes on first bind, after durable replacement, or when it takes over from an intake that lacks this proof (`ledger_from`).
Coverage requires the first retained receipt to be past the start of that ledger.
After an upgrade, recreate `dispatch-ci-receipts` from the topology or wait for the stream's 72-hour retention to advance past the start.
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
The repair reads check runs, suites and workflow jobs by object ID and workflow runs by ID and attempt.
It reads a commit status by repository, commit and context through one GraphQL query.
Duplicate receipts do not repeat a read that may have reached GitHub.
A read the request budget refuses before it is sent is tried again in a later pass.
A sent read that leaves the receipt unsettled keeps its claim.
A GraphQL status query asks for its own cost (`rateLimit` `cost`) so the repair charges the points from that answer to its own request budget.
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
  The durable cursor records that outcome before Dispatch emits the alarm.

- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.
  After a request for a lost object may have reached GitHub, the repair does not ask again for that loss, whatever GitHub answered.
  So after `dispatch ci loss recovery: receipt remains unread`, expect a new read only where the request was never sent.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.
