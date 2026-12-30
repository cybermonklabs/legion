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
  At a head that has been quiet for 10 minutes, which can also be a merge group's or the default branch's, one open object is read in each pass.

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
  These reads wait while the gap can still grow and until the receipts of its range are matched.
  A status whose own receipt nothing has answered is left to the recovery.
  Their 24 hours count from the first pass that finds such a status after the gap.
  A status at a merge group's head is not read: only a newer status of its context ends that hold.

The read waits 2 minutes after the event that proves the object owed, as the object's own delivery can still arrive, and none for an unresolved run, a marker or a recorded gap.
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


## How it reads

Each delivery reconcile pass reads each App installation's missed objects apart, one read at a time for each installation, and installations run side by side.
Four numbers bound what it sends GitHub for one installation:

- **`cievents.CIRepairReadsPerPass` requests in a pass**, REST and GraphQL together, with token mints, redirects and the lookups of which installation covers a repository.
  `GET /rate_limit` draws on neither limit and does not count.

- **40 of them at most for the objects that the record proves owed** (`cievents.NeedReadsPerPass`), and at most 10 of those by GraphQL (`cievents.NeedGraphQLReadsPerPass`).
  They go first, so a long recovery cannot starve them, and the lost copies get every request that they leave.
  Objects that were never read go before those that were, the earliest due first.
  A list of a suite's runs that takes several requests starts only where the pass and GitHub's limit have room for all of them; until then the objects after it go.

- **60% of each limit** (`cievents.CIRepairUsedCeiling`), REST core and GraphQL each on its own.
  A request goes out only while the used count that GitHub named and the repair's own requests that are not yet in it are under 60% of the limit that it draws on.

- **17 passes in 65 minutes** (`cievents.CIRepairPassesPerHour`) that send a request.
  A pass writes its start to the table `ci_repair_passes` once, right before its first request, and deletes the rows that are 65 minutes old.
  Where 17 rows are left, it sends nothing, leaves every object and receipt owed, and logs that.
  Where the write fails, it sends nothing either.

A pass sends its last request at most 5 minutes after its start, so any 60 minutes hold the requests of at most 17 passes: 17 times `CIRepairReadsPerPass` for one installation, whatever other callers do, and across restarts and lease moves.
65 minutes touch at most 16 periods of the reconcile's lease, so a pass that a deploy cut short, and whose period another process runs again, still sends.
Each installation has a budget of its own, so none pays for another's reads.

A full limit stops only the reads that draw on it.
A commit status is read with a GraphQL query, and every other object with REST.
At 60% of GraphQL the pass reads no more statuses and goes on with the REST objects, and at 60% of REST it goes on with the statuses.
The pass leaves the receipts of a full limit out, and does not count them against the rows it may scan.
The range's cursor stays before the first of them, so once the limit has room they are read first, and none waits for the range to start again.
A range that holds only such receipts is not finished, however old it is.

### Lost commit statuses

A pass asks GitHub for the lost commit statuses of an installation 20 to a GraphQL query, over all of its repositories.
A query leaves when it has 20 statuses, or when the pass finds no more for it: it holds the statuses of one lost range only.
It goes out once no other read of the installation is on its way, and GitHub prices it at 1 point.
Each status keeps its own receipt, claim and answer, as if it had been read alone.

- A pass sends at most 13 such queries for an installation (`statusQueriesPerPass`).
  Statuses past those go alone, one query for each.

- Where such a query fails, each of its statuses goes alone, and so does every later status of the pass.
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
| Jobs of a run that was started again, or whose attempts nobody knows | the jobs of that run, of every attempt | 30 |

A page takes one request of the pass, and the objects that it answers take none.
Each object keeps its own receipt, claim and answer, and the answer is the one of its single read.

- A list goes out only where it shows two owed objects or more.
  One lost object is read alone.

