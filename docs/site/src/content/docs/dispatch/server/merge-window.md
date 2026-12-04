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

Roll the listener before Dispatch.
The listener's pull request payload carries `draft`, `stack_read` and the pull request's stack (`stack_number`, `stack_base_ref`, `stack_position`, `stack_size`), and it publishes each merge group GitHub asks checks of or destroys on `notifications.github.<owner>.<repo>.merge_group`.
A payload of an older listener carries no `draft` and no `stack_read`: Dispatch then keeps the pull request's state unread and its stack as it was until the reconcile reads them.
With the window off, or for a repository outside it, the delivery intake does not decode a review, a checks settlement or a merge group (`intakeKey`), so none of them holds one of its in-flight slots.

Three prerequisites come before a repository is named in `DISPATCH_MERGE_WINDOW_REPOS`:

- GitHub sends `merge_group` only to an App that holds Merge queues read and subscribes to the event.
  Until the deployed App has that grant and subscription, merge groups come only from the reconcile's queue read.

- The measurement below used a person's `gh` token.
  Whether the App's installation token can read `mergeQueue`, `stack` and the writers' reviews is not yet measured: measure a complete pass with the App's token first, since a read the token refuses fails every pass at that read.

- Grant the App Checks write for that repository, so the evaluator can post the `merge-window` check run.

Five tables hold the facts, beside `pull_request_heads`, which stays the record of a pull request's current head and branches.
`pull_request_reviews` holds each reviewer's latest opinion, by submission time then review ID, and whether a writers-only read of GitHub returned it (`write_access`).
`pull_request_window_facts` holds draft, fork, stack, queue and closed-head observations.
`pull_request_window_checks` holds checks by pull request and head, including a settlement received before its push.
`merge_window_repositories` holds the default branch, its head, its required check names, and the time of the last complete read.
`merge_window_merge_groups` holds each merge group until it is destroyed and the webhook replay period has passed.
Statements that change rows notify the evaluator on `dispatch_merge_window`.
An older pull request event does not replace head, draft, fork or stack observations.
A queue move, and a push to a pull request queued or waiting for a queue read, requests a new queue read without asserting membership; a queue read writes only the rows whose queue place it changes.
An approval counts only once a writers-only read of GitHub returns it (`latestOpinionatedReviews(writersOnly: true)`), since GitHub counts no approval from an account that cannot write to the repository, and a public repository takes an approving review from any account.
A review event proves no write access: its approval is kept without write access, counts for nothing, and wakes a refresh, which reads the pull request's reviews writers-only.
A writer's approval therefore counts a refresh after its event: about two seconds, and up to four minutes while a complete pass holds the lease.
A writers-only read that fails marks the reviews it asked for unread, so the approval it was to confirm reads as unknown, not absent, until the next complete pass reads that pull request again, approved or not; a refresh that stops marks each approval it did not read the same way, and a read an event fenced off asks for another refresh while the approval is still unconfirmed.
The last observed membership stays unread until a queue read answers it at the current head.
The listener's CI record and settlements share one ordering rule: the newest run of each check, the generation for equal attempts, and the creation time for statuses.
A sparse record preserves failed checks it omits.
A push moves the recorded base only from the commit it extends.
A stack's chain of base branches steps onto no fork's pull request, since a fork's head branch can share a layer's name.

The merge window reconcile reads each repository at start and every five minutes, with a four-minute pass deadline.
It reads the merge queue, the default branch's rules, a search of the approved open pull requests, and directly each open pull request absent from the search that Dispatch holds as approved, as queued or with its reviews unread.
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
The search index can trail an approval, so only a direct read changes such a row, and one that finds the pull request closed removes its reviews, so it is read once.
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
A reconcile write does not replace head or review facts an event wrote after the read began.
The listener's CI record supplies the failed checks of approved heads without a GitHub check rollup.
An absent, expired or failed CI read does not establish readiness.

A queue read failure keeps the last known membership unread and leaves the request pending.
A partial queue response establishes only the entries it identifies.
Another read repairs the unread entries.
Other failed reads leave the time of the last complete pass unchanged.
A review GitHub answers with no author, commit or time is no opinion and is left out: GitHub names no author for an account deleted since it reviewed.
A pull request's opinionated reviews are read at most ten pages deep; one with more has its reviews marked unread.
One repository's failed read does not stop the next one's; a rate limit, on a GraphQL or a REST read, ends the pass.

