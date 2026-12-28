---
title: CI repair
---

Dispatch repairs CI copies that the broker no longer retains.
It uses a retained receipt to name each missed GitHub object, and publishes GitHub's answer on the CI lane for the intake to apply.

## What proves a loss

Before advancing its committed checkpoint, the intake compares the next sequence with the notification stream's first retained sequence.
A lower checkpoint proves a lost prefix only in the same stream incarnation.
The stream also holds non-CI messages, so a lost sequence does not on its own name a CI object.

For a lost prefix, the intake stores a durable cursor before it advances its checkpoint.
Recovery waits for the receipt intake to catch up to the retained boundary.
An unrelated-only prefix makes no GitHub call.

An unapplied receipt in the current stream can also prove loss inside the retained range:
the stream leader must report the receipt's exact raw sequence missing.
A retained copy, an unanswered lookup, or a gap in numbering alone does not authorize a read.
A stream identity change or insufficient receipt coverage leaves the record unknown; older receipts cannot authorize recovery in a replacement stream.

Elapsed time alone does not record a known loss or authorize a GitHub request.

## How it reads

Each delivery reconcile pass reads each App installation's missed objects apart, under an allowance of that installation's own, so one installation's budget never pays for another's reads.
The allowance is the GitHub requests the pass may send for the installation, token mints, redirects and the lookups of which installation covers a repository included.
The scan mints a repository's token, when it must, before its first read, and reserves 11 requests from the allowance for each read it plans, more than the GitHub client's redirect limit lets one read send, so a later lookup or read cannot spend them and a read finishes however GitHub redirects it; the read gives back what it leaves.
When fewer than 11 are left, the scan waits for the reads in flight to give back theirs, and reserves all that is left for one read once none is in flight, as the old one-at-a-time loop spent its last requests.
A redirect's follow-up that the allowance refuses leaves the read's object unrequested, so the read counts as not sent.
A receipt the scan finds covered by another receipt's claim is marked checked only when the pass is not reading that object itself; one covered by a claim this pass may still release waits for the range's next round.
The allowance comes from the installation's REST core window, which every read but a commit status's draws on, as the newest GitHub answers the process saw name it: 60% of the limit (`X-RateLimit-Limit`) rounded down, less the most it has seen used in the window (`X-RateLimit-Used`; GitHub reports `X-RateLimit-Remaining` as the limit less that count), less what the other callers will spend before the reset (`X-RateLimit-Reset`) at the pace they spent the window so far, spread over the passes left until the reset at one pass every 5 minutes.
A window with no used count counts as not seen.
It is at most 1,000 requests a pass, and at least 100 where the window leaves 100 or more under the 60% ceiling: where it leaves fewer, the allowance is what it leaves, and 0 where the window is at or past the ceiling.
An installation whose window Dispatch has not seen, or whose window has passed its reset, gets 100.
Reserving the other callers' pace leaves the room under the ceiling to them at the reset under a steady load whenever the allowance is above the floor; the remaining room alone would let the last passes before the reset spend it.
The ceiling is 60% so that each installation's busiest hour stays under 70% of its limit: the 10 points between are for the requests of other callers that the repair cannot see when it checks, those of other processes and those GitHub has not answered yet.
The reconcile waits 5 minutes after a pass ends, so passes are further apart than 5 minutes and the allowance spends less of the window than it could.