- The page is the one that shows the oldest owed object.
  The pass finds it among the ids that the record and the receipts hold for the commit.
  Where the page leaves out two objects or more and the list goes on, the pass asks for the next page.

- An object that the list does not show is read alone.
  So are the attempts of a run that was started again, because a list shows only the newest one, and the suites past the newest 1,000 of a commit.

- The runs of a commit go first, because the list of check runs does not say which attempt a job belongs to.
  It answers a job only where its run has one attempt.

- Where a list fails, each of its objects goes alone while the pass has requests, and the rest gives its claims back and stays owed.
  The next list still goes out.

The scan mints a repository's token, when it must, before its first read, and reserves 11 of the pass's requests for each read of one object that it plans, more than the GitHub client's redirect limit lets one read send, so a later lookup or read cannot spend them; the read gives back what it leaves.
The reservation holds requests, not turns: each request of the read, a redirect's follow-up included, still waits its turn and passes its own checks, so the pass's deadline, the check against the ceiling just before it goes out, or a recorded rate-limit hold can refuse a follow-up.
When fewer than 11 are left, the scan waits for the reads in flight to give back theirs, and reserves all that is left for one read once none is in flight.
A query for several statuses takes one of the pass's requests, from the moment that its first status is found, and a page of a list takes one.
A redirect's follow-up that is refused leaves the read's object unrequested, so the read counts as not sent.
A receipt the scan finds covered by another receipt's claim is marked checked only when the pass is not reading that object itself; one covered by a claim this pass may still release waits for the range's next round.
The ceiling is 60% so that each installation's busiest hour stays under 70% of its limit: the 10 points between are for the requests of other callers that the repair cannot see when it checks, those of other processes and those GitHub has not answered yet.
The reconcile waits between 4 minutes 30 seconds and 5 minutes after a pass ends, its 5-minute interval less a random part of a tenth of it (`duty.JitteredWithin`), so passes start more than 4 minutes 30 seconds apart.

