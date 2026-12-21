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
The cap applies only while the recorded base-branch required checks include the exact name `merge-window`.
Otherwise the effective cap is 0: it holds no ready pull request and plans no tail removal, even above the configured cap.
Conflict, delivery-rank and unread-fact holds still apply.
Changing that requirement takes effect at the next evaluation of the recorded rules, without a cap-setting change.
A repository with no entry has no cap, and the window judges it as it did before the cap.
Dispatch refuses to start on any other entry, naming the setting and the entry.
The value is read at boot, so a new value takes effect at the evaluator's first pass after the restart that reads it, with no change of code.

The window reads GitHub readiness for every configured repository. It does not configure a
separate approval source. Only the check the active route publishes, from its own App, is
exempt from admission. The GitHub rules still apply when a pull request enters the queue or merges.

Roll the listener before Dispatch.
The listener's pull request payload carries `draft`, `stack_read` and the pull request's stack (`stack_number`, `stack_base_ref`, `stack_position`, `stack_size`), and it publishes each merge group GitHub asks checks of or destroys on `notifications.github.<owner>.<repo>.merge_group`.
A payload of an older listener carries no `draft` and no `stack_read`: Dispatch then keeps the pull request's state unread and its stack as it was until the reconcile reads them.
With the window off, or for a repository outside it, the delivery intake does not decode a review or a checks settlement (`intakeKey`), so neither holds one of its in-flight slots.
It decodes a merge group of a repository that `DISPATCH_MERGE_WINDOW_REPOS` or `DISPATCH_MERGE_GROUP_CANCELS` names [Merge-group cancel](/legion/dispatch/server/merge-group-cancel/), and records the window's facts of a merge group only for a repository of the window.

Three prerequisites come before a repository is named in `DISPATCH_MERGE_WINDOW_REPOS`:

- GitHub sends `merge_group` only to an App that holds Merge queues read and subscribes to the event.
  Until the deployed App has that grant and subscription, merge groups come only from the reconcile's queue read.

- The `gh` runs below use its configured credential, not necessarily Dispatch's deployed App credential.
  Before enabling a repository, use the deployed App's installation token to verify that it
  can read `mergeQueue`, `stack`, `reviewDecision`, effective branch rules and check rollups.

- Grant the App Checks write for that repository, so the evaluator can post the `merge-window` check run.

The window does not read review votes, CODEOWNERS, changed files or team members for
admission. The storage for the previous reader stays available for rollback.

`pull_request_heads` records the current head and branches.
`pull_request_window_facts` holds draft, fork, stack, queue and closed-head facts, and
`github_readiness` holds GitHub's observation of head, base, rules, checks and conflict state.
The evaluator's input uses that observed conflict state, not the ordinary mergeability answer retained for rollback.
`pull_request_window_checks` holds checks by pull request and head, including a settlement received before its push.
`merge_window_repositories` holds the default branch and its head, effective rules, and the
last complete readiness sweep's start (`github_readiness_complete_at`).
`merge_window_merge_groups` holds each merge group until it is destroyed and the webhook replay period has passed.
A queue read supplies only fallback group metadata; a later GitHub event replaces that fallback, and neither another event nor another queue read replaces already recorded GitHub metadata (`delivery.recordWindowMergeGroup`).
[`TestedBases`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/tested_bases.go) accepts the event's base, not the queue fallback.
A queue read marks a group destroyed if no entry heads it and its record is more than an hour old.
This has the same effect as GitHub's destroyed event.
A headless entry prevents this prune unless it is `QUEUED` or `UNMERGEABLE` with a read pull request.
Other headless states, including unknown states, and headless incomplete entries still keep groups open.
A present head is always recorded and protected.
`merge_window_queues` holds each repository's merge queue as the last read of it found it, front first: each entry's pull request and head, its place and its state as GitHub numbers and names them, its head commit where GitHub builds it a merge group, and whether a client put it in against a held verdict, the check the window posted at that head a failure when a read first found the entry there.
An event that changes the observed head, target base, review decision or applicable check
can invalidate readiness. The targeted reader repairs those observations without waiting for
the next repository census.
A queue read that changes which pull requests are queued notifies through the rows it writes in the others, but a write of the queue record alone, as a refresh's queue read makes, wakes no evaluator: its effect waits for the next timed pass, at most `PassInterval` later, while a complete read wakes the evaluator through its write of `merge_window_repositories`.
An older pull request event does not replace head, draft, fork or stack observations.
A queue move, and a push to a pull request queued or waiting for a queue read, requests a new queue read without asserting membership; a queue read writes only the rows whose queue place it changes.
The evaluator and queue tail reader use a read-only REPEATABLE READ transaction. A confirmed
queue entry retains its queued protection while other facts are unread.
The last observed membership stays unread until a queue read answers it at the current head.
The listener's CI record and settlements share one ordering rule: the newest run of each check, the generation for equal attempts, and the creation time for statuses.
A sparse record preserves failed checks it omits.
A push moves the recorded base only from the commit it extends.
A stack's chain of base branches steps onto no fork's pull request, since a fork's head branch can share a layer's name.