The allowance is set once a pass, but each request checks the budget again in its turn, just before it goes out.
It checks the recorded rate-limit holds, so a hold another process recorded while the request waited refuses it, and then the window of the budget the request draws on: the REST core window, or the GraphQL window for a commit status, which the repair reads with one GraphQL query.
That query asks for its own cost (`rateLimit` `cost`), so its receipt is priced in points from its own answer, not from the change in the installation's observed total, which another caller's queries move too.
A request whose counter window no GitHub answer named in the last minute (`cievents.CIRepairQuotaFresh`) first has the pass ask GitHub that installation's REST core and GraphQL counts (`GET /rate_limit` with the installation's token), at most once a pass for each installation, whichever of its owner groups asks first, and goes out under the higher of the two counts, GitHub's reading and the window, whatever reset each names.
GitHub charges that reading to neither primary count, but it can count against GitHub's secondary limits: the reconcile waits 5 minutes after a pass ends, so the process that holds the delivery reconcile's lease asks it at most 12 times an hour for each installation, and not at all while the installation's own answers name its windows.
An answer whose reset conflicts with the window's, more than five minutes from it, is not taken into the window, but until that answer's own reset the window names the higher of its own count and that answer's, so a conflict never leaves the check with a lower count than GitHub named for that time.
Where that reading fails, or the pass still knows no open window of the counter the request draws on, the pass sends nothing more for the installation and its receipts stay owed for the next pass.
It counts the repair's requests that GitHub has not answered yet, for the installation whose token signs the request and the counter it draws on, across every owner group of the pass whose repositories that installation signs, before it reads that installation's window, from the newest GitHub answer any caller in the process got, whose `X-RateLimit-Used` counts every caller of the installation, and sends nothing more for the installation in the pass once the window's used count and those requests reach the ceiling: another caller's burst, or headers newer than the pass's, stop it there.
The used count it compares is the highest the step's ledger holds for the window, which another owner group of the installation may have read after this request read its own.
It checks the recorded holds once more after it has read the window and GitHub's count, just before the request goes out, so a hold recorded while it read them refuses the request.
The check and the count of the request it admits are one step, so two owner groups of one installation never both admit the request that reaches the ceiling.
A request counts as paid once the process has read a rise in that window to cover it.
The rise one answer reports pays for one request: the first request it could cover takes it, and another request whose answer reports the same count stays counted.
A request that went out and failed, or whose answer gave no such rise, as for one with no or partial rate headers, stays counted, in this pass and the next ones the same process runs, until GitHub answers for a window after the reset, which that request cannot have spent; a process that takes over the delivery reconcile's lease does not know them.
Each pass first forgets the windows whose reset has passed, with no request of the repair in flight, that the repair has neither sent for nor read in an hour, as those of an installation GitHub replaced: every request such a window counts went out before any window still open began.
A request whose answer has come in leaves the count of those not answered yet only once the ledger holds its charge, so a check that runs between the two counts it at least once, never not at all; counting it twice for that moment can stop the pass one request early.
Requests of other callers that GitHub has not answered yet are not in the window, so a burst of theirs still in flight can take the window past the ceiling, into the 10 points left for them.
A read GitHub refuses with a rate limit stops the installation's reads for the pass and releases its claim, so its receipt stays owed.
The client records the wait the refusal names, its `Retry-After`, or with no request left the time to its `X-RateLimit-Reset`, as a hold of the installation, which each later request checks before it goes, so no later pass sends that installation's requests before then.
A status query GitHub answers with its data while asking for a wait before the next query, as it answers the query that spends the last point, is read, and the wait holds the next query.