Each request checks the budget in its turn, just before it goes out.
It checks the recorded rate-limit holds, so a hold another process recorded while the request waited refuses it, and then the count of the counter the request draws on: the REST core counter, or the GraphQL counter for a commit status, which the repair reads with one GraphQL query.
The count the check compares for a counter is the highest that the process keeps for it: each GitHub answer that names a used count above 0 (`X-RateLimit-Used`) keeps that count at the answer's own reset (`X-RateLimit-Reset`), to the second, until that reset passes, and each reset keeps the highest count named for it and the last time an answer named that count.
That count's age runs from the last time an answer named it, not from the newest answer of the counter.
An answer whose reset conflicts with the window's, more than five minutes from it, is not taken into the window, but its count is kept at its own reset as any other, and the check takes the highest count kept, so a conflict never leaves the check with a lower count than GitHub named for a reset that has not passed.
Where no GitHub answer named that count in the last minute (`cievents.CIRepairQuotaFresh`), or the counter has no count kept, the pass asks GitHub that installation's REST core and GraphQL counts (`GET /rate_limit` with the installation's token) before its first read of that limit, one reading a pass for each installation, whichever of its owner groups asks first.
A reading that fails is tried again every 10 seconds (`cievents.CIRepairCountRetryPace`) for a minute (`cievents.CIRepairCountRetryFor`), so one failed answer does not cost the pass.
A count that grows older than a minute later in the pass has no reading left to refresh it, and stops the installation's reads.
The process keeps the reading's counts as it keeps an answer's, a count of 0 included, so the request goes out under the highest count, GitHub's reading or an answer's, whatever reset each names.
A reading that answers at once sends one `GET /rate_limit`, and one that never answers sends at most 7.
A cold credential can also require a grant lookup and a token mint.
Redirects can add HTTP requests.
The quota endpoint is exempt from primary limits and can count against secondary limits.
Where every try fails, or after the reading the counter still has no count kept or its count is still one no GitHub answer named in the last minute, as when GitHub keeps two counters for the installation and the reading names the lower one, the pass sends nothing more for the installation and its receipts stay owed for the next pass.
In each of these cases the pass logs the stop, with the stale count's reset, used count and age where a count is kept, the reading's error where the reading failed, and how many passes in a row have stopped the installation so.
After a stale count, the installation's reads wait until a check finds that count named in the last minute again, or the count's reset passes, at most an hour later.
In one step under one lock, the check takes that count and adds the repair's charges for the installation whose token signs the request and the counter it draws on, across every owner group whose repositories that installation signs: its requests admitted and not yet ended, and those that GitHub may have charged but whose answer showed no rise of its own.
The counts come from every GitHub answer any caller in the process got, whose `X-RateLimit-Used` counts every caller of the installation, and the pass sends nothing more that draws on that limit once the count and those charges reach the ceiling: another caller's burst, or headers newer than the pass's, stop it there.
Where the request waited for the pass's reading of GitHub's count, it checks the recorded holds once more after the reading, just before it is admitted, so a hold recorded while the reading ran refuses the request.
The check and the charge of the request it admits are one step, so two owner groups of one installation never both admit the request that reaches the ceiling.
A request's charge is paid once its own answer shows a rise: a used count above the highest the process kept for that answer's reset before the answer came.
An answer pays for its own request alone, so of two requests whose answers report one count, the second's answer shows no rise and its request stays charged.
A request that may have reached GitHub and whose answer showed no rise of its own, as one answered with a 304, with a 404 and no rate headers, or with no or partial rate headers, or one whose answer was lost, stays charged, in this pass and the next ones the same process runs, until an hour after its attempt ended.
GitHub can keep two counters for one installation, each with its own count and reset, and a lost answer can leave the charge on one whose reset the process has not seen, but every counter the request could have spent resets within that hour.
A request refused before it was written gives its charge back.
The charges are the process's own: a restart, or a process that takes over the delivery reconcile's lease, does not know the requests admitted and not yet ended or those still charged, and the margin the 60% ceiling leaves covers them.
The process forgets each count once its reset passes, and each charge once its answer pays it, it is given back, or its hour has passed, those of an installation GitHub replaced included.
The process records an answer's count and settles its request's charge in one step under the same lock, so a check counts the request once, in the count or as a charge, never twice and never not at all.
Requests of other callers that GitHub has not answered yet are not in the window, so a burst of theirs still in flight can take the window past the ceiling, into the 10 points left for them.
A read GitHub refuses with a rate limit stops the installation's reads for the pass and releases its claim, so its receipt stays owed.
The client records the wait the refusal names, its `Retry-After`, or with no request left the time to its `X-RateLimit-Reset`, as a hold of the installation, which each later request checks before it goes, so no later pass sends that installation's requests before then.