GitHub's events keep the window's state ([`window_apply.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_apply.go)).
The window reads GitHub's body where an envelope carries one (`githubbody.PullRequestOf`, `ReviewOf`, `PushOf`) and the capped payload where it carries none.
Each event's write is one transaction with its delivery's `merge_window` row of `applied_deliveries` and its repository's stream position (`merge_window_event_positions`), and the delivery intake acknowledges the event only after it commits, so a boot resumes at the first event the stored state does not hold.
A write that fails is handed back, under the head write's cap, and past it parked: its pull request owes one read (`merge_window_repairs`).
A marker (a body too large for one message), GitHub's Event Streams `merge_conflict`, and a review or checks settlement at a head the window does not hold each owe one read of the pull request they name.
A repair pass stamps the ordinary census clock (`read_at`) only when the delivery durable
has applied its window events and the repository's outstanding reads have completed.
That clock does not renew readiness coverage.
The merge window reconcile runs a repair pass at start and every five minutes, with a four-minute deadline for the whole pass (`WindowReconcile.Repair`).
It starts with the repository whose last first turn was longest ago, or one never first, in configuration order.
It records each attempt and the first turn in `merge_window_reconcile_attempts` before starting its read.
Replicas share the rotation across lease handoffs; a repository started near the deadline still gets a first turn on a later pass, and one the deadline leaves unstarted is a failure of the pass, logged as not started.
For each repository the repair pass reads the merge queue, which also answers the default branch and its head, and the default branch's rules. These reads can find a lost push or policy change.
It then reads directly up to 40 open pull requests that owe a repair. It takes the oldest
debt first and repairs the current head and stack facts. The readiness event reader has
its own lease and pacing.
A repair stamps it only where every read the repository owed was made as well.
A complete read that leaves an open pull request with no mergeable answer, GitHub still computing the merges after a base move, owes another complete read at the next pass, up to three more at that base (`windowUnknownReads`; `merge_window_repositories.mergeable_unknown_reads` counts the run for `mergeable_unknown_base`, so a new base move begins a run of its own): one measurement on agent-infra read 87 of 100 open pull requests `UNKNOWN` 12 seconds after a push to main, and none 78 seconds after it.
Only a pull request that read answered itself counts (its `mergeable_read_at` at or after the read's start): one the list records nothing of, unapproved outside a merge-bot repository or pushed since, keeps no answer however many complete reads come.

Each pull request owes a mergeability read when an event leaves the window with no answer at its head and base branch: a push to it, its opening, a retarget, or any event of one no read has answered (`merge_window_repairs`, reason `mergeable`).
The next repair pass reads it, one direct read; an answer of `UNKNOWN`, while GitHub computes, keeps the debt for the pass after.
A push that moves the base is different: the window keys each answer by head and base branch name, so every answer it holds was GitHub's at the old base.
Such a push records `base_moved_at`, and the next pass reads the repository whole; its list answers every open pull request's `mergeable` in the pages it already reads, which costs less than one direct read each.
A base the queue read finds moved with no push event the window applied, a lost push, reads the repository whole in the pass that finds it.

A repository is read whole at its cold start: when no complete read of it is recorded (`merge_window_repositories.complete_read_at`), or when a gap of the window's events was recorded after its last complete read began (`merge_window_event_gaps`).
It is also read whole by the slow reconcile, once an hour: at the repair pass twelve periods after its last complete read (`merge_window_repositories.repair_passes`), or at the first pass more than an hour after it by the database's clock, where passes were missed.
A gap is recorded where events may have been lost before the window applied them: the delivery durable created at the stream's next message with no start of its own while the window holds positions, the stream created again (its identity, `bus.StreamIDMetadataKey`, changed), the durable not caught up for the stream's MaxAge less an hour, a malformed or undecodable envelope of the repository, and a fall of the delivery durable's `NumPending` between two first deliveries by more than the one delivery takes.
Only a delivery lowers that count by one and only a stored message raises it, so a larger fall means messages left the stream before their delivery: a purge, an expiry or a loss (`intakeDelivery.checkMissed`).
A purge while no intake runs, or one that as many new messages mask between two deliveries, shows no fall; the slow reconcile bounds it.
A failed HTTP delivery never reaches the stream; Dispatch's webhook redelivery sweep has GitHub send it again, and the window applies it then.
A lost event that leaves no other evidence, a dismissal or request for changes, a draft flip, a retarget or stack change, a close, or an `opened` of a pull request no other event names, is caught by a gap where one is recorded, and otherwise by the slow reconcile, so no lost event leaves a pull request's state wrong longer than an hour.
The ordinary census lists 100 open pull requests per page without check rollups.
The readiness sweep separately enumerates open pull requests and their queue coverage.
It expands check rollups for candidates, including extra pages where necessary. An explicit
`UNKNOWN` covers its pull request but is not a positive conflict result.
For an unchanged, complete short page of branch rules, Dispatch reuses the decoded rules only after an authenticated `304 Not Modified` for the same repository, branch and installation.
It reads paginated rules in full.
A failed read does not refresh the stored rule facts.
A pass due while the lease is held elsewhere, by a sibling's refresh say, stays owed: it is tried again about two seconds later, with no refresh of this process in between, until it runs or another process's pass serves those five minutes.
A refresh notification (`delivery.MergeWindowRefreshChannel`) wakes one refresh (`WindowReconcile.Refresh`), at least two seconds after the last read began, under the same lease, deadline and pacing as a repair pass.
The ordinary refresh reads queue moves and up to 20 due attribution repairs, oldest first.
A read failure, missing page or incomplete alias leaves readiness coverage unchanged.
The repair passes, cold starts and ordinary refreshes share their original reconcile lease. A separate bounded reader takes pull requests whose GitHub observations an event invalidated, so a delayed repository list does not stop that work.
A queue read answers every queue move recorded before it began, and a move recorded during it leaves another read due; a failed queue read is not repeated before the next repair pass, or before GitHub's own wait after a rate limit.
The list comes directly from GitHub, not from its search index.
An open pull request gets a head row if none exists.
If the stored head, head branch or base differs from the current read, the window refreshes the row through `Attributor.freshPullRequestHead`, on the window's clock (`WindowReconcile.headRow`).
In a repository whose merge bot mode is not `off`, it also refreshes an open pull request, draft or not, whose body claim is not current at its head and update time.
If that refresh fails, the window owes a retry and reads the rank as unread only where the stored row still differs from its read or holds no current claim: a claim that an event stored while the refresh was in flight stands.
An exact external link decides the issue without reading the body.
Otherwise an agreeing row needs no GitHub read for attribution.
If an issue link already owes a read, that read repairs the row instead.
An incomplete attribution read leaves the rank unread and records the retry with the head row.
A pass takes old retries before repairs can add new ones, so it does not retry a failed repair in the same pass.
A repair that fails while the head row and the facts hold different heads marks the pull request's state unread, with that failure as its reason (`WindowReconcile.headRow`).
The reason stands, in every write of the facts a later pass makes, until a repair succeeds or the head row agrees with a read, also through a pass that leaves the repair to a read an issue link owes; the same failure on a later pass writes nothing.
If GitHub answers that a lower layer is closed or merged, the window omits it from the stack even when the attribution read cannot repair its open row.
This observation does not record a merge or change issue attribution.
An authoritative open read or a newer event that says the pull request is open clears it.
An issue write that adds or removes a link to a pull request leaves its head row unread after its commit (`Attributor.LeaveLinkedHeadsUnread`), for the delivery reconcile.
For a repository the window serves, `Attributor.QueueLinkedReads` records a new pending generation in the issue write's transaction and wakes the refresh and evaluator at commit.
It records the change even if the first pull request head is not yet visible.
A pending read without a head uses no GitHub requests or places in the refresh batch.
A head repair that makes the pull request readable wakes its pending refresh.
That statement reads the head rows without a lock and locks only its own rows, last in the write's batch, so the issue write takes no head row and no owner for it, and a head write that holds the pull request's row does not hold the issue write.
A process that dies after the commit leaves the read owed, and the window's repair pass, at its start and every five minutes under its lease, reads it with no notification.
A repository the window does not run for, one it read before included, and a process whose window is off owe no such read and wake nothing; the delivery reconcile reads those rows.
The process and its API each hold that one list (`Attributor.WithMergeWindow`, `api.DepsInput.MergeWindowRepos`).
A repair pass, a cold start or a refresh reads at most 20 owed attributions per repository, oldest first.
The window owes a read after an issue link changes or a head repair cannot finish attribution.
Other unread heads remain the delivery reconcile's responsibility.
The head row stores none of the other facts the attribution reads (the body, the commit messages, the head repository), so that one read of the pull request applies the link, at the refresh the link wakes rather than at the delivery reconcile's next pass; until it does, the row keeps the issue of its last read for the results and the delivery timeline.
While the read is owed, the window says `Not judged: the Dispatch issue of #<n>` where it needs that issue's rank.
The window posts no new success from that rank, and a queued pull request keeps its queued verdict.
Stamping a head row as checked does not settle an owed read.
A read deletes the owed row only where it still holds the generation the read selected, and wakes the evaluator in the same statement, also where the issue did not change: each link change writes a newer generation, so a change made during the read keeps its own read owed.
A read GitHub refuses puts the owed row a minute ahead with its generation (`windowLinkRetryAfter`), so no refresh asks for it again before then and the next repair pass asks for it once; a new link change brings it back to now; a rate limit or the deadline leaves it as it is.
A response that supplies no attribution or omits a required input, such as unread commit messages, leaves the read owed.
Only a read that completes attribution settles it.
If a refused head lookup stamps an open head without an issue, the same write marks its attribution pending for the window.
The delivery reconcile keeps its stamp.
A targeted refresh waits until the retry is due.
A merged pull request's pending entry ends without reading GitHub.
A repair pass or a cold start parks an entry for a closed but unmerged or not-yet-seen pull request without spending a request or a batch place, and the next head write that stores it as open or merged makes the entry due again.
The head write and the pass take the same transaction advisory lock for the pull request before they change its pending read.
If the head write commits first, the pass sees the open or merged head and does not park the entry.
A refresh whose attribution a later link change overtook before its write leaves the head row unread again and owes the window one more read (`leaveUnreadIfOvertaken`).
GraphQL's `stack` field supplies stack membership.
A refused stack field marks the stack unread.
GraphQL's `mergeable` field supplies GitHub's conflict answer in the same read, under the same write fence.
`CONFLICTING` records the answered head and base branch.
`MERGEABLE` records an affirmative pair and clears the conflict.
An `UNKNOWN`, null or absent answer clears that affirmative pair but retains the last conflict while GitHub computes the next answer.
Only a pair matching the head row's current head and base applies.
A push or retarget therefore does not reuse a conflict from a different pair.
The independent readiness sweep records GitHub's review decision, effective review and check rules, check results with their App, and conflict state for an observed head and target base.
It reads the complete merge queue and lists every open pull request.
It reads the default branch's effective rules once and asks for check rollups in batches of 20, only for possible candidates whose trunk is that branch.
For a native stack, the trunk can be the default branch even when the pull request's immediate base is another branch.
Other pull requests count toward coverage without a rules or rollup read.
A review dismissal leaves approval unread until GitHub reports the named review dismissed and confirms the aggregate for the observed head.
A ruleset event leaves the rules unread until the default branch's rules reflect the delivered policy.
A status or check-run event can leave a required check unread before the combined check result settles.
That invalidation applies to the observed head or validated test merge, and a check run from an App other than the one required by the rule does not replace its result.
Check events on a pull request already known not to be a candidate do not start a repair.
Before the first observation, the last recorded default-branch rules can filter check events for a pull request targeting that branch, if no ruleset event has arrived.
When an observed candidate's rules become unread, the window keeps check events without starting another repair.
It discards events for checks not required by the new rules only after those rules are verified.
Status, ruleset and check-run deliveries use the Dispatch intake's explicit `notifications.github.<owner>.<repo>.readiness` subject, not the repository authority subject.
It starts at most once per five-minute period and allows six minutes and 30 seconds per repository.
The coverage clock records the start of the last sweep that covered every subject and
read the queue. A missing page is not coverage. An explicit `UNKNOWN` covers its pull
request but is not a positive conflict result. The sweep logs subject, candidate and rule
counts, GitHub call time, elapsed time and completion.

A result on GitHub's test merge counts only for the current head and base. The listener's
CI record still supplies evidence for Dispatch issue results, staging and settlement.
It supplies no separate eligibility vote.

A queue read failure keeps the last known membership unread and leaves the request pending.
A partial queue response establishes only the entries it identifies.
Another read repairs the unread entries.
Other failed reads leave `read_at` unchanged.
An ordinary census error keeps its unread reason on the affected pull request. The reader
does not treat a refused or missing response as a clean observation.
A rate limit, the pass's deadline or a cancellation stops the list or the direct reads at once.
One repository's failed read, a rate limit's included, does not stop the next one's: GitHub budgets each installation of the App apart, its GraphQL points as well as its REST calls, so a limit met on one repository's installation leaves another installation's repository to be read, and a repository on the limited installation has its reads held by the [shared ledger](/legion/dispatch/server/processes/#running-more-than-one-process) before any is sent (`github_rate_limits`).
The pass's error names each repository whose read failed, and only the pass's deadline or a cancellation ends it.

Window queries and a process's first [CI-reconcile rollup queries](/legion/dispatch/server/ci-reconcile/) share the App's GraphQL processing allowance with delivery's search and other reads.
`delivery.WindowGraphQLTimePerMinute` and [`cireconcile.RollupGraphQLTimePerMinute`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/cireconcile/start.go) own their separate pacing shares; `githubapp.GraphQLWait` spaces the queries.
A query without a mutation costs one point of GitHub's secondary limit of 2,000 a minute.
The ordinary census uses a shallow listing. The readiness sweep accounts for its own
check-rollup and effective-rules reads separately.
An installation has 5,000 primary points an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).
Each pass logs its queries, points, open pull request list pages (`open_pages`), GitHub time, waits, unread facts, and wall time (`dispatch: merge window reconcile pass`).
It also logs each attempted repository's completion, stage, error and wall time as `dispatch: merge window repository read`.
GitHub read errors name the stage and the call or pacing wait that was cut short.
It counts head lookups GitHub answered separately: missing heads (`heads_written`), mismatched heads or branches (`heads_repaired`), and completed owed attribution reads (`heads_read`); a lookup GitHub refused counts in none of them.
Each pass and each refresh also logs one WARN line for each pull request a read left a fact of unread (`dispatch: merge window reconcile: a pull request's facts are left unread`): the repository, the number, and under `unread` each fact with the whole answer that left it so, GitHub's own or the read's failure (`WindowReconcile.logUnread`).
The `requests` field in each pass and refresh log counts HTTP attempts by method and endpoint template, configured repository, App installation ID, and HTTP status.
It includes retries, attribution reads, installation lookups, and token mints.
An empty installation ID means the client did not know it, and status `0` means the attempt received no HTTP response.

### The `merge-window` check run

The evaluator posts the window's check on open merge-group commits and on queued,
GitHub-reviewed, or unread pull request heads that may land on the default branch.
In a repository whose bot mode is not `off`, it publishes a verdict for each open,
non-draft pull request, including a pull request without a Dispatch issue.
It runs once at start, after each write of the window's facts (`dispatch_merge_window`, which an issue link's mark that owes the window a read, and the end of that read, also notify) and each event commit (`dispatch_events`, which carries a change of a priority, a board rank or an issue link), two seconds apart at least, and five minutes after a pass at most (`mergewindow.PassInterval`); a pass is also due at the moment a repository turns unread and the window gives way on it (below).
Each statement that inserts rows into the decision journal (`merge_window_events`, below) notifies `dispatch_merge_window`, so the start or end of a merge-bot group, which writes its journal rows directly, wakes it too.
A change of an issue's results, plan, acceptance runs or design gates wakes it through `merge_window_dispatch_changes`: the change's own trigger writes a record there where the window has read a repository, that insert notifies `dispatch_merge_window`, and the evaluator's next pass takes every record and turns it into a journal row for each open pull request it touches (`merge_window_journal_claimed_dispatch_changes`, which takes the pull requests of a repository whose merge bot reads claims by those claims), so a record that touches none leaves no row.
A pass reads each repository's snapshot (`delivery.Attributor.LoadWindowSnapshot`, in one read-only REPEATABLE READ transaction, so the facts and the queue record it reads are one snapshot of the database) before judging heads.
For a repository whose merge bot mode is not `off`, that read takes every open pull request that is not a draft (`delivery.Attributor.LoadEveryWindowSnapshot`), and the pass adds the merge bot's facts of the repository (`mergebot.View`): the members of its groups in flight, the heads it excluded and each pull request's revision of its issue's results, plan, acceptance runs and design gates, and of the open pull requests the gate places for that issue by explicit claims, all part of the completed input.
The bot and the window use the issue whose external link is the pull request's own URL.
If no issue links the pull request, they use the issue named on a standalone `Dispatch: KEY` line in its body.
An issue mentioned elsewhere does not count.
If neither source names an issue, the pull request has no issue rank and the bot reads no issue checks or acceptance for it.
If a declaration names an issue Dispatch confirms does not exist, the bot leaves that pull request out without holding any other pull request.
A failed issue read leaves the rank unread.
Each read of a declaration records whether the head branch is in the pull request's own repository; a pull request event that names no head repository leaves the declaration unread until the window reads the pull request.
An event of an issue's conversation, delivery or people's state (an ask, a comment, a message, a thread, a claim, among others) moves no revision.
A change of the open pull requests the gate places for the issue moves it, though such a change writes no event: another pull request's `Dispatch:` line that names or stops naming the issue, a declaration that goes unread or is read again, or an owed link read.
There a pull request holds others by its rank only while the bot would take it at its current head, and a member of a group in flight holds a conflicting pull request at any rank; the view keeps each such answer that read every fact while the pull request's facts, its base, its repository's rules and its issue's revision stay as they were (`mergebot.TakeCache`).
A fact of the bot's that the pass cannot read, an issue's results or design gate whose read failed among them, makes each verdict it could change not judged.
It then asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow.Evaluate`), and posts changed verdicts.
The evaluator also hands a judged snapshot and its evaluation to the configured [print-only merge bot](/legion/dispatch/merge-bot/).
The hook keeps them without I/O; the bot's separate loop reads GitHub and records proposals and outcomes outside the evaluator's lease.
Worker reads share a five-minute deadline.
Answered questions are reused while their commits remain relevant; transient failures retry with a delay of five seconds to one minute, and deterministic stale stacks wait for changed inputs.
Outside a confirmed queue place, the window reads GitHub's review decision, effective
required checks, and conflict result. `APPROVED` passes the review condition.
`REVIEW_REQUIRED` and `CHANGES_REQUESTED` do not. An explicit null passes only when the
effective rule requires no general approval, and it never proves code-owner approval.

Every App named by a required check's rules needs a passing run. A same-name commit
status or a run from another App does not satisfy a pin. For an unpinned context, each
source's latest result must pass. An optional check does not block a pull request.
On a native queue route, the window omits the exact context its App publishes:
`merge-window` before the writer rename, `Legion merge order` after it. On the bot
route, it omits only `merge-bot` from that bot's App. GitHub still enforces its rules.

A confirmed queue entry keeps its `Queued` readiness. A head with stale or unread
readiness facts gains no new hold or slot.

The conflict worker returns both `forward_merge_only` and `base_merges_only` for each pair it is asked about; the window asks it about no approval, and the merge bot reads the answers for an owner's acceptance and for a person's order.
The former accepts only clean base merges with their clean trees; the latter accepts every two-parent base merge whatever tree it records: a clean merge, a conflict resolution, or a merge that adds another edit.
A two-parent commit beside a base commit the branch already holds brings nothing in, and both fields accept it only where it records the branch's own tree, so it hides no edit.

An unchanged completed input repeats no worker work.
Immutable conflict answers remain cached.

The completed input is shared in Postgres under the evaluator's lease.
A changed pass invalidates it before posting, and only a complete pass restores it, so a partial pass or another replica cannot skip a stale verdict.
It is the input of one build: the commit the image build stamps (`buildversion.ConnectionBuild`), the version of the verdict rules and the conflict method's version, so a new release judges each repository once again, and writes only the verdicts that change.
While replicas of two releases share the lease, a pass of one release after a pass of the other judges again.
A conflict answer of another method than this build's (`conflicts.MethodVersion`) is no answer, and before a repository's first complete read, which gives the base, the worker is asked nothing.

A pull request waits while its merge would add a conflict to a ready pull request of higher delivery rank: its issue's effective rank in Dispatch's one board-rank order across projects, in which an issue's priority orders nothing (`compareEffective`); two different issues that share an effective rank hold neither the other, and a pull request with no issue ranks lowest.
Outside the merge queue, a pull request with `CONFLICTING` at its current head and base is not ready.
Its approvals do not make it a holder.
A pull request whose read queue place matches its head stays ready and retains its hold.
A pull request's issue is the one its attribution names.
Only when a read decided that attribution names none, and no link read is owed, can an external link supply the issue.
The link must name the pull request's own URL.
Dispatch compares URLs without case.
If several issues link it, the first issue key in byte order supplies the rank.
This lets an issue link a pull request in a second repository without changing attribution's repository rule.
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

A configured queue cap adds one more rule, after every other one, only while the base branch requires `merge-window`.
A pull request that every other rule frees takes a place in the merge queue, and the queue has as many places as its cap leaves beside the entries its last read found: every entry counts, one a client put in against a held verdict and one GitHub names no pull request for included.
Some places are taken first, since the cap cannot hold their checks: a pull request whose queue place waits for a read after a move of it, and that the recorded queue does not name, is on its way in and may already be in the queue, so it keeps its verdict and takes a place, as does each pull request every other rule frees at its head; and a pull request at the head of a queued one takes a place.
Each of them is logged by its head's verdict: where another pull request at that head is held or not judged, the head's check is a failure, and the log says so.
A pull request the recorded queue names whose move waits for a read, a dequeue or an ejection, a late delivery of an enqueue the read already found, or a re-enqueue after a push, keeps the run published at its head until the queue read answers, but only where a run is published at that head, the head's own verdict is one the cap alone decides (free, a wait for the cap or a wait for a layer below it, never held or not judged), and the queue record and GitHub's facts are read.
While it keeps the run, the window posts nothing there, not even its summary, the cap neither frees it nor makes it wait, its entry counts against the cap as the record says, and a layer above it in its stack takes it as queued.
Otherwise its head gets the window's own verdict: a conflict holds it, a head pushed since with no run gets its verdict at once, and with the queue record or GitHub not read it is Not judged, as every pull request is then, until the window gives way (below).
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
| Gives way | success | `Could not judge, holds nothing: GitHub not read since <time>` |
| Waiting for the queue cap | failure | `Waiting for the queue cap: #<n> waits for a place in a queue capped at <cap>` |
| Waiting for a layer below it | failure | `Waiting for #<lower>, a layer below it, to enter first` |

