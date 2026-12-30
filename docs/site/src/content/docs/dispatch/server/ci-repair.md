---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains.
It uses a retained receipt to name each missed GitHub object, and publishes GitHub's answer on the CI lane for the intake to apply.

## What proves a loss

On `ENVOY_CI_COPIES`, the copy durable's own deliveries prove a loss.
Each delivery carries a stream sequence and a consumer sequence, and the consumer sequence counts every message the consumer has delivered.
So where a delivery's consumer sequence follows the one before it while its stream sequence jumps, the stream no longer holds the copies between them.
The intake records those copies, and only those, as one gap row of the durable's proof (reason `retention_prefix`, with `durable_proved`), from the publish time of the delivery before them (`gap_from`) to that of the delivery after them (`gap_to`).
It records the row also where the lane has applied a copy after the lost ones.
Three conditions carry that reading, and the intake checks them at each watch:
both deliveries come from the consumer incarnation that delivers now, since a replacement counts from its own start;
the consumer delivers every copy the stream stores, with the stream's whole subject set as its filters and a delivery policy that starts somewhere and then passes nothing over;
and neither delivery is a redelivery.
A lost sequence does not on its own name a CI object.

The copy position keeps the last delivery that a holder of the lane judged in an unbroken chain, with the stream and consumer incarnation it came from (`delivered_seq`, `delivered_consumer_seq`, `delivered_at`, `delivered_epoch`, `delivered_consumer_created`), so the next holder judges its first delivery against it.
A holder whose chain broke saves nothing, and leaves the saved delivery for the next holder.
A replacement keeps the durable's name, so the intake judges a fetched batch only where the read before the fetch named the consumer the watch reads, and hands any other batch back unapplied.
Where only the consumer's filters changed between that read and the watch, the batch is that consumer's and is applied, and the intake judges it as a narrowed one, so its jumps prove nothing and are held and recorded (`consumer_filter_not_the_whole_stream`).
A watch that fails after it judged keeps the losses it proved for the next watch of the stream epoch, since the deliveries that proved them are gone.
It also keeps the deliveries it could not judge for the next watch of the same consumer, since the broker delivers them again under new consumer sequences, which prove nothing.
A writer that takes the lane after a writer of an earlier generation puts a fence start in place of the saved delivery: the fetched copy at consumer sequence -1, with no publish time ([CI lane](/legion/dispatch/server/ci-lane/), "Writers of the copy lane").
No delivery follows a fence start, so the first delivery after it proves nothing.
Where no saved delivery of the delivering consumer exists, after a bind, a stream re-creation, or a replacement that does not deliver from the stream's first copy, the intake judges the first delivery against the copy it last fetched or applied, as a fence start.
A first delivery past the copy after it is then an unattributable jump, so a copy lost before that delivery is recorded, and a first delivery of that copy itself starts the chain.

A replaced `dispatch-ci` that delivers from the stream's first copy delivers every copy the stream still holds after the fetched one.
So the intake judges the replacement's first delivery against the replacement's start, the fetched copy at consumer sequence 0, and that delivery proves every copy between the fetched copy and itself lost.
That start takes the replacement's lower publish bound, and where that bound is unknown ([CI intake](/legion/dispatch/server/ci-intake/)), the start's bound stays unknown until a real delivery of the same stream and consumer replaces it.

A jump that this process cannot attribute proves nothing: one after deliveries this process did not see in an unbroken chain, as the first delivery after a fence start (`unattributed_delivery_jump`), and one of a durable whose filters or delivery policy pass over copies the stream holds (`consumer_filter_not_the_whole_stream`).
The intake counts each such jump and logs it ([CI intake](/legion/dispatch/server/ci-intake/)), and holds the span it passed over on the copy position (`held_jumps`) with the copies of it seen delivered so far, so a holder that stops leaves the span and those copies to the next.
Another reader may still be handed copies of the span, so the lane holds it until the durable holds no unacknowledged delivery but this lane's own, or until the copies' age limit has passed since the delivery that jumped, after which no reader can be handed one of them.
A span whose every copy a holder of the lane has seen delivered by then is dropped.
Any other is recorded as a gap row and a loss range that the durable did not prove, under the jump's reason, from the publish time of the delivery before the span to that of the delivery that jumped.
Where the delivery before the span has no publish time, as a fence start, the row's `gap_from` is the stream epoch's creation time and its loss range starts unknown (`publish_bound_unknown`).

When the durable has nothing left to deliver and the stream's first sequence has passed copies after the last one the lane holds, no later delivery proves those copies lost.
The intake records them once, as a gap row and a loss range that the durable did not prove (`retention_tail_unproved`), ending at the stream read that found the stream's first sequence, and judges the next tail from its end.
A copy this lane handed back for a retry does not keep the durable from being quiet once the broker holds nothing for any reader: the tail then starts at the first such copy.
That copy may precede the last applied one, so the tail's lower publish bound is then the earlier of the position's bound and the earliest publish time of the copies handed back, that time alone where the position's bound is unknown, and the stream's creation time where one of those copies has no known time.
The lane forgets a copy it handed back only once a recorded row of the epoch names that copy, so a row of another span leaves the next tail starting at it.