A pass scans each installation's candidate receipt rows apart, in receipt order.
It scans at most 4 rows of an installation for each of its `CIRepairReadsPerPass` requests over the whole pass, and no page larger than 4 rows for each request its budget has left when it fetches the page, waiting for reads in flight to give back what they leave when none is left.
A read's claim covers the object's later receipts, but receipts of one object that the scan meets before the read stay in its rows: GitHub sends up to three deliveries of one workflow job or run attempt (queued, in progress, completed) and two of a check run, and a commit status can have many more.
Four rows a request is a ceiling on the scan, not a number of receipts each read needs: where one object's receipts or receipts the pass cannot read fill the rows, the pass reads fewer objects than it may send requests.
The receipts of the objects that a query or a list asks for together do not count, because one request answers them all.
The legacy scan inside the retained range runs before the scan of the proven prefixes, under a bound of its own: at most 128 rows for each account in a pass, and at most `CIRepairReadsPerPass` reads, both halved while a proven prefix waits.
Its rows do not count against those of the proven prefixes.
Before it reads any object, it asks the broker for each candidate's copy at its exact sequence, and reads only an object whose copy it proved absent.
Each account's scan stops at the first copy it can prove neither present nor absent, and the cursor stays before that receipt.
A lookup or token mint that the deadline, the budget or a rate limit refuses holds the cursor at the receipt that needed it, and the last stops the installation's reads for the pass.
The pass checks the ceiling before it mints a repository's token, so a repository whose installation is known to be at the ceiling costs its lookup and no token.
A later repository that names another installation, as after a reinstall, ends the account's scan for the pass at its receipt: the reads already planned go out, and the next pass names that installation first.
A repository the App is not installed on costs one lookup a pass and no reads.
A lookup that fails another way costs one request a pass and leaves the repository's receipts unread until the range comes round again, as any receipt whose read failed.
It scans, names and reads each installation's receipts on its own, every installation at once, and reads each installation's objects one after another beside its scan, so one installation's slow lookup does not hold up another's reads, nor its own reads already planned.
With one read at a time, a moment in which GitHub fails costs one claim, which holds its object for 30 minutes, and not one for each read in flight.
Each request of an installation after its first, token mints, lookups and redirects' follow-ups included, goes at least 100 ms after the one before, counted from when the one before passed its check of the holds: at most 600 a minute.
The scan's lookup or token mint for a later repository can go beside the one read, so at most 2 requests of an installation are in flight at once.
GitHub documents its secondary limits as no more than 100 concurrent requests across REST and GraphQL, no more than 900 points a minute for REST API endpoints, where a read is 1 point, and 2,000 for the GraphQL endpoint, and no more than 90 seconds of CPU time per 60 seconds, which it says to estimate from total response time: 600 reads a minute stay under that last limit while GitHub answers them in under 150 ms on average.
A request whose turn would pass the repair's deadline, one pass interval after it starts, is not sent.
At 300 ms an answer, an installation's reads go out at about 200 a minute, so `CIRepairReadsPerPass` of them fit into the 5-minute pass.
The durable cursor resumes unfinished work at the earliest receipt any installation left: the first whose read the pass did not start, or whose read its budget, its deadline, a full limit or a rate limit refused, or whose receipt it left out for a full limit, stops it.
Inside the retained range, a read the budget refused stops the cursor only when the pass also met a copy it could prove neither present nor absent; otherwise the cursor passes the receipt, which waits for the next round.
A pass there that met such a copy and could not move its cursor goes back to the start of the range when an earlier receipt still waits for its read.
A receipt whose read failed any other way counts as processed and waits until the range comes round again.
A read whose object request never went out, its first request refused or a redirect's follow-up refused, releases its claim, so its receipt stays owed, and so does a read GitHub refused with a rate limit; a read whose object request may have reached GitHub otherwise keeps its claim.
A claim records when its write ran (`claimed_at`, the database's `clock_timestamp()`, so a claim that waited on the object's lock starts its lease when it took the lock) and the boundary of the claim that time belongs to (`lease_through`).
It also records the earliest time the claim's read answer can have been stored (`answer_after`): for a claim this release takes, the same clock reading as `claimed_at`, and none where that time is unknown.
A receipt that inherits a claim takes its boundary, its time, `lease_through` and `answer_after` together from one receipt of the object, the one with the greatest boundary, so a claim's boundary never meets another claim's time.
The read stores GitHub's answer in `ci_repair_outbox`, unless GitHub answered with a server error, in the transaction that ends the claim's lease (`claimed_at` becomes `infinity`), and only then publishes it; it deletes the row once the broker has stored the answer.
The claim then stays for as long as the receipt is kept, so an object GitHub answers with 404 is not read again.
Each pass first publishes the answers the outbox still holds, oldest first and 1,000 at a time, until none is left or a quarter of the pass's time is over, under the message ids they were stored with, which the notification stream's 72-hour duplicate window keeps to one copy, and logs `dispatch ci loss recovery: published a stored answer` for each.
A publish that fails ends that turn, and the answers left stay stored for the next pass.
So a process that stops after its read's answer is stored, before or after the broker stores it, costs no second GitHub read of the object.
A read whose answer proves neither its boundary nor its object stores nothing and keeps its lease, so its object is read again once the lease lapses.
An answer GitHub gave with a server error (5xx) goes to the broker without the outbox, settles no receipt and keeps its lease, and the search below does not count it as the claim's answer, so its object is read again once the lease lapses.
A claim with no lease of its own, one with no time or whose time belongs to another boundary, gets the pass's time and no `answer_after` at the next pass, so it lapses like any other: an older release leaves each claim it takes so, since it writes the boundary alone.
Each pass, before its reads, looks for the answer of each claim whose lease is 30 minutes or more old and not yet answered, the longest lapsed first, on the notification stream: a receipt repair answer of the object's kind, repository, head, ID, context and attempt with the claim's boundary and epoch.
Where the stream holds it, as for a claim that an older release took and answered, the claim's lease ends and the claim stays, so the object is not read again and the stored answer settles the receipt once the CI intake applies it.
Where it holds none, as when the process stopped after the claim committed and before the answer was stored, or the answer was lost, the pass releases the claim under the object's lock, so its receipts are owed again and its object read once more.
The search reads the repository's repair subject from the first message stored 5 minutes before the earliest `answer_after` of the claim's unanswered receipts, since the answer is stored after that time, or from the subject's first message where any of those receipts has none or holds no lease of the claim, to the last message the subject held when the search began.
The claim lease migration leaves `answer_after` empty, so the claims it times search from the subject's first message.
It reads at most 1,000 of those messages for a claim in a pass, for at most 10 seconds, and the next pass of the same process goes on from where it stopped; a process that takes over the delivery reconcile's lease starts each search again.
A search whose start a later pass finds earlier, or unknown, starts again from the new start, the subject's first message where it is unknown, to the same end.
Before a search that found no answer releases the claim, the release reads the claim's start again under the object's lock, and releases nothing if the start moved earlier, so the next pass searches again.
The pass starts no search after the first quarter of its time, so the searches leave the rest of the pass to its reads.
An answer through a boundary settles each receipt of its object at or before that boundary, whatever claim the receipt holds when the CI intake applies it: none, its read's own, or a later read's.
A claim whose search is not over, or fails, or whose lock the pass does not take within 10 seconds, stays for the next pass.
The release of a lapsed claim moves each range's cursor that has passed a released receipt back to just before the earliest of them, and gives that range the first turn, so the pass that releases the claim reads its object again.
The release takes the object's lock.
A receipt that inherits an object's claim takes the same lock and copies the claim again from the object's other receipts, so a receipt that arrives during the release does not keep the released claim.
It stays open for late receipts during the coverage window.
A range the pass reaches while some installation has no requests left keeps its turn, so the next pass, which takes ranges in the order they were last scanned, reaches it first.
A pass scans at most 8 ranges that move, and a range whose cursor it could not move, as one whose installations all have no requests left or have stopped, does not count among them, so a later range of another installation still gets its turn.
After the reads the pass counts and reports what each installation still owes, within 10 seconds.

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

