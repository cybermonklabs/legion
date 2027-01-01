---
title: CI repair
---

Dispatch repairs its CI record by reading from GitHub each object that it knows to be missing or incomplete.
It asks for lost commit statuses 20 to a query, and for the other lost objects of a commit with GitHub's lists.
Three things name such an object: the record itself, where a later event proves the object owed, a retained receipt, where the broker no longer retains the object's copy, and GitHub's answer about a commit whose CI messages stopped while something there is still open.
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
  Where nothing proves that an open object should have ended, the repair asks GitHub about its commit first ([Commits whose messages stopped](#commits-whose-messages-stopped)).

- **An unresolved run**, whose deliveries disagree.

- **A suite short of its newest attempt's runs.**
  The read lists that attempt alone (`/check-suites/{id}/check-runs?filter=latest`), one request for each 100 runs.

- **A re-run suite whose runs have no workflow job**, so that nothing places a run in its attempt.
  It is short of its newest attempt's runs, and the same listing places them.

- **A marker**, which the listener sends in place of an object that is too large for the hub.
  A commit status is read by its context at the commit.

- **A recorded gap in the CI lane that no covered loss range holds** ([below](#what-a-covered-range-proves)), which holds each commit status from before it at the current head of an open pull request.
  A newer status may have been lost in the gap, so the record counts the old one for nothing until something newer than the gap proves it.
  The repair reads each such status by its context, with the number `12` as its `need`; the recovery's own reads carry `11`.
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

The whole view takes minutes once the record is full, so a pass reads it only for the commits that can owe something new.
What makes an object owed changes a row of its commit, and each such change raises the commit's generation in the same transaction.
Time alone only makes an owed object due.

- The table `ci_repair_looks` holds, for each commit that a pass looked at, the generation, the repository's id and the rules that it read by, and whether it found anything owed.
  The rules are a hash over the definitions of the view and of each function and view that it reaches, so a migration that changes one of them makes every look old.

- A pass compares every commit in the repair's scope with its look.
  It reads the view again for a commit that has none, for one that changed since, and for one that owed something.
  It reads 500 commits with one statement.

- The first 1,000 of them are commits that no pass looked at, those of open pull requests first.
  Then come the commits that changed or owed something, the one looked at longest ago first, and then the others without a look.
  No group starts later than 15 seconds after the first one, and what is left waits for the next pass.

- Owed objects of two kinds are read for all commits at once: a workflow run attempt that its suite's end leaves open, which can stand at any commit, and a commit status that a gap in the lane holds, which no change of its commit shows.

A look can be deleted at any time: the commit is then read once more.
A pass deletes the looks that are 30 days old and whose commit left the scope.

PostgreSQL ends each of these reads after 20 seconds (`cievents.CIRepairNeedsReadLimit`), and the pass goes on without that answer, so a slow view does not stop the publish of the stored answers or the reads of the lost objects.

## Commits whose messages stopped

A lost message can leave a run open in the CI record, or in the webhook listener's own, with nothing that proves it ended.
Most open runs still run, so the repair asks before it reads.

- **Which commits.**
  A commit is silent when its newest CI message is 10 minutes old.
  A pass judges each commit in the scope that fell silent since the pass before, and each one that the listener asks Dispatch to read again.
  It keeps a row in `ci_silent_commits` for each, and goes on with those that the record or the listener holds open.
  A commit whose lost message the loss recovery still owes, or that has another owed object that was not read yet, waits for that read first.

- **The question.**
  One GraphQL query asks for the check suites of up to 50 silent commits.
  A pass sends at most 8 of them for an installation (`cievents.QuestionsPerPass`), after the other GraphQL reads of what the record proves owed, and they count in that limit.
  A suite of an App other than GitHub Actions that is still queued counts only where the record holds an open run of it, because GitHub makes such a suite for each App at every push.
  While GitHub says that something runs, the repair asks again after as long as the commit has been silent, at least 10 minutes and at most 6 hours, until 24 hours after the first question.
  A query that fails is sent again as two halves, and a commit that fails alone counts as asked.

- **The read of the whole commit.**
  Where GitHub says that every suite has ended, the pass reads the commit's workflow runs, check suites and check runs from GitHub's lists and publishes all of them.
  GitHub's list of the workflow runs decides: where it names a run that goes on, the read ends there and the commit goes back to the question.
  The read takes 3 requests for most commits and at most 20.
  Where the commit is still held afterwards, the repair reads it again 20 minutes after the first read and 40 minutes after the second, and then no more.

So a commit whose last message was lost waits 10 to 15 minutes for the question and is read whole in the next pass after GitHub says that its runs ended.
It waits longer where the repair has reached a limit of its own or of GitHub.
A commit that is still held at the end gets the WARN line `dispatch ci repair: a silent commit is still held`, once.

### After a gap that no receipt names

A gap in the lane can lose a new check run or a whole re-run, and then nothing in the record says that an old result no longer counts.
Where receipts do not name everything that the gap lost, the repair compares commits with GitHub after it, and until then none of them permits a merge.

- It compares the current head of each open pull request that got a CI message before the gap ended.
  It asks about their suites with the same questions, those of approved pull requests first.
  One query of the eight stays for the other open heads while silent commits wait too.

- The questions start 2 minutes after the gap's end, once the gap can no longer grow and no lost range waits for its receipts.

- A commit is proved where the record knows each suite that GitHub names.
  It knows a suite that has ended where it holds the same end or a newer one, and nothing of the suite open.
  It knows a suite that goes on, or one that it holds open itself, only after the pass read all three lists of the commit and the intake applied the answers: the lost message can be the failed end of a run that the record still holds open.
  That read must have begun 2 minutes or more after the gap's end.

- Where the record does not know a suite, the pass reads the commit whole at once, also while a run goes on, and asks again.
  So a commit whose CI runs costs one whole read of 3 to 5 requests, also where nothing was lost.
  A full backfill that reads the commit after the gap proves it too.

- The suites of Dispatch's own two Apps do not count: the App that Dispatch signs as, which writes the merge window's check, and the App of the reviewers' verdicts.
  A queued suite counts only where its App has reported a check run in the repository before.
  GitHub makes a queued suite for each App at every push, but it calls a suite queued also while some of its runs have ended.

- With free places in its queries, a pass also asks about the other commits in the scope that had a message in the 24 hours before the gap's end.
  None of these holds a merge.

At a few thousand open pull requests the comparison takes 10 to 15 minutes, and at ten times as many up to 90.
24 hours after a commit's first question the repair stops asking and writes the WARN line of a commit that is still held, with `held_after_gap`.
The commit still permits no merge: a new push, or a full backfill, ends that.

### How long the search takes

The search for the silent commits takes longest in the first 24 hours after this release, and after a full backfill the judging needs some passes to catch up, the oldest commit first.
Both end by themselves.

## Re-runs of only the failed jobs

When only the failed jobs of a workflow run again, GitHub gives the jobs that it keeps new ids and sends no message for them.
So the record of the new attempt is short of these jobs although no message was lost, and the webhook listener holds the commit's CI event back and asks Dispatch to read the commit.

A loop of its own answers these requests, because the next pass can start up to 5 minutes later.
It runs in each Dispatch process with the role `worker`, and only while the lane serves.

- It looks at a commit once the commit's newest CI message is 10 seconds old and the intake has applied what arrived before.
  It then lists the runs of each suite there that is short of its newest attempt's runs, where that attempt is not the first.

- Without a lost message, such a commit gets its event less than a minute after the last message of the re-run.

- One process at a time sends these lists, under the lease `ci-held-reads`.
  It keeps the lease until the intake has applied the answers, for at most 5 seconds.

- A process asks for the runs of an attempt once.
  Where the list fails, or a bound leaves no room for it, the next pass that finds it due reads the suite, 2 minutes after the event that proved it short at the earliest.

The loop sends at most 40 requests in any 5 minutes (`cievents.HeldReadsPerFiveMinutes`) and 300 in any 65 (`cievents.HeldReadsPerPassWindow`), for all installations together.
Before its first request it writes the most that its lists may send to `ci_repair_passes`, and sends nothing where that write fails.
A list goes only while GitHub's limit and the stream of the answers have the room that a pass needs for an owed object ([How it reads](#how-it-reads), [How full the stream of the answers may get](#how-full-the-stream-of-the-answers-may-get)).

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
The repair asks for the named context with GraphQL.
The answer contains the current status's creation time and lacks its numeric status ID, and GitHub documents no order of a context's statuses within one second.
GitHub creates no status of a second once that second is over, so an answer whose read began at least 30 minutes after the second it names holds the last status of that second, and an answer from an earlier read may not.
A late answer settles every receipt of its second within the read's copy boundary, and it replaces a stored status of that second that differs, whatever id the stored one has.
No delivery of that second then replaces what the late answer stored or confirmed, since it can only be of the same status or an earlier one; a later read that names ids, as a backfill's does, still can.
An early answer settles the receipts of earlier seconds alone, replaces no stored status of its own second, and confirms the stored status only where its read began at or after the context's last message and it gives the same state, description and target.
So the repair reads the context of a status receipt no earlier than 30 minutes after the `created_at` that the receipt names, or after the receipt's own storing where it names none.
It reads at once where the record holds a status of that context from a later second than the receipt's, since the answer then names a later second too.
Until its read the receipt stays owed, and the place of its loss range stays before it.
A body-omitted marker dropped its status's time and id, so GitHub's answer can name the stored status while it does not show the marker's newer one yet.
So an id-less answer of the stored status's second clears a marker only where its read began at least 30 minutes after the marker was stored.
A read that names the stored status by its id as the context's newest, a newer status, or a later delivery clears it at once, and until then the stored status is not served.
No read or delivery of a status older than the stored one clears a marker.
A read the pass's request budget refuses before it is sent gives its claim back and counts as no read.
A read claims every receipt of its context within its copy boundary that is due.
An answer that names the context keeps those claims, including when it leaves a receipt unsettled, so none of them triggers another read.
After an answer without the context, or a server error, they lapse after 30 minutes, and the context is read again.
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

Each delivery reconcile pass reads each App installation's missed objects apart, one read at a time for each installation, and installations run side by side.
Five numbers bound what it sends GitHub for one installation:

- **100 requests in a pass** (`cievents.CIRepairReadsPerPass`), REST and GraphQL together, with token mints, redirects and the lookups of which installation covers a repository.
  `GET /rate_limit` draws on neither limit and does not count, but the token mint that it can need does.
  A lookup counts before it goes, and for every installation, because its answer can name any of them.

- **40 of them at most for the objects that the record proves owed** (`cievents.NeedReadsPerPass`), and at most 10 of those by GraphQL (`cievents.NeedGraphQLReadsPerPass`).
  The 40 hold only while a lost object is owed that the pass can read; with nothing lost they may take the whole pass.
  At most 8 of the GraphQL queries ask about silent commits (`cievents.QuestionsPerPass`), and only where no other owed object can go by GraphQL.
  Objects that were never read go before those that were, the earliest due first.
  A list of a suite's runs that takes several requests starts only where the pass and GitHub's limit have room for all of them; until then the objects after it go.

- **55% of each limit** (`cievents.CIRepairUsedCeiling`), REST core and GraphQL each on its own.
  A request goes out only while the highest used count that GitHub named in the last 5 minutes, with the repair's own requests that are not yet in it, is under 55% of the limit that it draws on.

- **17 passes in 65 minutes** (`cievents.CIRepairPassesPerHour`) that send a request.
  A pass writes its start to the table `ci_repair_passes` once, right before its first request, and deletes the rows that are 65 minutes old.
  The requests of the loop for re-runs count too, each hundred that they begin as one pass ([Re-runs of only the failed jobs](#re-runs-of-only-the-failed-jobs)).
  Where 17 rows are left, it sends nothing, leaves every object and receipt owed, and logs that.
  Where the write fails, it sends nothing either.

- **6 MB of answers in a pass for lost objects** (`cievents.CIRepairAnswerBytesPerPass`) **and 4 MB for the objects that the record proves owed** (`cievents.CIRepairNeedAnswerBytesPerPass`).
  An answer counts once, with its subject, headers and body, as the notification stream counts its message.
  The answer of a lost object counts when the pass stores it in `ci_repair_outbox`, so it counts also while no publish goes through, and not again when a later pass publishes it.
  The other answers count when they are published.
  A kind at its limit sends nothing more in this pass and leaves the rest owed; the other kind goes on.
  The pass asks before a read and not before each of its pages, so the last read can go over the limit: by one page for lost objects, and by all pages of a suite's runs for an owed object.

A pass sends its last request at most 5 minutes after its start, so any 60 minutes hold the requests of at most 17 passes: 17 times `CIRepairReadsPerPass` for one installation, whatever other callers do, and across restarts and lease moves.
65 minutes touch at most 16 periods of the reconcile's lease, so a pass that a deploy cut short, and whose period another process runs again, still sends.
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

### Known limits

- The repair is made for up to 3,900 repositories in one installation.
  Above that, the lookups of uncovered repositories can take more than 40 places of a pass, and from about 9,700 repositories on the App's own list takes the whole hundred in every pass.

- An account whose installation is not known yet sends nothing in a pass in which another installation has already sent its hundred.

- After the App was installed again, the new installation can get one request more than a hundred in a pass.

- After a start, two owner names of one installation can send their first requests less than 100 ms apart.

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
  A pass writes that to its row of `ci_repair_passes` before the first one.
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
A read of one object may send up to 10 requests, where Go's HTTP client stops following redirects, and each of them takes its own place of the hundred.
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
The read stores GitHub's answer in `ci_repair_outbox`, unless GitHub answered with a server error, in the transaction that ends the claim's lease (`claimed_at` becomes `infinity`), and only then publishes it; the row stays until the CI intake has applied or parked the answer.
The claim then stays for as long as the receipt is kept, so an object that GitHub answers with 404, or with more than the client reads, is not read again.
Each pass first deletes the rows whose answer the intake has applied or parked.
Then it publishes the stored answers that no pass published yet, oldest first, until none is left or a quarter of the pass's time is over, which it checks after every 50, under the message ids they were stored with, which the notification stream's 72-hour duplicate window keeps to one copy, and logs `dispatch ci loss recovery: published a stored answer` for each.
A publish that fails ends that turn, and the answers left stay stored for the next pass.
The stream can lose an answer that it confirmed.
Where the intake is 10 minutes (`Waits.W`) past an answer's publish and has not applied it, the pass publishes it once more under the same id, which costs no request to GitHub.
After a second loss the pass deletes the row and gives its claim back, so the object is read again.
An intake that is slow causes neither: the wait counts from what the intake has taken, not from the clock.
A range is not finished while one of its answers is stored.
From 1 GB of stored answers on (`CIRepairOutboxBytes`) a pass reads no lost object, but it still publishes and deletes answers.
So a process that stops after its read's answer is stored, before or after the broker stores it, costs no second GitHub read of the object.
A read whose answer proves neither its boundary nor its object stores nothing and keeps its lease, so its object is read again once the lease lapses.
An answer GitHub gave with a server error (5xx) goes to the broker without the outbox, settles no receipt and keeps its lease, so its object is read again once the lease lapses.
A claim with no lease of its own, one with no time or whose time belongs to another boundary, gets the pass's time and no `answer_after` at the next pass, so it lapses like any other: an older release leaves each claim it takes so, since it writes the boundary alone.
Each pass, before its reads, gives back the claims whose lease is 30 minutes or more old, the longest lapsed first, 100 to a transaction, so their receipts are owed again and their objects read once more.
The claims of a query or a list are written as if their 30 minutes were over, so where the process stops before the answer, the next pass gives them back.
A pass does not look for an answer in the stream: an answer is stored together with the end of its claim, before it is published, so a claim that still has a lease has none there that settles it.
A pass gives claims back for a quarter of the time that it has left at most, its search for them included, and the rest waits for the next pass.
An answer through a boundary settles each receipt of its object at or before that boundary, whatever claim the receipt holds when the CI intake applies it: none, its read's own, or a later read's.
The receipt of a commit status also needs an answer that proves its status ([above](#what-a-covered-range-proves)).
Where the pass does not get the locks of 100 claims within 10 seconds, those claims stay for the next pass.
The release of a lapsed claim moves each range's cursor that has passed a released receipt back to just before the earliest of them, so its object is read again when it is the oldest one owed.
The release takes the object's lock.
A receipt that inherits an object's claim takes the same lock and copies the claim again from the object's other receipts, so a receipt that arrives during the release does not keep the released claim.
A range stays open for late receipts during the coverage window.
The ready ranges go in the order of their stream sequences, the oldest first, and the pass finds out which ones are ready before its first read.
A pass reads objects of at most 8 ranges for each installation (`lossRangesPerPass`), and only a range that it sent a request for counts, so a range with nothing to send hides none behind it.
The objects that a list or a query takes along do not count: they can come from any ready range, and they take no request.
A range ends once it was found 72 hours ago, holds no owed receipt, and no read of it is without an answer.
A range that has ended never starts again, so a pass refuses an answer about the stream of the copies or of the receipts that names no leader, and the next pass asks again.
After the reads the pass counts and reports what each installation still owes, within 30 seconds.

The repository's App authorizes the read.
The repair reads check runs, suites and workflow jobs by object ID and workflow runs by ID and attempt.
It reads commit statuses by repository, commit and context.
A query for commit statuses asks for its own cost (`rateLimit` `cost`), so it is priced in points from its own answer, not from the change in the installation's observed total, which another caller's queries move too.
Duplicate receipts do not repeat a read that may have reached GitHub.
A read the request budget refuses before it is sent is tried again in a later pass.
A read whose answer names the object keeps its claim, also where it leaves the receipt unsettled.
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

A rollback of Dispatch to a release without `ci_repair_outbox` runs the down files of four migrations, in this order, once no process of the newer release serves:

- `20261231034500_ci_status_gap_rules`: the view `ci_repair_needs` and the merge window stop asking the joined rule of a status after a gap, which calls a function that a later file drops.

- `20261230123000_ci_repair_gap_reads`: the view `ci_repair_needs` stops reading the columns that the next file drops.

- `20261230050800_ci_status_gap_proof`: without it, a commit status that the older release stores is held once a gap is recorded.
  With it, the older release judges a status by the time of its last message again, so it can take as passed a status that the newer release held after a gap.
  The merge window still takes no view of the older release while a gap holds a status of the head, until the down file of `20261228151437_ci_lane_gap_cover` has run too.

- `20261230040354_ci_repair_outbox`: it frees each claim that no published answer settles: one whose answer the outbox still holds, and one that still has its lease because its read stored no answer or got a server error.
  It also opens each finished range again that holds such a claim.
  The older release never reads a claimed object again and reads only open ranges, so without this file it would read none of these objects.

What `20261230052500_ci_repair_passes` and `20261230040353_ci_receipt_claim_lease` add can stay, because the older release does not use it.
To take these two back as well, run the down file of `20261230052500` right after that of `20261230123000`, and that of `20261230040353` last.

The down file of migration `20261223055212_ci_stub_rows` serves only a rollback of Dispatch below its [rollback floor](/legion/dispatch/server/processes/), which is not supported.

## Logs and metrics

- `dispatch ci repair: owed objects`: for each installation's account with owed objects due in the pass, how many were `due`, how many it `read`, the `requests` that took, and how many are `left` for a later pass.

- `dispatch ci repair: listed the runs of suites that ran again`: one read of the loop for re-runs, with the `suites` that were short, the `lists` and `requests` that it sent, the `most` requests that it had recorded for them, and how many suites it `left_to_the_pass`.
  These requests count under the caller `ci_repair`.

- `dispatch ci repair: the loop for re-runs cannot look at the commits that the listener asks for; it tries again` (WARNING): the database or NATS did not answer.
  The loop tries again after a minute (`after`), and until then only the passes read these suites.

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

- `dispatch ci repair: end the gaps that the intake is past` (ERROR): the statement that closes those gaps failed.
  They stay open, this pass starts nothing that waits for the end of a gap, and the next one tries again.

- `dispatch ci repair: a read of the owed objects ran out of time, so the pass goes on without it` (WARNING): a statement on the view `ci_repair_needs` or on the gaps reached its limit (`limit_seconds`), and the next pass tries again.
  Where `read` is `gap_ends`, a gap that the intake is past stays open, so this pass reads no status that a gap holds.
  Where it is `comparison`, the pass does not know which commits changed, so it reads no owed object but those that are read for all commits at once.
  Where it is `all_commits`, those are the ones that it leaves out.
  Where it is `group`, it leaves out the 500 commits of that statement, and the next pass reads them after the others.
  Where it is `gap_reads`, the pass reads no status that a gap holds.
  Where it is `silent_waits`, it asks about no silent commit and reads none whole.
  Where it is `gap_commits`, it asks about no commit after a gap but the heads of open pull requests.
  An object that gave up at a commit that the pass could not read keeps its place in the gauge.

- `envoy_dispatch_ci_repair_needs_read_timeouts_total{read}`: how often that line was written, for each `read`.
  While it rises for `comparison` or `group` in every pass, the owed objects of some or all commits are not read, and heads that lack one stay not whole.
  The lost objects are still read and the stored answers are still published.

- `dispatch ci repair: searched the needs`: how many `commits` the pass had to look at and how many are `left` for a later one, with the time of the comparison (`comparison_ms`) and of the looks (`looks_ms`).
  After this release, and after each migration that changes the rules, every commit needs a first look, so `left` starts high and falls from pass to pass.
  What those commits owe is not read before their look.

- `dispatch ci repair: silent commits`: how many commits the pass `judged`, how many it `asked` about in how many `queries`, its `whole_reads` and the `whole_requests` that they took, the commits that the listener asks for (`requests_of_listener`), and the time of the search (`search_ms`) and of the judging (`judging_ms`).
  `held` has the counts of the gauge `dispatch_ci_held_commits`.

- `dispatch ci repair: the search for silent commits ran out of time, so the pass judges none` (WARN): the search may take 90 seconds, the pass does everything else, and the next one goes on from the same place, so no commit is passed over.
  While each pass writes it, no silent commit is judged, asked about or read.

- `dispatch ci repair: a silent commit is still held` (WARN), once for each commit: the repair does no more for it by itself.
  `held_by_record` and `held_by_listener` say who holds it, `held_after_gap` says that it could not be compared with GitHub after a gap, `gaps` names what the record still lacks, `whole_reads` counts the reads of the whole commit, and `refused_status` is GitHub's status where it refused the last one.
  With `refused_status` 404, GitHub does not know the commit, or the App may not read the repository: check the App's installation there.
  With a `runs_ended_at`, compare the commit's checks at GitHub with `gaps`; a new push, or a re-run of the workflow at GitHub, brings new messages.
  Without one, GitHub still called a run running 24 hours after the first question: cancel or re-run it at GitHub.

- `dispatch ci repair: GitHub refused to show an owed object` (WARN): a read got a 403, 404 or 410 that is no rate limit.
  The line names the object, its `need` and the status, once for each new status, so an object that is refused again and again has one line.

- `dispatch ci repair: GitHub gave no whole answer for a commit` and `dispatch ci repair: a question about the suites of commits failed; its halves go next` (WARN): a request about a silent commit failed; the commit stays held and is asked about again.

- `dispatch_ci_held_commits{state}`: the silent commits that the record or the listener holds open.
  `waiting` ones wait for the loss recovery or for a place in a pass, `running` ones have a run that GitHub calls running, `read` ones are read whole, and for `held` ones the repair does nothing more.
  `comparison` counts the heads of open pull requests that permit no merge until they are compared with GitHub after a gap; it falls to 0 by itself.
  Look into `held` where it grows; each such commit has its WARN line.

- `dispatch ci repair: the stream of the answers is too full, so these reads stop for this pass` (WARNING): once in a pass for each stop, with `reads` (`lost` or `owed`), the bytes that the stream holds (`stream_bytes`), its limit (`stream_limit`) and the share in percent (`stop_percent`).
  The gauge `envoy_dispatch_ci_repair_stream_stop` is 1 for each `reads` that the last pass stopped, else 0.
  Its third value of `reads`, `lost_stored`, has the next line.

- `dispatch ci repair: the stored answers take too many bytes, so the pass reads no lost object` (WARN): the answers that the intake has not applied take `answer_bytes` bytes in `ci_repair_outbox`, `limit_bytes` or more.
  Look at the intake: it applies no answers, or too few.

- `dispatch ci repair: the pass cannot ask how full the stream of the answers is, so these reads stop` (ERROR): NATS gave no answer; the gauge is 1 here too.

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage writes the ERROR line of a gap, `dispatch ci intake: messages left the stream before Dispatch read them`, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch writes the line.

- `dispatch ci repair: the reads after a gap started`: a recorded gap can no longer grow and holds a commit status at the head of an open pull request; `heads` counts those heads.
  While the gap can still grow the repair reads nothing for it and writes no line, so only the gap's own ERROR line shows that time.

- `dispatch ci repair: the reads after a gap ended`: no such status is owed a read any more; `heads` counts the heads of open pull requests that the gap still holds, those that are not compared with GitHub among them, and the line is an ERROR where any is left: look at these first.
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

- `dispatch ci loss recovery: record the pass before its first request; it sends none` (ERROR): the write to `ci_repair_passes` failed, so the pass sends nothing and the next one tries again.

- `dispatch ci loss recovery: publish stored answers` (ERROR): the database or NATS failed while the pass published the answers that earlier reads stored, so the rest stays stored for the next pass.

- `dispatch ci loss recovery: release lapsed claims` (ERROR): the pass could not read the claims of reads that did not end, so it gives none back and the next pass tries again.

- `dispatch ci loss recovery: released lapsed claims`: the pass gave back `claims` claims whose reads did not end within 30 minutes, so their receipts are owed again, and `waiting` claims wait for the next pass.

- `dispatch ci loss recovery: lapsed claims stay for the next pass` (WARNING): the write that gives back `claims` claims failed.

- `dispatch ci repair: no recent answer of GitHub names the highest count of this limit; the reads that draw on it wait for the next pass` (WARNING): once in a pass for each limit (`resource`) of an `installation` whose count is unknown.
  No answer named its highest count in the last 5 minutes, or the process keeps none.
  Where a count is kept, `stale_reset`, `stale_used` and `stale_age` give its reset, its used count and its age; where the pass's reading failed, `probe_error` gives its error; `passes_held` counts the passes in a row in which this limit was unknown.
  A full limit writes no such line.

- `dispatch ci loss recovery: published a stored answer`: a pass published an answer that a read stored and did not see the broker store, as after a process that stopped between the two, or one that the stream lost.

- `dispatch ci loss recovery: the stream lost an answer twice, so its object is read again` (WARN): it names the commit (`repo`, `head_sha`) and the object.
  Nothing is to do for one line; where they go on, the stream loses messages.

- `dispatch ci loss recovery: a stored answer does not decode and stays unpublished` (ERROR): a row of `ci_repair_outbox` does not decode, so no pass publishes it, and its claim holds no lease, so no pass reads its object again.
  An operator deletes the row and sets `claimed_at` to `now()` on the receipts whose claim it names (its object, `stream_epoch`, `raw_stream` and `claimed_through`); the first pass 30 minutes later releases the claim and reads the object again.

- `dispatch ci loss recovery: receipts of a repository remain unread`: the App is not installed on a repository, or its installation is suspended, so the pass reads none of its receipts and the cursor moves past them.

- `dispatch ci loss recovery: a request for several objects failed, so each of them goes alone` (WARNING): the query for `objects` commit statuses of `account`, or the list for that many other objects, got no usable answer.
  After a query, the pass sends no other query for several statuses; after a list, the next lists still go out.

- `dispatch ci loss recovery: the pass reads no status alone, as the most passes that may have done so; the rest waits` (WARNING): `passes` passes of the last `minutes` minutes read statuses of the `installation` one by one, so the ones that this pass has left stay owed.

- `dispatch ci loss recovery: record that the pass reads statuses one by one; it reads none so` (ERROR): the write to `ci_repair_passes` failed, so the statuses stay owed.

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
  Owed objects use the needs `1` to `8`, `10` and `12` of `ci_repair_needs`, receipt recovery uses need `11`, and the read of a whole commit uses `whole`.
  All send the `envoy-dispatch-ci-repair` user agent.
  The first two count under the caller `ci_repair`, the read of a whole commit under `ci_repair_whole`, and the questions about silent commits under `ci_repair_question`.