A copy the lane fetched and never applied leaves no jump: the durable delivered it, and once a later copy commits, the lane's checkpoint has passed it.
The intake reads the stream epoch before and after the pull.
If both reads agree, the intake writes one `ci_copy_fetches` row per copy before it applies or hands back the batch.
A held copy or a copy handed back for retry keeps its row.
If the epoch changes or the second read fails, the intake records an unmeasured `fetch_ledger_unverified` observation and hands back the batch.
If the intake cannot commit the evidence, the batch stays unacknowledged for redelivery.
Once the durable's acknowledgement floor passes a row, the durable will not deliver that copy again: the floor passes a copy only when it is acknowledged, when its delivery limit is spent, or when the stream removed it.
The durable reports its floor past a copy whose delivery limit is spent only at its next acknowledgement, so that copy is judged once a later copy is acknowledged.
At each watch the intake deletes the rows the floor passed, and records each run of consecutive copies among them as lost, one gap row of the durable's proof (reason `fetched_not_applied`, with `durable_proved`) from its first copy's publish time to its last one's, unless a copy's delivery has a claim of its kind with no hold pending, or the copy was parked.
A copy whose claim still waits on a hold counts as lost, so the repair reads its object once though the hold may still finish.
A copy in the batch that the watch judges keeps its row, though the floor passed it: the lane may still apply the copy it holds after the stream removed it, and a later watch judges the row if the lane hands the copy back.
A run is an observation of its own: it may name copies a quiet tail, a jump's span or a purge also names, and each copy still counts once ([CI intake](/legion/dispatch/server/ci-intake/)).
A copy this lane handed back for a retry keeps its fetch row, so the intake both records it in a quiet tail and proves it lost once the floor passes it.
The watch deletes rows from earlier stream epochs without judging them and keeps rows from later epochs for the next watch.
Fetch inserts, the watch, and apply transactions take the lane lock.
An apply checks the current writer and position epoch, deletes its fetch row in the same transaction, and commits only while its own duty hold is live.
A release before the fetch record neither writes nor clears these rows; the first writer of a later release to take the lane after one held it deletes them unjudged ([CI lane](/legion/dispatch/server/ci-lane/), "Writers of the copy lane").

On this stream the first retained sequence proves nothing by itself, since a replica reports its own retention, and neither does elapsed time, since a lane that was behind longer than the copies' age limit lost nothing while its durable delivered every copy.
So the copy lane records no lost prefix from the stream's first sequence and no age finding: the rows of those reasons (`metadata_prefix`, `oldest_uncommitted`) come from an earlier release.

Each observation of the copy lane that names copies the repair can work, a loss the durable proved, a run of the fetch record, a quiet tail, a jump's span or the guarded span of a replaced `dispatch-ci`, gets a loss range of exactly its extent (`ci_loss_recovery`), in the same transaction as its gap row, observed at the watch's own reading of the stream.
A loss the copy durable's deliveries proved is retained through its own last copy (`retained_through`), since the stream no longer holds its copies and none of them can still be applied, and a run of the fetch record is retained the same way, since the durable's floor passed its copies and it delivers none of them again.
A quiet tail and a jump's span prove nothing and another reader may still hold their copies, so they, like a replaced consumer's span, are retained through the stream's last sequence at the watch, and the applied gate waits for them.
The intake only inserts loss ranges: an observation of an extent that already has a range writes no second one and changes nothing of it, and two observations of different extents keep two ranges.
An operator purge's gap row of the copy position's stream epoch gets a range at the repair's next pass, one for each extent, from the newest lower bound the purges of that extent recorded.
Recovery waits for the receipt intake to catch up to the retained boundary.
A range starts `unknown` with reason `publish_bound_unknown` when its copies' lower publish bound is unknown ([CI intake](/legion/dispatch/server/ci-intake/)): it stores the stream's creation time as its earliest copy, which no receipt coverage proves.
Each pass first moves back to `waiting` every range that a gap row of the same extent bounds with a later sound `gap_from` than the range was judged under, from that bound, with its receipt coverage cleared and its cursor kept; a range that was covered marks every open head owed.
The pass judges the locked row as it stands, so a coverage proved meanwhile at or after the new bound wins.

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
The covered ranges of a stream epoch hold a gap's copies together: a copy is held while no covered range of its epoch names it, so the union of several covered ranges can hold a gap that no single range holds, a policy change of this release.
Each held copy holds the lane until the earliest `gap_to` among the rows that name it, so a later observation of a copy with a later end does not move the lane gap later.
The intake records a gap's extent for each loss its copy durable's deliveries prove, each quiet tail and each jump's span, and the purge command records the extent of what it removes.
A gap recorded for a stream re-created under the intake, for a replaced `dispatch-ci` that does not deliver from the stream's first copy, for a message left unworked past the stream's age limit that names no first unacknowledged copy, and every unmeasured gap row a build before this one wrote with none, has an unknown extent and holds the lane until a full backfill of each head ([CI backfill](/legion/dispatch/server/ci-backfill/)).
A replaced `dispatch-ci` that delivers from the stream's first copy guards the copies after the fetched position: its gap clears once the covered ranges of its epoch hold that span, and at once when the span is empty.
A gap an earlier release recorded for a copy left unworked past the age limit names the first copy the copy durable had not acknowledged (`unapplied_from`); this release records no such gap.
It clears only when a covered range of its epoch holds that copy and a durable proof of the same epoch names that copy lost (`durable_proved`), as a loss the copy durable's deliveries proved does: a measured prefix, a quiet tail, a jump's span, an operator purge's row and a row of another epoch never clear it.
Until then, or until a full backfill covers the head, such a gap holds.
A gap row that a build before this one promoted to the copy at its anchor keeps that extent.
The merge window's view of a head stops being current when a covered range moves the gap end back, as when a new gap moves it forward.