A rollback of Dispatch to a release without `ci_repair_outbox` runs the down file of migration `20261230040354_ci_repair_outbox` once no process of the newer release serves.
It releases the claim of each answer the outbox still holds, so the older release, which neither publishes that answer nor reads a claimed object again, reads the object.

The down file of migration `20261223055212_ci_stub_rows` serves only a rollback of Dispatch below its [rollback floor](/legion/dispatch/server/processes/), which is not supported.

## Logs and metrics

- `dispatch ci repair: owed objects`: for each installation's account with owed objects due in the pass, how many were `due`, how many it `read`, the `requests` that took, and how many are `left` for a later pass.

- `dispatch ci repair: an owed object remains unread`: the read got no answer, or its answer was not published, so the next pass reads the object again.
  The line names the object and the `need` that started the read.

- `dispatch ci repair: a repository's owed objects remain unread`: the App cannot read the repository, or its lookup failed.
  The pass spends one lookup on it and its objects stay owed.

- `dispatch ci repair: the intake is stuck or holds no position; no owed object is read this pass`: copies wait and the intake has committed nothing for 2 minutes, or it has recorded no position on the copy stream.

- `dispatch ci repair: gave up`: an object's repair gave up, once for each object in a process, with the object, its `need`, and the event's time (`origin`).
  A new process logs those of the last 24 hours again.