A pass scans each installation's candidate receipt rows apart, in receipt order.
It scans at most 4 rows for each request of the installation's allowance over the whole pass, and no page larger than 4 rows for each request its budget has left when it fetches the page, waiting for reads in flight to give back what they leave when none is left; until the pass has named the installation the allowance counts as 100.
The legacy scan inside the retained range takes at most half of them.
A read's claim covers the object's later receipts, but receipts of one object that the scan meets before the read stay in its rows: GitHub sends up to three deliveries of one workflow job or run attempt (queued, in progress, completed) and two of a check run, and a commit status can have many more.
Four rows a request is a ceiling on the scan, not a number of receipts each read needs: where one object's receipts or receipts the pass cannot read fill the rows, the pass reads fewer objects than its allowance allows.
A lookup or token mint that the deadline, the budget, the ceiling or a rate limit refuses holds the cursor at the receipt that needed it, and the last two stop the installation's reads for the pass.
The pass takes its allowance from the installation of the first repository its receipts name, and applies it before it mints that repository's token, so a repository whose installation is already at the ceiling costs its lookup and no token.
A later repository that names another installation, as after a reinstall, ends the account's scan for the pass at its receipt: the reads already planned go out, and the next pass names that installation first.
A repository the App is not installed on does not set the allowance and costs it one lookup a pass and no reads.
A lookup that fails another way costs one request a pass and leaves the repository's receipts unread until the range comes round again, as any receipt whose read failed.
It scans, names and reads each installation's receipts on its own, every installation at once, and reads each installation's objects on 6 workers of its own that start each read as soon as the scan plans it, so one installation's slow lookup does not hold up another's reads, nor its own reads already planned.
An installation's first 6 requests go at once, and each later one, token mints, lookups and redirects' follow-ups included, goes at least 100 ms after the one before, counted from when the one before passed its check of the holds: at most 600 a minute.
At most 6 object reads of an installation are in flight at once, and the scan's lookup or token mint for a later repository can go beside them, so at most 7 requests.
GitHub documents its secondary limits as no more than 100 concurrent requests across REST and GraphQL, no more than 900 points a minute for REST API endpoints, where a read is 1 point, and 2,000 for the GraphQL endpoint, and no more than 90 seconds of CPU time per 60 seconds, which it says to estimate from total response time: 600 reads a minute stay under that last limit while GitHub answers them in under 150 ms on average.
A request whose turn would pass the repair's deadline, one pass interval after it starts, is not sent.
At 1,000 reads a pass, an installation's reads take about 100 seconds of the 5-minute pass.
The durable cursor resumes unfinished work at the earliest receipt any installation left: the first whose read the pass did not start, or whose read its budget, its deadline, the ceiling or a rate limit refused, stops it.
A receipt whose read failed any other way counts as processed, as before, and waits until the range comes round again.
A read whose object request never went out, its first request refused or a redirect's follow-up refused, releases its claim, so its receipt stays owed, and so does a read GitHub refused with a rate limit; a read whose object request may have reached GitHub otherwise keeps its claim, as before.
A claim records when its write ran (`claimed_at`, the database's `clock_timestamp()`, so a claim that waited on the object's lock starts its lease when it took the lock) and the boundary of the claim that time belongs to (`lease_through`).
A receipt that inherits a claim takes its boundary, its time and `lease_through` together from one receipt of the object, the one with the greatest boundary, so a claim's boundary never meets another claim's time.
The read stores GitHub's answer in `ci_repair_outbox`, in the transaction that ends the claim's lease (`claimed_at` becomes `infinity`), and only then publishes it.
Once the broker has stored the answer, the row is marked published and its answer cleared.
The claim stays for as long as the receipt is kept, so an object GitHub answers with 404 is not read again.
An answer GitHub gave with a server error (5xx) is stored and published too, but its claim keeps its lease: it settles no receipt, and the search for a lapsed claim's answer below does not count it, so its object is read again once the lease lapses.
A read whose answer proves neither its boundary nor its object stores nothing and keeps its lease, so its object is read again once the lease lapses.
Each pass reads the notification stream's current incarnation before it publishes, and each answer the pass stores records it.
The pass publishes the answers the outbox still holds unpublished, at most 1,000, under the message ids they were stored with, which the notification stream's 72-hour duplicate window keeps to one copy, and logs `dispatch ci loss recovery: published a stored answer` for each.
So a process that stops after its read's answer is stored, before or after the broker stores it, costs no second GitHub read of the object.
Where a stored answer's publish fails, as when the broker refuses its subject, the subject's stored answers wait 5 minutes before a pass tries them again, twice as long after each further failure and at most an hour.
The pass takes the answers whose publish failed fewest times first, tries no other answer of a subject whose publish failed, and goes on to the next subject's.
After 3 subjects fail in a row, as when the broker refuses every publish, the pass publishes no more stored answers and leaves the rest to the next pass.
A publish that lost the NATS connection ends the publishes, and the answers wait for the next pass.
A stored answer that does not decode is set aside: no pass selects it again, and its claim gets back a lease of its own from when the answer was stored.
The pass publishes no stored answer that the broker may have stored and forgotten: one stored 71 hours or more before, the 72-hour duplicate window less an hour's margin for the time a publish takes and a drift between the database's and the broker's clocks, or one stored by a pass of an earlier notification stream incarnation.
It deletes such a row and gives its claim back a lease of its own from when the answer was stored, so the pass that finds the lease lapsed keeps the claim where the stream holds the answer and otherwise releases it and reads the object again.
It publishes no stored answer of another copy stream incarnation than the current one, whose boundary names a sequence the CI intake no longer settles: it deletes the row and releases its claim.
A claim with no lease of its own, one with no time or whose time belongs to another boundary, gets the pass's time at the next pass, so it lapses like any other: an older release leaves each claim it takes so, since it writes the boundary alone.
Each pass, before its reads, looks for the answer of each claim whose lease is 30 minutes or more old and not yet answered, the longest lapsed first, on the notification stream: a receipt repair answer of the object's kind, repository, head, ID, context and attempt with the claim's boundary and epoch.
Where the stream holds it, the claim's lease ends and the claim stays, as when the process stopped after the broker stored the answer and before the lease ended, so the object is not read again and the stored answer settles the receipt once the CI intake applies it.
Where it holds none, as when the process stopped after the claim committed or the answer was lost, the pass releases the claim under the object's lock, so its receipts are owed again and its object read once more.
The search reads the repository's repair subject from the first message stored 5 minutes before the claim's time, since the answer is stored after its claim, to the last message the subject held when the search began.
It reads at most 1,000 of those messages for a claim in a pass, for at most 10 seconds, and the next pass of the same process goes on from where it stopped; a process that takes over the delivery reconcile's lease starts each search again.
The pass starts no search after the first quarter of its time, so the searches leave the rest of the pass to its reads.
An answer through a boundary settles each receipt of its object at or before that boundary, whatever claim the receipt holds when the CI intake applies it: none, its read's own, or a later read's.
A claim whose search is not over, or fails, or whose lock the pass does not take within 10 seconds, stays for the next pass.
The release of a lapsed claim moves each range's cursor that has passed a released receipt back to just before the earliest of them, and gives that range the first turn, so the pass that releases the claim reads its object again.
The release takes the object's lock.
A receipt that inherits an object's claim takes the same lock and copies the claim again from the object's other receipts, so a receipt that arrives during the release does not keep the released claim.
It stays open for late receipts during the coverage window.
Before it publishes, each pass also looks for the answers of claims whose lease ended and whose receipts the answer has not settled.
A stored row whose message the CI intake applied or parked is marked checked, and its claim stays.
For a published row whose message the intake has not taken, the pass looks for the answer on the notification stream 30 minutes after the publish, and every 30 minutes after that while the stream holds it.
A claim at `infinity` with a lease of its own, of an uncovered receipt, with no row but a set-aside one, as when its stored row was lost, or as the lease the pass ends on finding a lapsed claim's answer leaves it, has its answer looked for on the stream too, and where the stream holds it, the pass records a published row for the claim.
A pass makes at most 100 such looks, at most half of them for published rows.
Each look reads the repair subject as the search for a lapsed claim's answer does, from 5 minutes before the row was stored, or from the subject's first message for a claim with no row, whose read's time is not recorded.
It reads at most 1,000 messages in a pass, for at most 10 seconds, the next pass of the same process goes on from where it stopped, and the pass starts no look after the first quarter of its time.
Where the stream does not hold the answer, the pass releases the claim under the object's lock, moves the range cursors back as the release of a lapsed claim does, and logs `dispatch ci loss recovery: released an answered claim whose answer is lost`, so its receipt is owed again and its object read once more.
So a claim whose answer is lost holds its receipt until the first pass that finds it with no row, or, after the broker loses a published answer the intake has not taken, until the first look after the loss, at most 30 minutes later while no more looks are due than a pass makes.
A claim with no row whose answer the intake applied without settling the receipt, as an answer of 404 does, is read once more after the stream loses the answer: no record names that answer's message.
A pass deletes a published or checked row once its claim no longer stands at `infinity` short of its answer, as once the answer settles the receipt.
The pass runs under the delivery-reconcile lease, so none of its NATS calls waits for a connection that is down: each fails at once.
The pass's looks and reads end at the first that lost the connection, and a read's lost connection fails the pass; a later pass publishes the answer such a read stored without reading the object again.
To roll back past the release that added `ci_repair_outbox`, first stop every process of that release, then run the migration's down file (`20261228075538_ci_repair_outbox.down.sql`).
The down file takes the table's lock, so it sees each answer still being stored, gives the claim of each row that is not checked back a lease of its own from when the answer was stored, and drops the table, so the release before reads the object again once the lease lapses where the stream holds no answer.
A range the pass reaches while some installation has no allowance left keeps its turn, so the next pass, which takes ranges in the order they were last scanned, reaches it first.
A pass scans at most 8 ranges that move, and a range whose cursor it could not move, as one whose installations all have no allowance left or have stopped, does not count among them, so a later range of another installation still gets its turn.
After the reads the pass counts and reports what each installation still owes, within 10 seconds.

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