Each window query is followed by a wait of twice its duration (`githubapp.GraphQLWait`), so the reconcile takes 20 seconds of GraphQL time a minute (`delivery.WindowGraphQLTimePerMinute`); the CI reconcile sends no query, and 40 are left for delivery's search and other reads, inside GitHub's 60 seconds a minute for the App ([GitHub's GraphQL limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api)).
A query without a mutation costs one point of GitHub's secondary limit of 2,000 a minute, and a pass's queries cost one primary point each, of an installation's 5,000 an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).
Each pass logs its queries, points, GitHub time, waits, unread facts, and wall time (`dispatch: merge window reconcile pass`).
It counts head lookups that returned or stamped a row separately: missing heads (`heads_written`), mismatched heads or branches (`heads_repaired`), and completed owed attribution reads (`heads_read`).
The `requests` field in each pass and refresh log counts HTTP attempts by method and endpoint template, configured repository, App installation ID, and HTTP status.
It includes retries, attribution reads, installation lookups, and token mints.
An empty installation ID means the client did not know it, and status `0` means the attempt received no HTTP response.
A complete pass measured on 2026-11-29 with `TestWindowReconcileLive` (`DISPATCH_WINDOW_LIVE=1`), which runs the production pass and its waits through `gh` and a user token, so each time includes `gh`'s start:

| Repository | Approved open pull requests | Queries | Points | GitHub time | Waits | Complete pass |
| --- | --- | --- | --- | --- | --- | --- |
| cybermonklabs/legion | 170 | 10 | 10 | 13.9 s | 27.8 s | 42.9 s |
| The deployment repository | 99 | 6 | 6 | 9.2 s | 18.4 s | 28.8 s |

A pass of both takes about 72 seconds, inside the 4 minutes a complete pass must stay within; `TestAHeavyCompletePassStaysWithinItsBound` holds a pass of 55 queries, at 11.1 seconds per 9 queries, to 204 seconds.

### The `merge-window` check run

The window's evaluator (lease `merge-window`, `mergewindow.Run`) posts a check run named `merge-window`, through the App, to the head of each open pull request of those repositories that is approved at any commit or queued, and to each open merge group's commit.
It runs once at start, after each write of the window's facts (`dispatch_merge_window`, which an issue link's mark that owes the window a read, and the end of that read, also notify) and each event commit (`dispatch_events`, which carries a change of a priority, a board rank or an issue link), two seconds apart at least, and every five minutes, when a repository whose last complete read began over 15 minutes ago turns unread.
A pass reads each repository's snapshot (`delivery.LoadWindowSnapshot`), asks the worker whether each approval that is not at its head carries to it by forward merges of the base alone, asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow.Evaluate`), and posts changed verdicts.
Worker reads share a five-minute deadline.
Answered questions are reused while their commits remain relevant; transient failures retry with a delay of five seconds to one minute, and deterministic stale stacks wait for changed inputs.
Approval carry uses the worker's commit-parentage rule.
It permits ordinary merge conflict resolution; it does not prove that a merge commit's tree contains no other edits or that the approved diff is unchanged.
The completed input is shared in Postgres under the evaluator's lease.
A changed pass invalidates it before posting, and only a complete pass restores it, so a partial pass or another replica cannot skip a stale verdict.
It is the input of one build: the commit the image build stamps (`buildversion.ConnectionBuild`), the version of the verdict rules and the conflict method's version, so a new release judges each repository once again, and writes only the verdicts that change.
While replicas of two releases share the lease, a pass of one release after a pass of the other judges again.
A conflict answer of another method than this build's (`conflicts.MethodVersion`) is no answer, and before a repository's first complete read, which gives the base, the worker is asked nothing.

A pull request waits only while its merge would add a conflict to a ready pull request of higher delivery rank: its issue's resolved priority, then its board rank within one project; two issues of one priority in two projects rank equal, and a pull request with no issue ranks lowest.
A head that several pull requests share is judged at its highest-ranked ready pull request.
If ready pull requests tie at the top, the head is held only when every tied pull request is held.
If a pull request at that head is already in the queue, the check stays successful until it leaves the queue.
The summary still names a hold or an unread fact for another pull request at that head and says that the shared check cannot hold it during that stay.
If a queue read fails, Dispatch keeps the published check for a last-confirmed queue place at the same head and base, including a layer in a stack that targets the default branch, provided no queue move is pending.
Dispatch can update that check's summary, but cannot create a new success or treat the unread queue place as readiness.
For a stack, the window judges every change the request would land, using the effective ranks of its ready layers.
A ready upper layer lends its rank to each open lower layer it still needs, even if the lower layer was requested alone.
The window recomputes this on each pass.
A stale, unread, or broken stack does not lend rank.
A failed stack read does not establish a trunk for a pull request based on another branch.
Only a selected in-repository branch defines each lower layer.
Members of a valid stack do not hold one another.
Every verdict is `completed`:

| Verdict | Conclusion | Title |
| --- | --- | --- |
| Free | success | `No ready pull request of higher delivery rank conflicts with #<n>` |
| Queued | success | `In the merge queue: #<n> lands` |
| Conflicts with the default branch | success | `#<n> conflicts with <default branch>: GitHub holds it until <default branch> is merged in` |
| Merge group | success | `Merge group: the queued pull requests land` |
| Held | failure | `Held by #<q>[, #<q2>...]` |
| Not judged | failure | `Not judged: <the first fact not read>` |

A fact not read can be an issue link no read decided (`the Dispatch issue of #<n>`, never treated as no issue), `the delivery rank of #<n>`, `the state of #<n> at <sha7>`, `the reviews of #<n>`, `the checks of #<n> at <sha7>`, `the queue of #<n>`, a holder's readiness (`the state of #<q>`), `the stack of #<n>`, `the approval carry of #<n>`, a conflict the worker did not answer (`the conflict of #<x> with #<q>`), or GitHub itself.
None of these justifies a new success.
A stale stack says `the stack of #<n>, not up to date`.
The summary has a line per pull request at the head, with its rank and its readiness (`approved at <sha7>` or `queued`), and a held line names each holder, its rank, its readiness and the files git names; it holds 60,000 bytes at most.

A head whose conclusion or title changes gets a new run, and one whose summary alone changes has its run patched, so the CI settlement that wakes a Legion merger comes only when the verdict does.
A temporary patch failure retains the run; only an answer that the run is gone permits its replacement.
`merge_window_verdicts` keeps the run each head was last given, written only once GitHub has answered; a row of a head the window no longer judges goes after seven days.
Create and patch attempts share limits of 60 per rolling minute and 400 per rolling hour across every repository and replica on one App installation.
Reservations are atomic in Postgres; refused requests count, but requests held locally before sending do not.
Failures post first, and deferred writes wait until both limits allow them.
Each pass of the evaluator logs one line for each repository it may call GitHub for (`dispatch: merge window pass`), and its `requests` field counts that repository's GitHub requests as the reconcile pass counts its own (above): by method and endpoint template, configured repository, App installation ID, and HTTP status.
It counts the token mints, the App identity read, the check-run reads and the check-run writes, including a write GitHub refused.
A pass whose check-token mint fails logs the line too, with every other count zero and the requests the mint made.
An App without Checks write is tried again every minute, so these lines show what those tries cost.
The evaluator asks for a token restricted to the configured repository and Checks write.
Without that grant it posts nothing and logs one error per repository until it can mint the token.
The conflict worker receives a separate token restricted to the repository and Contents read.
The ordinary Dispatch client continues to mint only read tokens.

The production App needs Checks write and, for merge-group deliveries, Merge queues read and the `merge_group` event.
The deployment and GitHub ruleset stay unchanged until those changes are approved for the App and installations that will run the window.
GitHub holds each merge-group commit to every required check for 180 minutes (the ruleset's `check_response_timeout_minutes`), so once the check is required a Dispatch down that long fails every merge group; a merge group's success needs no read and no worker.
Until a ruleset requires `merge-window`, the window runs in shadow: its runs show on every approved pull request and hold nothing.