A fact not read can be the head or target base, GitHub's review decision, conflict result
or required-check evidence, a queue place, an issue link, delivery rank or a direct issue
result. An unread issue link is not evidence that the pull request has no issue.
None of these justifies a new success.
A fact not read of a pull request of any rank that may land on the default branch is named the same way in the verdict of each pull request it may hold, and such a pull request with no head is named `the state of #<q>` (`unreadFact`).
An unread queue place is unread readiness too. An unread queue record says `the merge queue of <repo>`.
Each line that names a fact names after it, in parentheses and cut at 200 characters, the answer of the read that left it unread, GitHub's own or the read's failure (`pull_request_window_facts.unread_causes`), where one is recorded: a read that found no CI record of the head names `no CI record of the head`, and a fact unread because no read has given it yet, such as checks no read has reached or a queue move that waits for its read, names no answer (`unreadText`); the title names the fact alone.
A stale stack says `the stack of #<n>, not up to date`.
The window gives way when `merge_window_repositories.github_readiness_complete_at` is more
than 15 minutes old (`mergewindow.GitHubReadBound`). It then gives way on non-queued heads,
subject to the merge bot's rules for its own route. The summary starts with
`GitHub not read since <time>`. Only a complete sweep resets the clock, using its start time.
An ordinary census or targeted refresh does not reset it.