- `dispatch ci loss recovery: owed`: after each pass, one line for each installation that unread receipts in a proven range still name: the installation and its account, the distinct objects owed, the pass's allowance, the reads it sent, the spacing of passes, the seconds the owed objects take to read at that allowance (one spacing for each allowance's worth; at an allowance of 0, from the window's reset at 100 a pass), and the window the allowance came from.
  The spacing is the longer of the time between this process's last two passes and the pass interval plus the pass's own time.
  A receipt stays owed until a read claims it or another receipt's claim covers it, and is owed again once a claim whose read did not end is released.

- `dispatch ci loss recovery: released a lapsed claim`: a claim whose read did not end within 30 minutes was released, so its receipt is owed again.

- `dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass`: the search for a lapsed claim's answer reached its 1,000 messages or its 10 seconds in the pass before it found the answer or the end of the subject.

- `dispatch ci loss recovery: lapsed claims wait for the next pass`: the pass reached the end of the first quarter of its time with `claims` lapsed claims not yet looked for.

- `dispatch ci loss recovery: published a stored answer`: a pass published an answer that a read stored and did not see the broker store, as after a process that stopped between the two.

- `dispatch ci loss recovery: a stored answer's publish failed, and its subject's answers wait` (WARN): the publish of a stored answer failed.
  The line names the subject, how many of its stored answers wait, and the error.

