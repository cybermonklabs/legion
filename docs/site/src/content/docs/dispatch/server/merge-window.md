---
title: Merge window
---
## Merge window

`DISPATCH_MERGE_WINDOW_REPOS` is a comma-separated list of `owner/name` repositories whose merge window facts Dispatch records and reads again, and whose pull requests the window judges.
An empty list turns the window off.
The worker refuses repository names that start with `.` or `-`.
Dispatch refuses to start if the list has an invalid entry or `DISPATCH_NATS_DISABLED=1` is set with a nonempty list.
`DISPATCH_MERGE_WINDOW_WORKER_URL` is the [conflict worker's address](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/README.md#merge-window-conflict-worker), required beside a repository: an absolute http(s) URL with no credential, which the deployment's Dispatch component renders where it runs the worker (`mergeWindowImage`).
No project setting adds a repository.

`DISPATCH_MERGE_WINDOW_QUEUE_CAPS` gives repositories of that list a queue cap: comma-separated `owner/name=<cap>` entries, each repository one `DISPATCH_MERGE_WINDOW_REPOS` names and named once, and each cap a whole number of at least 1, such as `example/repo=10`.
A repository with no entry has no cap, and the window judges it as it did before the cap.
Dispatch refuses to start on any other entry, naming the setting and the entry.
The value is read at boot, so a new value takes effect at the evaluator's first pass after the restart that reads it, with no change of code.

Roll the listener before Dispatch.
The listener's pull request payload carries `draft`, `stack_read` and the pull request's stack (`stack_number`, `stack_base_ref`, `stack_position`, `stack_size`), and it publishes each merge group GitHub asks checks of or destroys on `notifications.github.<owner>.<repo>.merge_group`.
A payload of an older listener carries no `draft` and no `stack_read`: Dispatch then keeps the pull request's state unread and its stack as it was until the reconcile reads them.
With the window off, or for a repository outside it, the delivery intake does not decode a review, a checks settlement or a merge group (`intakeKey`), so none of them holds one of its in-flight slots.

Three prerequisites come before a repository is named in `DISPATCH_MERGE_WINDOW_REPOS`:

- GitHub sends `merge_group` only to an App that holds Merge queues read and subscribes to the event.
  Until the deployed App has that grant and subscription, merge groups come only from the reconcile's queue read.

- The `gh` runs below use its configured credential, not necessarily Dispatch's deployed App credential.
  Before enabling a repository, verify that the deployed App can read `mergeQueue`, `stack` and the writers' reviews.
  Measure a complete pass with its installation token first, since a refused read fails the pass at that read.

- Grant the App Checks write for that repository, so the evaluator can post the `merge-window` check run.

Six tables hold the facts, beside `pull_request_heads`, which stays the record of a pull request's current head and branches.
`pull_request_reviews` holds each reviewer's latest opinion, by submission time then review ID, and whether a writers-only read of GitHub returned it (`write_access`).
`pull_request_window_facts` holds draft, fork, stack, queue, closed-head and conflicting-head observations.
`pull_request_window_checks` holds checks by pull request and head, including a settlement received before its push.
`merge_window_repositories` holds the default branch, its head, its required check names, and the time of the last complete read.
`merge_window_merge_groups` holds each merge group until it is destroyed and the webhook replay period has passed.
A queue read marks a group destroyed if no entry heads it and its record is more than an hour old.
This has the same effect as GitHub's destroyed event.
A headless entry prevents this prune unless it is `QUEUED` or `UNMERGEABLE` with a read pull request.
Other headless states, including unknown states, and headless incomplete entries still keep groups open.
A present head is always recorded and protected.
`merge_window_queues` holds each repository's merge queue as the last read of it found it, front first: each entry's pull request and head, its place and its state as GitHub numbers and names them, its head commit where GitHub builds it a merge group, and whether a client put it in against a held verdict, the check the window posted at that head a failure when a read first found the entry there.
Statements that change rows of the first five notify the evaluator on `dispatch_merge_window`; `merge_window_queues`, which each queue read writes whole, notifies nobody.
A queue read that changes which pull requests are queued notifies through the rows it writes in the others, but a write of the queue record alone, as a refresh's queue read makes, wakes no evaluator: its effect waits for the next timed pass, at most `PassInterval` later, while a complete read wakes the evaluator through its write of `merge_window_repositories`.
An older pull request event does not replace head, draft, fork or stack observations.
A queue move, and a push to a pull request queued or waiting for a queue read, requests a new queue read without asserting membership; a queue read writes only the rows whose queue place it changes.
An approval counts only once a writers-only read of GitHub returns it (`latestOpinionatedReviews(writersOnly: true)`), since GitHub counts no approval from an account that cannot write to the repository, and a public repository takes an approving review from any account.
A review event proves no write access: its approval is kept without write access, counts for nothing, and wakes a refresh, which reads the pull request's reviews writers-only.
A writer's approval therefore counts a refresh after its event: about two seconds, and up to four minutes while a complete pass holds the lease.

An approval recorded by an event stays unconfirmed until Dispatch records a writers-only read of the pull request's reviews.
During that interval, the window keeps the pull request in its snapshot with its reviews unread.
This prevents a new success for its shared head or a lower-ranked conflicting pull request.
A confirmed queue entry keeps its `Queued` success.
The existing stale-read rule still applies.
Outside the merge queue, a pull request that GitHub answers `CONFLICTING` at its current head and base is refused before its reviews are read.
It holds nothing, so a lower-ranked conflicting pull request can get a success.

`delivery.ReadWindow` reads the head rows and the reviews in two statements.
The evaluator's read (`delivery.LoadWindowSnapshot`) and the tail plan's read (`delivery.ReadWindowTail`) run both statements in one read-only REPEATABLE READ transaction, so both statements read one snapshot.
The review statement itself identifies unconfirmed approvals, which covers a reader outside such a transaction, where each statement reads its own snapshot.
For that reader, a replacement between the statements counts as a confirmed approval or makes the reviews unread.
A recorded writers-only read ends that state whether it returns or omits the approval.
The omitted case includes an approval from an account that cannot write.

A writers-only read that fails marks the reviews it asked for unread, so the approval it was to confirm reads as unknown, not absent, until the next complete pass reads that pull request again, approved or not; a refresh that stops marks each approval it did not read the same way, and a read an event fenced off asks for another refresh while the approval is still unconfirmed.
The last observed membership stays unread until a queue read answers it at the current head.
The listener's CI record and settlements share one ordering rule: the newest run of each check, the generation for equal attempts, and the creation time for statuses.
A sparse record preserves failed checks it omits.
A push moves the recorded base only from the commit it extends.
A stack's chain of base branches steps onto no fork's pull request, since a fork's head branch can share a layer's name.

The merge window reconcile reads each repository at start and every five minutes, with a four-minute pass deadline.
It reads the merge queue, the default branch's rules and GitHub's list of open pull requests, 100 a page.
From that list, it reads and records each pull request with an approval at any commit or reviews beyond the first page.
`readPull` reads further review pages, subject to the ten-page bound and failure rules below.
It reads directly each pull request absent from what the list recorded that Dispatch holds approved, queued or with its reviews unread.
For an unchanged, complete short page of branch rules, Dispatch reuses the decoded rules only after an authenticated `304 Not Modified` for the same repository, branch and installation.
It reads paginated rules in full.
A failed read does not refresh the stored rule facts.
A pass due while the lease is held elsewhere, by a sibling's refresh say, stays owed: it is tried again about two seconds later, with no refresh of this process in between, until it runs or another process's pass serves those five minutes.
A refresh notification (`delivery.MergeWindowRefreshChannel`) wakes one refresh (`WindowReconcile.Refresh`), at least two seconds after the last read began, under the same lease, deadline and pacing as a complete pass.
For each repository in turn, the refresh reads directly each open pull request with an approval no writers-only read has returned, then that repository's merge queue if a queue move is due, then at most 20 of the pull requests an issue link owes the window a read of and whose read is due, the longest owed first; where it took 20 and more were due when it began, it asks for another refresh, which the loop holds two seconds.
A due query that fails (the selection of a repository's queue move and approvals) marks that repository's unconfirmed approvals unread and the refresh goes on; a rate limit or the refresh's deadline ends it and marks unread each approval it did not read, and any other failure leaves its other reads to run.
The complete passes and the refreshes run on one goroutine and one connection of the lease pool (`merge window reconcile`, `WindowReconcile.Run`), so the two never run at once.
A pull request whose reviews are unread is not read again by a refresh: the next complete pass reads it, so one whose reviews run past ten pages, or whose read failed, costs one read a pass, not one a wake.
A queue read answers every queue move recorded before it began, and a move recorded during it leaves another read due; a failed queue read is not repeated before the next complete pass, or before GitHub's own wait after a rate limit.
The list is GitHub's own record of open pull requests and their reviews, unlike the search index, which can trail an approval and omit an approved pull request.
A direct read that finds a retained pull request closed removes its reviews, so it is read once.
An open pull request gets a head row if none exists.
If the stored head, head branch or base differs from the current read, the window refreshes the row through `Attributor.RefreshPullRequestHead`.
An agreeing row needs no GitHub read for attribution.
If an issue link already owes a read, that read repairs the row instead.
An incomplete attribution read leaves the rank unread and records the retry with the head row.
The complete pass takes old retries before repairs can add new ones, so it does not retry a failed repair in the same pass.
If GitHub answers that a lower layer is closed or merged, the window omits it from the stack even when the attribution read cannot repair its open row.
This observation does not record a merge or change issue attribution.
An authoritative open read or a newer event that says the pull request is open clears it.
An issue write that adds or removes a link to a pull request leaves its head row unread after its commit (`Attributor.LeaveLinkedHeadsUnread`), for the delivery reconcile.
For a repository the window serves, `Attributor.QueueLinkedReads` records a new pending generation in the issue write's transaction and wakes the refresh and evaluator at commit.
It records the change even if the first pull request head is not yet visible.
A pending read without a head uses no GitHub requests or places in the refresh batch.
A head repair that makes the pull request readable wakes its pending refresh.
That statement reads the head rows without a lock and locks only its own rows, last in the write's batch, so the issue write takes no head row and no owner for it, and a head write that holds the pull request's row does not hold the issue write.
A process that dies after the commit leaves the read owed, and the window's complete pass, at its start and every five minutes under its lease, reads it with no notification.
A repository the window does not run for, one it read before included, and a process whose window is off owe no such read and wake nothing; the delivery reconcile reads those rows.
The process and its API each hold that one list (`Attributor.WithMergeWindow`, `api.DepsInput.MergeWindowRepos`).
A complete pass or refresh reads at most 20 owed attributions per repository, oldest first.
The window owes a read after an issue link changes or a head repair cannot finish attribution.
Other unread heads remain the delivery reconcile's responsibility.
The head row stores none of the other facts the attribution reads (the body, the commit messages, the head repository), so that one read of the pull request applies the link, at the refresh the link wakes rather than at the delivery reconcile's next pass; until it does, the row keeps the issue of its last read for the results and the delivery timeline.
While the read is owed, the window says `Not judged: the Dispatch issue of #<n>` where it needs that issue's rank.
The window posts no new success from that rank, and a queued pull request keeps its queued verdict.
Stamping a head row as checked does not settle an owed read.
A read deletes the owed row only where it still holds the generation the read selected, and wakes the evaluator in the same statement, also where the issue did not change: each link change writes a newer generation, so a change made during the read keeps its own read owed.
A read GitHub refuses puts the owed row a minute ahead with its generation (`windowLinkRetryAfter`), so no refresh asks for it again before then and the complete pass asks for it once; a new link change brings it back to now; a rate limit or the deadline leaves it as it is.
A response that supplies no attribution or omits a required input, such as unread commit messages, leaves the read owed.
Only a read that completes attribution settles it.
If a refused head lookup stamps an open head without an issue, the same write marks its attribution pending for the window.
The delivery reconcile keeps its stamp.
A targeted refresh waits until the retry is due.
A merged pull request's pending entry ends without reading GitHub.
A complete pass parks an entry for a closed but unmerged or not-yet-seen pull request without spending a request or a batch place, and the next head write that stores it as open or merged makes the entry due again.
The head write and the pass take the same transaction advisory lock for the pull request before they change its pending read.
If the head write commits first, the pass sees the open or merged head and does not park the entry.
A refresh whose attribution a later link change overtook before its write leaves the head row unread again and owes the window one more read (`leaveUnreadIfOvertaken`).
GraphQL's `stack` field supplies stack membership.
A refused stack field marks the stack unread.
GraphQL's `mergeable` field supplies GitHub's conflict answer in the same read, under the same write fence.
`CONFLICTING` records the answered head and base branch.
`MERGEABLE` clears that pair.
An `UNKNOWN`, null or absent answer retains the last pair while GitHub computes the next answer.
Only a pair matching the head row's current head and base applies.
A push or retarget therefore does not reuse a conflict from a different pair.
A reconcile write does not replace head or review facts an event wrote after the read began.
The listener's CI record supplies the failed checks of approved heads without a GitHub check rollup.
An absent, expired or failed CI read does not establish readiness.

A queue read failure keeps the last known membership unread and leaves the request pending.
A partial queue response establishes only the entries it identifies.
Another read repairs the unread entries.
Other failed reads leave the time of the last complete pass unchanged.
A review GitHub answers with no author, commit or time is no opinion and is left out: GitHub names no author for an account deleted since it reviewed.
A pull request's opinionated reviews are read at most ten pages deep; one with more, or whose further review page answers null, fails or does not advance, is still recorded, with its head and facts from the read and its reviews marked unread, so it stays in the window as Not judged on its reviews, unless it is outside the merge queue and GitHub answers it `CONFLICTING` at its head and base, which refuses it before its reviews are read.
That write has a one-second bound of its own, so a review page that the pass's deadline or a cancellation cut short still records the pull request.
After a rate limit, the pass's deadline or a cancellation, its head row waits for the next pass, since only a GitHub read of the pull request writes a missing head row.
A listed pull request whose read fails does not stop the list: the pass reads and records the pull requests after it, then fails; a rate limit, the pass's deadline or a cancellation stops the list at once.
One repository's failed read does not stop the next one's; a rate limit, on a GraphQL or a REST read, ends the pass.

Each window query is followed by a wait of twice its duration (`githubapp.GraphQLWait`), so the reconcile takes 20 seconds of GraphQL time a minute (`delivery.WindowGraphQLTimePerMinute`); the CI reconcile sends no query, and 40 are left for delivery's search and other reads, inside GitHub's 60 seconds a minute for the App ([GitHub's GraphQL limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api)).
A query without a mutation costs one point of GitHub's secondary limit of 2,000 a minute.
The live driver observed one primary point per list or queue query with the current selection.
An installation has 5,000 primary points an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).
Each pass logs its queries, points, open pull request list pages (`open_pages`), GitHub time, waits, unread facts, and wall time (`dispatch: merge window reconcile pass`).
It counts head lookups that returned or stamped a row separately: missing heads (`heads_written`), mismatched heads or branches (`heads_repaired`), and completed owed attribution reads (`heads_read`).
The `requests` field in each pass and refresh log counts HTTP attempts by method and endpoint template, configured repository, App installation ID, and HTTP status.
It includes retries, attribution reads, installation lookups, and token mints.
An empty installation ID means the client did not know it, and status `0` means the attempt received no HTTP response.
Before the list replaced the search, complete passes measured on 2026-11-29 with `TestWindowReconcileLive` (`DISPATCH_WINDOW_LIVE=1`) used `gh`, so each time includes `gh`'s start:

| Repository | Approved open pull requests | Queries | Points | GitHub time | Waits | Complete pass |
| --- | --- | --- | --- | --- | --- | --- |
| cybermonklabs/legion | 170 | 10 | 10 | 13.9 s | 27.8 s | 42.9 s |
| The deployment repository | 99 | 6 | 6 | 9.2 s | 18.4 s | 28.8 s |

Those two passes took about 72 seconds together.
`TestAHeavyCompletePassStaysWithinItsBound` uses a historical fake-clock calibration of 11.1 seconds per 9 queries from an earlier search-page measurement.
Its 55-query scenario stays within 204 seconds.
That assertion is not a latency guarantee for current GitHub reads.

The list replaces the search, rather than adding a second enumeration.
For a calculated example of 470 open pull requests, `readOpen` needs `ceil(open pull requests / 100) = ceil(470 / 100) = 5` list queries.
This is a sizing example, not an observed repository count.
At the live driver's observed primary cost, those five list queries cost five primary points and five secondary points.
The baseline adds a separate one-page queue read, with no further review pages, retained direct reads or head repairs.
It takes six GraphQL queries and one branch-rules HTTP read.
Further review pages, retained direct reads and attribution reads add their existing costs.
In a separate measurement, a gVisor run of `TestWindowReconcileLive` on 2026-12-06 read eight list pages and one queue page from GitHub.
Those queries cost nine primary points.
That pass took 38.70 seconds, including 12.47 seconds in GitHub queries and 24.94 seconds of pacing waits.
The driver read the real GitHub list, queue and rules through the role's App credential.
Its attribution reads and absent CI record were fixtures.
These times do not measure production attribution repairs.

### The `merge-window` check run

The window's evaluator (lease `merge-window`, `mergewindow.Run`) posts a check run named `merge-window`, through the App, to the head of each open pull request of those repositories that is approved at any commit, queued, or holds reviews not read, an approval no writers-only read has returned among them, and to each open merge group's commit.
It runs once at start, after each write of the window's facts (`dispatch_merge_window`, which an issue link's mark that owes the window a read, and the end of that read, also notify) and each event commit (`dispatch_events`, which carries a change of a priority, a board rank or an issue link), two seconds apart at least, and every five minutes, when a repository whose last complete read began over 15 minutes ago turns unread.
A pass reads each repository's snapshot (`delivery.LoadWindowSnapshot`, in one read-only REPEATABLE READ transaction, so the facts and the queue record it reads are one snapshot of the database), asks the worker whether each approval that is not at its head carries to it by forward merges of the base alone, asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow.Evaluate`), and posts changed verdicts.
Worker reads share a five-minute deadline.
Answered questions are reused while their commits remain relevant; transient failures retry with a delay of five seconds to one minute, and deterministic stale stacks wait for changed inputs.
Approval carry uses the worker's commit-parentage rule.
It permits ordinary merge conflict resolution; it does not prove that a merge commit's tree contains no other edits or that the approved diff is unchanged.
The completed input is shared in Postgres under the evaluator's lease.
A changed pass invalidates it before posting, and only a complete pass restores it, so a partial pass or another replica cannot skip a stale verdict.
It is the input of one build: the commit the image build stamps (`buildversion.ConnectionBuild`), the version of the verdict rules and the conflict method's version, so a new release judges each repository once again, and writes only the verdicts that change.
While replicas of two releases share the lease, a pass of one release after a pass of the other judges again.
A conflict answer of another method than this build's (`conflicts.MethodVersion`) is no answer, and before a repository's first complete read, which gives the base, the worker is asked nothing.

A pull request waits while its merge would add a conflict to a ready pull request of higher delivery rank: its issue's resolved priority, then its board rank within one project; two issues of one priority in two projects rank equal, and a pull request with no issue ranks lowest.
Outside the merge queue, a pull request with `CONFLICTING` at its current head and base is not ready.
Its approvals do not make it a holder.
A pull request whose read queue place matches its head stays ready and retains its hold.
A pull request that is not in the merge queue also waits while its merge would add a conflict to an entry that a queue read found in the queue at its head and that lands on the default branch, whatever that entry's rank, until that entry leaves the queue, and the check names that entry as the holder: the queue lands the entry first, so the pull request could not merge before it, and GitHub would only take it out of the queue later for the conflict.
The window asks the worker that question, at any rank, of each queue entry and of each pull request whose queue place it has not read, where that pull request may land on the default branch: its trunk is the default branch or was not read.
The queue read records the head it found each entry at, and where that head differs from the pull request's head and is not the head of the asking pull request or of the layer asked about, the window asks about both heads.
A conflict with either, or a question with no answer, about such a pull request whose queue place was not read gives no new success.
An entry with no head commit that may land on the default branch gives no new success to any pull request outside its stack.
A head that several pull requests share is judged at its highest-ranked ready pull request.
If ready pull requests tie at the top, the head is held only when every tied pull request is held.
If a pull request at that head is already in the queue, the check stays successful until it leaves the queue.
The summary still names a hold or an unread fact for another pull request at that head and says that the shared check cannot hold it during that stay.
If a queue read fails, Dispatch keeps the published check for a last-confirmed queue place at the same head and base, including a layer in a stack that targets the default branch, provided no queue move is pending.
Dispatch can update that check's summary, but cannot create a new success or treat the unread queue place as readiness.
The one other keep, under a queue cap, holds on other conditions: a run is published at the head, the queue record and GitHub's facts are read, and the head's own verdict is one the cap alone decides, so it never covers a hold or an unread fact (below).
For a stack, the window judges every change the request would land, using the effective ranks of its ready layers.
A ready upper layer lends its rank to each open lower layer it still needs, even if the lower layer was requested alone.
The window recomputes this on each pass.
A stale, unread, or broken stack does not lend rank.
A failed stack read does not establish a trunk for a pull request based on another branch.
Only a selected in-repository branch defines each lower layer.
Members of a valid stack do not hold one another.

A repository with a queue cap gets one more rule, after every other one.
A pull request that every other rule frees takes a place in the merge queue, and the queue has as many places as its cap leaves beside the entries its last read found: every entry counts, one a client put in against a held verdict and one GitHub names no pull request for included.
Some places are taken first, since the cap cannot hold their checks: a pull request whose queue place waits for a read after a move of it, and that the recorded queue does not name, is on its way in and may already be in the queue, so it keeps its verdict and takes a place, as does each pull request every other rule frees at its head; and a pull request at the head of a queued one takes a place.
Each of them is logged by its head's verdict: where another pull request at that head is held or not judged, the head's check is a failure, and the log says so.
A pull request the recorded queue names whose move waits for a read, a dequeue or an ejection, a late delivery of an enqueue the read already found, or a re-enqueue after a push, keeps the run published at its head until the queue read answers, but only where a run is published at that head, the head's own verdict is one the cap alone decides (free, a wait for the cap or a wait for a layer below it, never held or not judged), and the queue record and GitHub's facts are read.
While it keeps the run, the window posts nothing there, not even its summary, the cap neither frees it nor makes it wait, its entry counts against the cap as the record says, and a layer above it in its stack takes it as queued.
Otherwise its head gets the window's own verdict: a conflict holds it, a head pushed since with no run gets its verdict at once, and with the queue record or GitHub not read it is Not judged, as every pull request is then.
With a place for each other pull request, each is freed and no rank is compared.
With fewer, the ready pull requests take places first, the highest effective delivery rank first; at equal rank, the one whose standing approval that makes it ready was given first, then the lower number, and a pull request whose approval time no record holds after one whose time is held.
A pull request that is not ready takes a place only after every ready one has one, by rank, then number, so it holds no success that would let it in the moment it turns ready while a ready one waits.
Places go in that order until one does not fit: it waits, and so does every pull request after it.
A head that needs more places than the cap takes them when it is first in that order and the queue is empty.
A head the window judges for several pull requests takes a place for each, since its one check frees them all.
A layer of a stack enters the queue only after every layer below it, and GitHub queues a layer with the layers below it, so under a cap a layer is freed only where each layer below it in its landing run is queued or freed in the same pass: a lower layer takes its place before any layer above it, and a stack whose bottom is not ready while its top is takes places only after every ready pull request.
Where a lower layer is neither queued nor freed, the layer above waits for that layer, not for the cap, since GitHub's merge queue takes a stack bottom layer first: its title names that layer (`Waiting for #<lower>, a layer below it, to enter first`), and its line and its admission (`waits for #<lower>, a layer below it, to enter first`) name it too and nothing of the cap.
Where the lower layer cannot be freed at all, one with no approval for instance, the layer above holds no place and stops no one.
While places are short, a pull request whose effective rank holds a rank not read is Not judged, naming it, and takes no place.
The recorded queue is not read (`the merge queue of <repo>`) where no read of it is recorded, where its read is older than the repository's last complete read (a replica of an older release completes reads that record no queue), where it is older than 15 minutes, where a pull request read as queued is missing from it (a replica of an older release refreshes the queue alone without recording it), or where its order and GitHub's positions disagree, as a read torn across pages would leave them: with a cap, every pull request the cap would judge is then Not judged.
A pull request already in the queue keeps its success.
Every verdict is `completed`:

| Verdict | Conclusion | Title |
| --- | --- | --- |
| Free | success | `No ready pull request of higher delivery rank conflicts with #<n>` |
| Queued | success | `In the merge queue: #<n> lands` |
| Conflicts with the default branch | success | `#<n> conflicts with <default branch>: GitHub holds it until <default branch> is merged in` |
| Merge group | success | `Merge group: the queued pull requests land` |
| Held | failure | `Held by #<q>[, #<q2>...]` |
| Not judged | failure | `Not judged: <the first fact not read>` |
| Waiting for the queue cap | failure | `Waiting for the queue cap: #<n> waits for a place in a queue capped at <cap>` |
| Waiting for a layer below it | failure | `Waiting for #<lower>, a layer below it, to enter first` |

A fact not read is an issue link no read decided (`the Dispatch issue of #<n>`, never treated as no issue), a holder's readiness, or the queue place, which a read did not answer, of a pull request of any rank that may land on the default branch (`the state of #<q>`), a pull request's reviews, an approval no writers-only read has returned among them (`the reviews of #<n>`), a stack (`the stack of #<n>`), an approval carry (`the approval carry of #<n>`), a conflict the worker did not answer (`the conflict of #<x> with #<q>`), a merge queue not read (`the merge queue of <repo>`), or GitHub itself, and none of them justifies a new success.
A stale stack says `the stack of #<n>, not up to date`.
The summary has one line for each pull request at the head, with its rank and readiness.
Ready forms are `approved at <sha7>` or `queued`.
Unread readiness says `<fact> not read`.
Otherwise it says `not ready`, with the refusal reason when one exists.
For example: `not ready: GitHub answers that #<n> at <sha7> conflicts with <base>`.
A held line lists every holder, its rank, readiness and files named by git.
A line of a pull request that waits for the queue cap names the queue's length, the cap and how many pull requests, ready or not, wait above it.
That count holds each pull request that waits for the cap before it, and each layer that waits for layers below it that each wait for the cap or are so counted, since that layer takes a place right after them.
A layer that waits for a layer below it that cannot be freed in the pass, one with no approval for instance, or that is Not judged, takes no next place and is left out of the count.
A line of a pull request that waits for a layer below it names that layer and that the pull request cannot enter the queue before it, and no number that moves as the queue does, so the queue's moves patch nothing of it.
The summary holds at most 60,000 bytes.

A head whose conclusion or title changes gets a new run, and one whose summary alone changes has its run patched, so the CI settlement that wakes a Legion merger comes only when the verdict does.
The title of a wait for the queue cap names no number that moves as the queue does, so a new queue length or count above is a patch of the summary.
Within a pass, the window posts every repository's new runs before any patch: each repository's new runs as soon as it is judged, failures first, then every repository's patches, every patch but those of a wait's numbers first, failures first (a hold, a wait for a layer below it, and a queue stay's patch whatever the title of the run it keeps, all on the whole of each limit), then the patches of a wait's numbers, the head whose run was posted longest ago first across the repositories.
A patch of a wait's numbers reserves an attempt only while the installation's attempts of the last minute are fewer than 30 and of the last hour fewer than 200, half of each limit below, so new runs always keep at least half of each limit and post first in a pass; a patch the half refuses waits, as any refused post does, until an attempt frees.
While the half and the limits allow, waiting heads' numbers refresh stalest first across the repositories, at no more than 200 patches an hour; when new runs alone fill a limit, as when every head is posted again after a deploy, the numbers wait and the titles stay right.
A temporary patch failure retains the run; only an answer that the run is gone permits its replacement.
`merge_window_verdicts` keeps the run each head was last given, written only once GitHub has answered; a row of a head the window no longer judges goes after seven days.
Create and patch attempts share limits of 60 per rolling minute and 400 per rolling hour across every repository and replica on one App installation.
Reservations are atomic in Postgres; refused requests count, but requests held locally before sending do not.
Failures post first, and deferred writes wait until both limits allow them.
Each pass of the evaluator logs one line for each repository it may call GitHub for (`dispatch: merge window pass`), and its `requests` field counts that repository's GitHub requests as the reconcile pass counts its own (above): by method and endpoint template, configured repository, App installation ID, and HTTP status.
It counts the token mints, the App identity read, the check-run reads and the check-run writes, including a write GitHub refused.
It also carries the queue's length (`queue_entries`), its cap (`queue_cap`, 0 for none), how many of its entries clients put in against a held verdict (`queue_entries_against_held`), and the admission list the pass judged (`admissions`), each pull request every other rule frees, in this order: first those whose place the cap cannot hold, one on its way into the queue and one at the head of a pull request queued or on its way in, each by its head's verdict; then those the cap frees, in the order it gives them places while places are short and in the order of the heads otherwise; then those that wait, for a place or for a layer below them; and last those whose rank was not read, or, with the queue not read, every other one, not judged; each as `#<n> free`, `#<n> waits`, `#<n> not judged` or `#<n> held`, then its effective rank with each board rank, its readiness, when it became ready (`ready since <time>` or `unknown`) and why, a wait for a layer below it starting `waits for #<lower>, a layer below it, to enter first` and naming no queue cap; a pull request at a head kept as published is not in it.
Its `queue_stays_kept` and `queue_stays_withheld` count the heads a queue stay or the cap's keep kept as published, and those left with no run because none was published there.
A pass whose check-token mint fails logs the line too, with every other count zero and the requests the mint made.
An App without Checks write is tried again every minute, so these lines show what those tries cost.
The evaluator asks for a token restricted to the configured repository and Checks write, and reads it again before the repository's patches, which post after every later repository is judged; a token with a minute or less of its life left is minted anew.
Without that grant it posts nothing and logs one error per repository until it can mint the token.
The conflict worker receives a separate token restricted to the repository and Contents read.
The ordinary Dispatch client continues to mint only read tokens.

The production App needs Checks write and, for merge-group deliveries, Merge queues read and the `merge_group` event.
The deployment and GitHub ruleset stay unchanged until those changes are approved for the App and installations that will run the window.
GitHub holds each merge-group commit to every required check for 180 minutes (the ruleset's `check_response_timeout_minutes`), so once the check is required a Dispatch down that long fails every merge group; a merge group's success needs no read and no worker.
Until a ruleset requires `merge-window`, GitHub shows the check on approved pull requests but does not block a merge on its result.
In this shadow mode, a Legion merger still waits before adding a pull request to the merge queue if the window holds it.

### The one removal of a queue's tail

When a cap first applies to a repository, the entries behind every merge group GitHub is building leave the queue once, from the tail, and wait outside it by rank; after that removal, a queued entry lands.
`envoy-dispatch merge-window-tail <owner/name>` prints that removal for one repository of `DISPATCH_MERGE_WINDOW_REPOS`, at its cap in `DISPATCH_MERGE_WINDOW_QUEUE_CAPS`, from one read of the window's facts in the database `DATABASE_URL` names, in one read-only transaction: when the queue and GitHub were last read and when the plan was made, the queue's length and its cap, the entries GitHub builds a merge group for, front first, and each entry to take out, tail first, each by its place, its pull request, its state and its head commit (`mergewindow.TailRemovals`).
An entry is being built in each of GitHub's states but `QUEUED`: `AWAITING_CHECKS`, `MERGEABLE`, `LOCKED`, `UNMERGEABLE` (taken as built, the safe side) and a state the window does not know; the queue read records each entry's state and place (`MergeQueueEntry.state` and `position`).
It lists every entry behind the hindmost one being built, and every entry where none is; none at or ahead of a building one.
It writes nothing and dequeues nothing: a role runs it once per repository after the deploy that brings the cap, and dequeues the entries it lists, tail first, with a Legion App that may dequeue.
GitHub starts building entries while the removal runs, so before each dequeue the role reads that entry again, and dequeues it only while it is still `QUEUED` and behind every entry that is not; otherwise it stops and runs `merge-window-tail` again for a new plan.
The command prints that line under its list.
It exits 0 when it lists, an empty list included; 1, printing why, when it lists nothing (a repository with no cap, GitHub not read within 15 minutes, the queue not read, an entry whose state was not recorded, or a recorded order that is not GitHub's positions), when a setting it reads is refused, or when the database cannot be read; and 2 on a usage error: no repository, more than one, or one the window does not serve.
`GET /api/v1/merge-window/repos/{owner}/{name}/tail` serves the same plan, from the same read at the repository's cap in the process that answers (`delivery.ReadWindowTail`), to any authenticated caller, a read-only token included, and writes nothing (see the [HTTP API v1 reference](https://cybermonklabs.github.io/legion/dispatch/reference/api-v1/)).
A plan that lists nothing is a `200` whose `refused` says why, and a repository the window does not serve in that process is `404 NOT_FOUND`.