## How it reads

Each delivery reconcile pass scans at most 128 candidate receipt rows and sends at most 100 GitHub requests, including credentials and redirects.
It sends object requests one at a time under the existing reconcile lease.
Before it reads or writes the copy lane, the pass takes the lane as its writer ([CI lane](/legion/dispatch/server/ci-lane/), "Writers of the copy lane"), and while a writer of a later release holds the lane the pass ends with an error and writes nothing.
A pass takes at most 8 loss ranges, the least recently checked first, and moves each range it visits to the back of that order, also one it passes by because the stream still holds its copies or its receipts are not ready, so such ranges keep no later range out of a pass.
The durable cursor of each range resumes unfinished work; it stays open for late receipts during the coverage window.
A range of the copy stream waits until the stream holds none of its copies, unless the union of the durable's proofs contains it (`ci_loss_proved`): such a range names copies no consumer will apply.
The pass reads a range's receipts from the stream's first sequence only once the copy intake has applied every copy after the range through its `retained_through`, or the stream holds none of them any more, as the copy durable and the stored position show ("What a covered range proves").
Where that gate fails for a proved range, as for a range that an earlier observation recorded with a later `retained_through`, the pass reads only the receipts of the range's own copies, under the range's authority (stage 1).
Stage 1 keeps a cursor of its own for each range (`proved_after_raw`, `proved_after_receipt`, `proved_after_guid`), so receipts declined early in a range never keep a later one from its read, and at the range's end it starts again from the range's first copy.
Stage 1 never finishes a range and never moves the range's other cursor (`after_raw`, `after_receipt`, `after_guid`): only the read from the stream's first sequence, once the gate passes, finishes it.
A pass that paged a range before a later pass moved it back to `waiting` changes nothing of it, even where another pass made it ready again at the same cursor.
A claim of a receipt holds only while the range the pass paged it for is still ready under the bound the pass paged with: the claim takes that range's row for share, so a range moved back meanwhile makes the claim wait, and then claim nothing.
On the dedicated copy stream, a range can claim a receipt that names a sequence below its first copy, since a receipt names only a lower bound of its copy's sequence.

The repository's App authorizes the read.
Check runs, suites and workflow jobs are read by object ID; workflow runs by ID and attempt; a commit status whose receipt names its version from the first page of the commit's REST status list, and any other commit status, or one that page does not hold, by repository, commit and context through GraphQL.
Duplicate receipts do not repeat a read that may have reached GitHub.
A read the request budget refuses before it is sent is tried again in a later pass.
A sent read whose answer is denied, rate-limited, too large or without the object leaves the receipt unread and is not read again.
A status answer that holds the object but does not settle its receipt is read again in a later pass, three reads in all for a status version.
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

- A loss range with incomplete receipt coverage uses the existing `dispatch-ci-intake-gap` ERROR alarm, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch emits the alarm, once for each incomplete window: a later range of the same first copy and reason logs no second line.
  This line is its own alarm, apart from the count of copies of possible loss ([CI intake](/legion/dispatch/server/ci-intake/)).

- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: proved range scan`: a stage-1 read of a proved range, with the range (`first_seq`, `last_seq`) and the receipt rows scanned and processed in the pass.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer.
  After a request for a lost object may have reached GitHub, the repair does not ask again for that loss, whatever GitHub answered.
  So after `dispatch ci loss recovery: receipt remains unread`, expect a new read only where the request was never sent.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.