- `dispatch ci loss recovery: stored answers wait for the next pass` (WARN): the publishes of 3 subjects in a row failed, so the pass published no more stored answers.

- `dispatch ci loss recovery: a stored answer does not decode and is set aside` (ERROR): a row of `ci_repair_outbox` does not decode, so no pass publishes or selects it again.
  Its claim has a lease again, so the first pass 30 minutes after the answer was stored releases the claim and reads the object again, unless the stream holds the answer.
  The row stays, with `state` `set_aside`, for an operator to read and delete.

- `dispatch ci loss recovery: a stored answer is dropped` (WARN): a stored answer was deleted unpublished, for the `reason` the line names.
  For an answer older than the replay window or of another notification stream incarnation, the broker may have forgotten its message id, and its claim has a lease again; for one of another copy stream incarnation, its claim was released.

- `dispatch ci loss recovery: released an answered claim whose answer is lost` (WARN): a claim whose lease ended had its answer neither stored to publish, taken by the CI intake, nor on the notification stream, so it was released and its receipt is owed again.

- `dispatch ci loss recovery: an answered claim's answer is looked for again in the next pass`: the look for the answer of a claim whose lease ended reached its 1,000 messages or its 10 seconds in the pass before it found the answer or the end of the subject.

- `dispatch ci loss recovery: answered claims wait for the next pass`: the pass reached the end of the first quarter of its time with `claims` answered claims not yet looked for.

- `dispatch ci loss recovery: an answered claim stays until its answer can be looked for` (WARN): the look for the answer of a claim whose lease ended failed, and the claim stays for the next pass.

- `dispatch ci loss recovery: receipts of a repository remain unread`: the App is not installed on a repository, or its installation is suspended, so the pass reads none of its receipts and the cursor moves past them.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer, or the lookup of its repository's installation failed.

- `envoy_dispatch_ci_repair_owed_objects{account, installation}` and `envoy_dispatch_ci_repair_drain_seconds_estimate{account, installation}`: the owed objects and seconds of the line above, from the process's last pass.
  An installation owed nothing has no series, an installation the pass has not named has an empty `installation` label, and a process whose last pass began two pass intervals ago reports none.
  While the delivery reconcile's lease moves between processes, two processes can report; the newest pass is the one to read.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake.
  Receipt recovery uses need `11` and the `envoy-dispatch-ci-repair` user agent.