Before any complete read, the window instead uses persistent `merge_window_passes.watched_at` (`mergewindow.GiveWayUnreadSince`).
The first evaluator write that inserts the repository's pass row stores that pass's watched time, and no later write changes it.
Heads that need repository facts remain `Not judged: GitHub not read yet` until `watched_at` is more than 15 minutes old.
Within that bound, startup posts no success that its first complete read would withdraw.
The give-way title names the last complete readiness sweep's start, or `watched_at` before any complete sweep.
No event marks the moment either time turns more than 15 minutes old, so each pass before it answers that moment as its next pass, whether it judged the repository or skipped its unchanged input, and the window gives way at the bound, not at the next five-minute pass.

Each head the window would hold gets a success whose title and line say it could not judge and why.
No hold applies meanwhile, including a queued pull request's hold, and no head waits for the queue cap.
A queued pull request keeps its queued success, and a merge group lands.
The window asks the worker no conflict question.

An evaluator must run and reach its database and GitHub to replace an existing failure with that success.
While all Dispatch processes are down, the existing check stays.
After a complete sweep within the bound, the window judges each head again.
A hold and any wait for a place apply again. No retained queue entry is removed.
The Legion merger merges on that success (`packages/daemon/internal/prompts/roles/merger.md`, step 1).
The summary names each pull request's rank and readiness, and a held verdict names its
holders and the conflicting files. A group member in flight is identified as such.
Unread readiness says `<fact> not read`.
Otherwise it says `not ready`, with the refusal reason when one exists.
For example: `not ready: GitHub answers that #<n> at <sha7> conflicts with <base>`.
A queue-cap wait line names the queue's length and cap, and how many pull requests wait above it.
That number includes pull requests that are not ready.
The line also names the places taken first and each pull request that holds one.
It names the places given to heads above it in the pass, and the places its own head needs.
The sum of the queue's length and these three place counts is more than the cap, unless another pull request waits above it.
The count waiting above includes each pull request that waits for the cap before it.
It also includes each layer that waits for layers below it that each wait for the cap or are so counted.
That layer takes a place right after them.
A layer that waits for a layer below it that cannot be freed in the pass, one with no approval for instance, or that is Not judged, takes no next place and is left out of the count.
A line of a pull request that waits for a layer below it names that layer and that the pull request cannot enter the queue before it, and no number that moves as the queue does, so the queue's moves patch nothing of it.