- `dispatch ci repair: report the objects that gave up` and `dispatch ci repair: list the owed objects` (ERROR): a database or broker read failed, so the pass leaves that part out and the next one tries again.

- `dispatch ci repair: the stream of the answers is too full, so these reads stop for this pass` (WARN): once in a pass for each stop, with `reads` (`lost` or `owed`), the bytes that the stream holds (`stream_bytes`), its limit (`stream_limit`) and the share in percent (`stop_percent`).
  The gauge `envoy_dispatch_ci_repair_stream_stop` is 1 for each `reads` that the last pass stopped, else 0.

- `dispatch ci repair: the pass cannot ask how full the stream of the answers is, so these reads stop` (ERROR): NATS gave no answer; the gauge is 1 here too.

- `dispatch ci loss recovery: unknown`: the reason Dispatch cannot prove recovery coverage.

- A proven prefix with incomplete receipt coverage writes the ERROR line of a gap, `dispatch ci intake: messages left the stream before Dispatch read them`, with reason `receipt_window_incomplete`.
  The durable cursor records that outcome before Dispatch writes the line.

- `dispatch ci repair: the reads after a gap started`: a recorded gap is closed and holds a commit status at the head of an open pull request; `heads` counts those heads.
  While the gap can still grow the repair reads nothing for it and writes no line, so only the gap's own ERROR line shows that time.

- `dispatch ci repair: the reads after a gap ended`: no such status is owed a read any more; `heads` counts the heads of open pull requests that the gap still holds, and the line is an ERROR where any is left.
  For those, GitHub gave no answer for 24 hours, or the recovery cannot read the receipt.
  Each start has one such line, whichever process writes it.
  A merge group's head is in neither number.

- `dispatch ci loss recovery: scan`: the proven range and the receipt rows scanned and processed in the pass.
  An empty scan is not proof that every sequence held a recoverable receipt.

- `dispatch ci loss recovery: owed`: after each pass, one line for each installation that unread receipts in a proven range still name: the installation and its account, the distinct objects owed, its `allowance`, the reads it sent, the spacing of passes, the seconds the owed objects take to read at that allowance (one spacing for each allowance's worth; at an allowance of 0, from the window's reset at `CIRepairReadsPerPass` a pass), and the REST core window.
  The `allowance` is what that window had left under 60% when the pass named the installation, at most `CIRepairReadsPerPass`, and that number where the process had not seen it; the estimate does not look at the GraphQL limit.
  The spacing is the longer of the time between this process's last two passes and the pass interval plus the pass's own time.
  A receipt stays owed until a read claims it or another receipt's claim covers it, and is owed again once a claim whose read did not end is released.

- `dispatch ci loss recovery: the pass sends nothing, as the most that may send have begun`: `passes` passes that sent a request began in the last `minutes` minutes, so this one sends none and every receipt stays owed.
  It needs a pass that a deploy cut short and another process ran again, more than once in 65 minutes.

- `dispatch ci loss recovery: record the pass before its first request; it sends none` (ERROR): the write to `ci_repair_passes` failed, so the pass sends nothing and the next one tries again.

- `dispatch ci loss recovery: released a lapsed claim`: a claim whose read did not end within 30 minutes was released, so its receipt is owed again.