A head whose conclusion changes, whose posted run is not confirmed, or that has no posted run gets a new run.
A change to the title or summary alone patches the confirmed run's title and summary, which the posted verdict's row then keeps.
So a change of the holders the title names makes no new run, and the CI settlement that wakes a Legion merger comes only when the verdict does.
A head where every pull request gives way gets no patch of its summary alone: that summary names each conflict question the window could not ask and the latest answer of each unread fact, so while GitHub is unread every pull request that comes, goes or changes rewrites it at each such head, and the run's conclusion and title, which are what a merge reads, stay.
A new title still patches such a run, and so does a posted verdict's row whose summary is not known, after a patch whose answer was lost.
Each run the window creates logs `dispatch: merge window: create a check run` with the head, the run's id and its reason.
[`createReason`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/evaluator.go) defines those reasons.
The title of a wait for the queue cap names no number that moves as the queue does.
A wait's summary can change with the queue's length, places taken first, places given, places needed or count waiting above.
The window patches that summary while the head's conclusion and title stay the same.
A change of the pull requests at a head can change both its places needed and its title.
A new title with the same conclusion is patched too, on a confirmed run, as above.
Within a pass, the window posts every repository's new runs before any patch: each installation's new runs as soon as its repositories are judged, in the one order below, then every repository's patches, every patch but those of a wait's numbers first, failures first (a hold, a wait for a layer below it, and a queue stay's patch whatever the title of the run it keeps, all on the whole of each limit), then the patches of a wait's numbers, the head whose run was posted longest ago first across the repositories.
A patch of a wait's numbers reserves an attempt only while the installation's attempts of the last minute are fewer than 30 and of the last hour fewer than 240, half of each limit below, so new runs always keep at least half of each limit and post first in a pass; a patch the half refuses waits, as any refused post does, until an attempt frees.
While the half and the limits allow, waiting heads' numbers refresh stalest first across the repositories, at no more than 240 patches an hour; when new runs alone fill a limit, as when every head is posted again after a deploy, the numbers wait and the titles stay right.
A temporary patch failure retains the run; the window forgets it when GitHub says it is gone, or when a 403 `Invalid app_id` is followed by a read that proves another App owns it.
`merge_window_verdicts` keeps the run each head was last given, written only once GitHub has answered or once a read finds the run of a create whose answer was lost or came back to a pass that had lost its lease (below); a row of a head the window no longer judges goes after seven days.
GitHub's check-run API takes no idempotency key, so each create sends `external_id` `<head>:<attempt>`, where `<attempt>` is the id of the attempt's row in `merge_window_post_attempts`.
A create whose answer was lost (no answer, one that cannot be read, a 5xx, or a 408, which says GitHub could not answer in time) leaves its attempt unresolved, and the window's next read of that head's runs looks for that `external_id` before it plans anything for the head.
The run found is that attempt's, and where it is GitHub's latest run at the head, it becomes the head's posted run, so the pass patches it rather than make a second run of the same verdict.
A pass that loses its lease while GitHub answers its create records the run's id as the attempt's receipt in place of the head's posted run; where the next read of the head finds that run GitHub's latest, with no run of the App above it, the run becomes the head's posted run the same way.
A create of a success holds its head from before it is sent until 75 seconds after its reservation (`mergewindow.createHeld`: the minute its send may last, the ten seconds GitHub works on a request at most, and five of room for clocks), the longest it can still become a run, so a pass that a rolling update or a lost lease cuts off during the create leaves the hold behind.
An answer ends the hold, and where the answer was lost, the hold moves to 15 seconds after it (`mergewindow.createLands`).
While a hold lasts, the head gets no new success, so a second success does not race GitHub's work on the first; a failure still posts at once.
The attempt's `success_held_until` holds that time, apart from `observe_after`, which schedules the head's next read and which the head's absence and a retry rewrite.
A head's absence from the judged heads keeps the hold, so a head that comes back is held for what is left of it; a lost failure holds no success there or anywhere else.
A run a read adopts while a hold lasts becomes the posted run unconfirmed, since the held create can still land above it, so a failure verdict posts again at once rather than leave the held success to become GitHub's latest.
A hold ends at its time, but the head's success waits as well for the head's next complete read, since only a read can show the lost create's run absent.
That read is due when the hold ends, also where another lost write at the head brought a read during the hold: that read leaves the head unread for its pass and keeps the holding create's next read at the hold's end, so the success waits for its hold alone.
The window logs each run it finds as `dispatch: merge window: found the run of a lost create`, with `repository`, `head`, `attempt`, `check_run` and `adopted`, whether the run became the head's posted run.
A create or a patch is sent only until a minute after its attempt's reservation (`mergewindow.postSendBy`): the client sends nothing of it later, and GitHub ends its work on a request within ten seconds, as it documents.
A complete read of the head that starts two minutes or more after an attempt's reservation (`postSettled`) settles that attempt where the attempt is due at that pass: a create whose `external_id` the read does not list is taken as having made no run, which the window logs as `dispatch: merge window: a lost create made no run, unless an older build sent it`, with `repository`, `head` and `attempt` (a create of a build before `<head>:<attempt>` carried the head alone, so no read finds it by its attempt), and a patch's run is judged as the read finds it.
A read that another attempt of the head brings settles no attempt that is not yet due, and moves that attempt's next read five minutes on with the rest of the head's (`mergewindow.PassInterval`), but for a create whose hold lasts, which keeps its next read at the hold's end.
So a write whose answer was lost costs at most two complete reads of its own: the next pass's, and, where that pass came within two minutes of the write, one more five minutes later (`mergewindow.PassInterval`).
A read that fails moves the head's next read five minutes on; a head that a pass's read budget does not reach, or that falls past the pass's 60 heads (`publicationReadsPerPass`), stays due for the next pass.
Create and patch attempts share limits of 60 per rolling minute and 480 per rolling hour across every repository and replica on one App installation, below GitHub's [secondary limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits) of 80 content-generating requests a minute and 500 an hour; the window's check runs were the only content-generating requests Dispatch made on its installations when the hourly limit was raised from 400 (INFRA-7964).
Reservations are atomic in Postgres; refused requests count, but requests held locally before sending do not.
Among the planned new runs of an installation, those that free a pull request (a success) post first, and the holds (a failure) after them; every new run posts before every patch.
A hold that revokes a pass, a failure at a head whose posted run passes or is not confirmed, or at a head with a write not yet settled, such as a success create whose answer was lost, posts just before the first freeing run of its own repository, so GitHub never shows passing both a pull request just freed and one that the same change now holds: held by it, waiting for the queue cap's place it takes, or Not judged on a question about it.
The window judges each repository from its own snapshot, so no hold of one repository stands for another's pull request, and another repository's freeing runs post before such a hold.
A hold with nothing to revoke, at a head with no posted run and no write not yet settled, waits behind every freeing run of the installation, and so does a revoking hold of a repository with no freeing run in the pass.
Within each kind, merge-group acknowledgements post before ordinary pull-request heads: their entries are already in the queue, their verdict holds the queue, and their check has no delivery rank.
Groups post by the smallest positive queue position recorded for an entry naming their head, with placed groups before groups without a recorded position.
Equal positions and unplaced groups use the repository's name, then the head, to break a tie.
Ordinary pull-request heads keep the higher delivery rank first: each head at the highest effective rank of its pull requests (`mergewindow.postOrder`, which puts a rank read before one not read, then follows `CompareRank`'s one board-rank order across projects), then the repository's name and the head.

That create order applies to the planned creates across all repositories on one App installation, which share its limits.
A repository the pass does not plan holds back nothing of the others.

Patches post after all new runs and use `Evaluator.patch`'s separate order, without merge-group or queue-position priority:

1. Patches other than a wait's numbers go first.

2. Within each class, failures go first.

3. Patches of a wait's numbers use the oldest recorded posting time first.

4. Ties use configured repository order.

5. Remaining ties use the head.

Deferred writes wait until both limits allow them.
Queue-position ordering selects the first eligible slot among groups; it does not guarantee a post before destruction or timeout when the budget stays exhausted.
A pass first reads each repository's snapshot and stored pass state without calling GitHub, then mints check tokens only for repositories due to be judged.
It takes the installations one at a time, in the order of their first due repository in the configured list: it judges that installation's due repositories and then posts their new runs in that one order, so an installation's new runs wait for its own repositories and for the installations judged before it in the pass; every repository's patches post after the last installation's new runs.
A repository that is current, held by a retry backoff, whatever its cause (a 5xx, a 401, a failed reservation or journal write, a rate limit or a full limit), or by a mint retry time, or unread, is not judged and holds back no post of another repository: it waits for its own retry time, and its posts go in the order above when it is planned.
A due repository whose check-token mint fails is judged on its own and posts nothing.
A refused mint stores its own retry time, `merge_window_passes.mint_retry_at`, which every replica reads; `retry_at` stays the retry of the same input's publication.
The mint is held for the wait GitHub's refusal names (`githubapp.RateLimitError`), else for the pass backoff of the mints that failed in a row, five seconds doubled at each up to a minute, counted from the moment the refusal returns, and for no longer: an App without Checks write waits the same pass backoff.
A replica with no cached check token mints nothing before that time, changed input included; one with a cached token judges and posts changed input at once.
A publication, a completed pass or a cached token's use neither clear nor move another replica's mint retry time: only a fresh mint's success clears it.
Input that changes after a refused post, with no mint retry time ahead, is minted and posted by any replica at once, and only the same input waits for `retry_at`.
At the give-way bound each unread gap gets one fresh mint through the hold: `merge_window_passes.mint_give_way_since` stores the start of the gap, the last complete read's start time or `watched_at`, whose give-way mint was tried, written under the pass's lease before the mint, so a refused one counts, its refusal sets a new mint retry time, and no replica tries another for that gap before the new time.
Within one replica a failed mint is also remembered for the same wait, so a pass that cannot write the stored time still asks GitHub no sooner.
A held, unread or current repository is never minted, and its installation is not read.
A full limit, a GitHub rate limit, or a failed reservation or journal write ends the posting of the repository that meets it, and a token GitHub refuses ends that repository's too; each other repository of the installation meets the same limit at its own next post, and another installation's posts go on.
The evaluator's plan of those posts reads nothing and writes nothing: `mergewindow.planPosts` says which new runs and which patches each head's verdict changes of its posted one, and `mergewindow.installationOrder` alone puts the new runs of an installation's repositories, or of one repository, in the order above; `patch` orders the patches.
Before posting, the evaluator logs `dispatch: merge window: computed the check-run plan` for every evaluated head, including kept and unchanged heads and posts a later refusal leaves unattempted.
Its `conclusion` and `title` are the computed verdict, separate from the recorded run's identity, verdict and confirmation in the `recorded_*` fields.
The `plan` is `planned_create`, `planned_patch`, `keep` (no write planned for a recorded run), or `defer` (no write planned and no recorded run available to the plan).
`posted_verdicts_read` is false when the stored verdicts could not be read, so every evaluated head is deferred without claiming that no run exists.
`kept` marks the queue cap's decision to keep the published run as it is; groups carry `queue_position`, 0 where none is recorded.
A planned create or patch is not a confirmed write: `dispatch: merge window: posted the check run`, with `check_run_id`, records a successful GitHub answer after the publication journal accepts it.
Each line of one post carries its `head`, `create`, `conclusion`, `title` and `group`, and a group's `queue_position`.
A post the check-write limits refuse logs `dispatch: merge window: check-write budget refused`, with `retry_at`, the moment the limits next allow an attempt.
Each pass of the evaluator logs one line for each repository it judges (`dispatch: merge window pass`), and its `requests` field counts that repository's GitHub requests as the reconcile pass counts its own (above): by method and endpoint template, configured repository, App installation ID, and HTTP status.
It counts the installation lookups, the token mints, the App identity read, the check-run reads and the check-run writes, including a write GitHub refused.
It also carries the queue's length (`queue_entries`), its effective cap (`queue_cap`, 0 when no cap is configured or the recorded base-branch required checks omit the exact name `merge-window`), how many of its entries clients put in against a held verdict (`queue_entries_against_held`), and the admission list the pass judged (`admissions`), each pull request every other rule frees, in this order: first those whose place the cap cannot hold, one on its way into the queue and one at the head of a pull request queued or on its way in, each by its head's verdict; then those the cap frees, in the order it gives them places while places are short and in the order of the heads otherwise; then those that wait, for a place or for a layer below them; and last those whose rank was not read, or, with the queue not read, every other one, not judged; each as `#<n> free`, `#<n> waits`, `#<n> not judged` or `#<n> held`, then its effective rank with each board rank, its readiness, when it became ready (`ready since <time>` or `unknown`) and why, a wait for a layer below it starting `waits for #<lower>, a layer below it, to enter first` and naming no queue cap; a pull request at a head kept as published is not in it.
Its `queue_stays_kept` and `queue_stays_withheld` count the heads a queue stay or the cap's keep kept as published, and those left with no run because none was published there.
Every GitHub call of the window made with an installation token, of the reconcile and of the evaluator, the reads that confirm the conflict worker's token mints included, is counted in the [GitHub rate reading](/legion/dispatch/running-dispatch/#github-rate-reading) under the caller `merge_window` ([`mergewindow.GitHubCaller`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/model.go)); a mint itself runs under the App's JWT, which no count holds.
A pass whose check-token mint fails logs the line too, with every other count zero and the requests the mint made.
An App without Checks write is tried again at the pass backoff, so these lines show what those tries cost.
The evaluator asks for a token restricted to the configured repository and Checks write, and reads it again before the repository's patches, which post after every later repository is judged; a token with a minute or less of its life left is minted anew.
Without that grant it posts nothing and logs one error per repository until it can mint the token.
The renewal before the patches is bounded by the same mint retry time as a mint at the start of a pass, without the give-way bound's one mint: while `merge_window_passes.mint_retry_at` or the replica's remembered failure is ahead it mints nothing and the repository's patches wait for that time, and a refused renewal stores its own retry time for every replica, as any refused mint does.
The conflict worker receives a separate token restricted to the repository and Contents read.
The ordinary Dispatch client continues to mint only read tokens.

The production App needs Checks write and, for merge-group deliveries, Merge queues read and the `merge_group` event.
The deployment and GitHub ruleset stay unchanged until those changes are approved for the App and installations that will run the window.
GitHub holds each merge-group commit to every required check for 180 minutes (the ruleset's `check_response_timeout_minutes`), so once the check is required a Dispatch down that long fails every merge group; a merge group's success needs no read and no worker.
Until a ruleset requires `merge-window`, GitHub shows the check on approved pull requests but does not block a merge on its result.
In this shadow mode, a Legion merger still waits before adding a pull request to the merge queue if the window holds it.

### The one removal of a queue's tail

When a cap first applies to a repository, the entries behind every merge group GitHub is building leave the queue once, from the tail, and wait outside it by rank; after that removal, a queued entry lands.
The cap applies only while the recorded base-branch required checks include the exact name `merge-window`; otherwise the tail command and API plan no removal.
`envoy-dispatch merge-window-tail <owner/name>` prints the plan for a configured repository at that effective cap, from one read-only transaction over the database `DATABASE_URL` names.
It prints when GitHub and the queue were read, the plan time, queue length and cap, building entries front first and removals tail first, with each entry's place, pull request, state and head (`mergewindow.TailRemovals`).
An entry is being built in each of GitHub's states but `QUEUED`: `AWAITING_CHECKS`, `MERGEABLE`, `LOCKED`, `UNMERGEABLE` (taken as built, the safe side) and a state the window does not know; the queue read records each entry's state and place (`MergeQueueEntry.state` and `position`).
It lists every entry behind the hindmost one being built, and every entry where none is; none at or ahead of a building one.
It writes nothing and dequeues nothing: a role runs it once per repository after the cap first applies, and dequeues its listed entries tail first with a Legion App that may dequeue.
GitHub starts building entries while the removal runs, so before each dequeue the role reads that entry again, and dequeues it only while it is still `QUEUED` and behind every entry that is not; otherwise it stops and runs `merge-window-tail` again for a new plan.
The command prints that line under its list.
It exits 0 for a plan, an empty removal list included; 1 when it cannot plan, a setting is refused or the database cannot be read; and 2 for missing, extra or unserved repository arguments.
A plan cannot be made without an active effective cap, fresh recorded GitHub facts, a read queue, known entry states and recorded order matching GitHub's positions.
The [tail route declaration](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/route_api_v1_merge-window_repos_%7Bowner%7D_%7Bname%7D_tail+get.go) serves the same plan at the same effective cap to authenticated callers, including read-only tokens, and writes nothing.
The generated [HTTP API](/legion/dispatch/reference/api/) and [HTTP API v1](/legion/dispatch/reference/api-v1/) references name the routes the build mounts; the declaration names no successor in this build.
A plan that lists nothing is a `200` whose `refused` says why, and a repository the window does not serve in that process is `404 NOT_FOUND`.

### The decision journal

The window journals each event that can change a verdict in a repository it serves in `merge_window_events`, at the event's own time.
The delivery intake writes a row for each GitHub event of a pull request (a push, a close or reopen, a draft change, an approval given or dismissed, a review submitted that asks for changes, a queue entry or exit, a label change and a change of base branch), each push to the default branch and each completed run, at an open pull request's head, of a required check other than the window's and the bot's own, with GitHub's time: `updated_at`, the push's `pushed_at`, the review's `submitted_at`, the run's `completed_at`, and, for a queue move, the time of its event in the pull request's timeline, which the intake reads as the envelope arrives and without which it writes no row.
A dismissal, a push to the default branch whose listener forwarded no `pushed_at`, and a run whose CI record the intake cannot read, take the time the row is written.
A change of an issue's rank, issue link or results, of its plan or of a run of one of its acceptance steps (a change of results), and of its design gates (`design_gate_changes`), is recorded by its own write's trigger in `merge_window_dispatch_changes`, which reads only whether the window has read a repository (`merge_window_repositories`), so that write does not depend on the window's other tables and a Dispatch whose window never ran records none; each pass of the evaluator turns those records into a row for each open pull request they touch, with Dispatch's time, before it reads the journal.
The start and end of a merge-bot staging write their rows directly, with the staging's time.
Each pass that judges a repository fills the rows written before its snapshot with its verdict of the row's pull request (`held`, `free` or `unread`), whether it changed, its holders and its time, in one transaction with `merge_window_decisions`, the verdicts it decided, of which it writes only those that changed, and `merge_window_decision_inputs`, the completed input they are of; a pass whose input did not change fills new rows from those.
Every process, whether or not its window runs, deletes every five minutes the journal's rows whose event is older than 30 days, of any repository, decided or not, and the Dispatch changes no pass journalled within a day (`mergewindow.RunJournalPrune`).
`GET /api/v2/merge-window/decisions?repo=<owner/name>&day=<YYYY-MM-DD>` answers a UTC day's rows of a repository, oldest first, to any authenticated caller, and writes nothing.

An issue's design gates change with no Dispatch event, on purpose: an event would feed the daemon's intake with facts it caused.
`writeDesignGates`, which both `PUT /api/v1/issues/{key}/design-gates` and the issue `PATCH` go through, records each change of the stored record, its gates and its publication's `open`, in `design_gate_changes` (id, issue, `changed_at`) in the write's own transaction, and a write that leaves the record as it was records nothing.
`GET /api/v2/design-gate-changes?day=<YYYY-MM-DD>` answers a UTC day's changes of the issues the caller may see, oldest first, and writes nothing.