- `dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass`: the search for a lapsed claim's answer reached its 1,000 messages or its 10 seconds in the pass before it found the answer or the end of the subject.

- `dispatch ci loss recovery: a lapsed claim's answer is looked for again in the next pass, from an earlier start`: the release of a lapsed claim whose search found no answer found the claim's start earlier than the search's, so the claim stays and the next pass searches again from that start.

- `dispatch ci loss recovery: lapsed claims wait for the next pass`: the pass reached the end of the first quarter of its time with `claims` lapsed claims not yet looked for.

- `dispatch ci loss recovery: the pass's reading of GitHub's count left the installation's highest count stale; its reads wait for the next pass`: the pass's reading of GitHub's count failed, or after it the installation (`account`, `installation`) had no count kept for the counter (`resource`), or its highest count was one no GitHub answer named in the last minute, so the pass sends nothing more for the installation.
  Where a count is kept, `stale_reset`, `stale_used` and `stale_age` give its reset, its used count and its age; where the reading failed, `probe_error` gives its error; `passes_held` counts the passes in a row that stopped the installation so.

- `dispatch ci loss recovery: published a stored answer`: a pass published an answer that a read stored and did not see the broker store, as after a process that stopped between the two.

- `dispatch ci loss recovery: a stored answer does not decode and stays unpublished` (ERROR): a row of `ci_repair_outbox` does not decode, so no pass publishes it, and its claim holds no lease, so no pass reads its object again.
  An operator deletes the row and sets `claimed_at` to `now()` on the receipts whose claim it names (its object, `stream_epoch`, `raw_stream` and `claimed_through`); the first pass 30 minutes later releases the claim and reads the object again.

- `dispatch ci loss recovery: receipts of a repository remain unread`: the App is not installed on a repository, or its installation is suspended, so the pass reads none of its receipts and the cursor moves past them.

- `dispatch ci loss recovery: a request for several objects failed, so each of them goes alone` (WARN): the query for `objects` commit statuses of `account`, or the list for that many other objects, got no usable answer.
  After a query, the pass sends no other query for several statuses; after a list, the next lists still go out.

- `dispatch ci loss recovery: the pass reads no status alone, as the most passes that may have done so; the rest waits` (WARN): `passes` passes of the last `minutes` minutes read statuses of the `installation` one by one, so the ones that this pass has left stay owed.

- `dispatch ci loss recovery: record that the pass reads statuses one by one; it reads none so` (ERROR): the write to `ci_repair_passes` failed, so the statuses stay owed.

- `dispatch ci loss recovery: receipt remains unread`: a candidate could not produce a usable answer, or the lookup of its repository's installation failed.
  An object GitHub answered is not read again for that loss, whatever the answer, except a server error, a rate-limit refusal or an answer without the status that a query asked for.
  So after this line, expect a new read only where the request was never sent, GitHub refused it with a rate limit, or the claim's lease lapsed with no answer stored that settles it.

- `envoy_dispatch_ci_repair_owed_objects{account, installation}` and `envoy_dispatch_ci_repair_drain_seconds_estimate{account, installation}`: the owed objects and seconds of the line above, from the process's last pass.
  An installation owed nothing has no series, an installation the pass has not named has an empty `installation` label, and a process whose last pass began two pass intervals ago reports none.
  While the delivery reconcile's lease moves between processes, two processes can report; the newest pass is the one to read.

- `envoy_dispatch_ci_repair_gave_up_objects{can_hold, head_open}`: the objects whose repair gave up, by whether they can hold the listener's settlement and whether their head is an open pull request's.

- `envoy_dispatch_ci_repair_answers_total{need, result}`: the answers applied by the CI intake, and a listing whose answers could not be published, as `failed`.
  Owed objects use the needs `1` to `10` of `ci_repair_needs`, and receipt recovery uses need `11`.
  Both send the `envoy-dispatch-ci-repair` user agent and count under the caller `ci_repair`.
