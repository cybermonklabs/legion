---
title: Dispatch verification
---

## Repository settings

`DISPATCH_VERIFICATION_REPOS` names the repositories where Dispatch writes its own check run, `Dispatch verification`, as the GitHub App that `DISPATCH_APP_ID` names.
With `DISPATCH_VERIFICATION` on, the [verification writer](#the-verification-writer) of a worker process posts that check on these repositories.
Dispatch reads and checks the setting at startup.
It is a comma-separated list of `owner/name=PROJECT` entries, such as `example/widgets=ACME`.
Each repository must also be in `DISPATCH_MERGE_WINDOW_REPOS`; Dispatch compares the names without regard to case and keeps the first entry of a repository named more than once.
`PROJECT` is the Dispatch project key that owns the repository's pull requests that no issue owns.
An unset or blank list names no repository.
An empty entry, an entry with no project, an invalid repository name or project key, or a repository outside the window refuses startup, naming the setting and the entry.
While `DISPATCH_MERGE_WINDOW_REPOS` is itself refused, Dispatch still checks each entry's form and withholds only the rule that its repository is in the window.

The Dispatch component renders this setting from its `verificationRepos` input.
An entry does not change the merge window's approval settings.

## The decision for a pull request

`GET /api/v2/verification?repo=<owner/name>&number=<n>` answers Dispatch verification's decision for a pull request, and `dispatch verification --repo <owner/name> --pr <n>` prints it, with its `revision` on the first line.
With no other key, the answer is the newest decision that the verification writer stored of the pull request, the one of the highest `revision`, as it was stored: its `head` is the head it was decided at, which can be an earlier head than the pull request's head now until the writer decides the new one.
Where the writer stored no decision of the pull request, the route makes a decision for the read at the head that Dispatch stores for the pull request, and its `revision` is 0.
`revision=<r>` (`--revision <r>`) answers the stored decision of that revision whatever the pull request's state is now, closed included, so the link that a posted check run gives to it keeps answering.
With `DISPATCH_VERIFICATION` on, a revision lookup answers `404 NOT_FOUND` only when Dispatch has no stored decision of this pull request at that revision.
The answer shows the decision as the caller may see the issue it was stored with.
`live=true` (`--live`) answers a decision made for the read, with `revision` 0, whatever the writer stored.
A `revision` below 1, or `revision` beside `live=true`, answers `400 INVALID_QUERY`, and the command refuses both before it sends a request.
Each read of a decision made for the read is its own statement, so one answer can join records read at two moments, such as a pass read before it was retracted and an acceptance read after it arrived; the route stores nothing of it, so its next read decides again.
The writer takes no lock on the evidence of a decision: it decides each pull request at a head twice, in two separate reads, and where the two decisions differ it stores and posts nothing at that head.
It keeps the marks of the head's issues and tries again later, after a wait that doubles with each failed try, up to five minutes.
A request with no `number`, or a number below 1 or above 2147483647, answers `400 INVALID_QUERY` before the setting below is read.
The setting `DISPATCH_VERIFICATION` turns the route on.
While it is unset, empty or `off`, the route answers `404 FEATURE_OFF` before any decision lookup, including a revision lookup, and no writer runs.
Any other value refuses startup.
The Dispatch component renders `DISPATCH_VERIFICATION=on` from its `verification` input.

The pull request's issue is the one that its stored head row names, else the least issue key of another repository that links the pull request, where that row was not read through another repository.
The SQL function `verification_pr_issue(repo, number)` holds that rule, so each reader of the decision finds the same issue.
A read with no `revision` of a pull request with no open or merged stored head, or that no issue owns, answers `404 NOT_FOUND`, whether or not the writer stored a decision of it.

The decision passes when nothing is missing.
Each before-merge check that applies to the pull request needs a standing pass at the head, as the merge gate reads it.
The stored head row places the pull request among its issue's heads, open or merged, with no filter by the merge bot's claim of the pull request, which filters only the merge gate's own read.
The check read takes CI at the pull request's head alone, so it asks no order of the issue's merged pull requests.
That check read is read-only: it refreshes no stored head, and it asks GitHub only for a fact the stored records lack.
A pass counts at the head only through a result recorded there: a new run, or an agent's carry from an earlier commit, whose commit the decision names in `carried.from`, with `agent` in `carried.answer`.
This also holds after a merge of `main`: the decision carries no check's pass by itself.
A Legion pull request is one whose stored head branch is its issue's Legion branch, that a proven daemon run's step record names, or that a task run of the issue names: a launch placed on it, or a report, in any state, whose result names it, in any plan generation and whether or not the run has ended.
On a Legion pull request the issue's design gate must also be open.
Under a plan of steps, each task that the pull request carries must hold a passing attestation record from each of its attesters, and the daemon's acceptance step record must accept the pull request, each at the head or carried to it.
There an attestation record that names another pull request counts only for a task that the pull request's own tasks need, that is none of them, and that a daemon run names on that pull request: the needed task's own pull request.
Under a task plan, the decision reads the task evidence that the merge gate reads, so a task's report counts at the head or carried to it.
Only a testing or review task attests: its report counts as an attestation, an acceptance task's report as the acceptance, and the passing report of any other checking task that the merge gate needs as a check.
A report counts only where the merge gate counts it.
A checking task's report other than an acceptance is missing where its attempt was made for another role or type than its task has now, where the attempt did not have as attested inputs the work that its task attests now, or where the report or its launch names another pull request.
An acceptance task's report counts only where its attempt was made for its task's role and type, neither it nor its launch names another pull request, and it or its launch names this pull request or, where neither names one, its attempt took an attempt of the task whose attempt binds this pull request as an input, directly or through the attempts it took, when it was made: a later plan edit gives it no new work, and a later attempt of that task, such as a CI fix, keeps it.
Each other acceptance report that the merge gate counts is missing, whether or not another acceptance counts.
An acceptance report that counts is counted also where the merge gate's acceptance fails, because it needs another acceptance task.
Where the merge gate decided the work and its acceptance fails, the decision lists `an acceptance task the merge gate needs has no standing pass`, whether or not an acceptance counts; where none counts, it also lists `no acceptance names #N`.
A work task that no testing or review task of the plan attests is missing, even where the plan's group needs no independent pass, and the pull request needs an acceptance task's report at the head or carried to it, even where the plan has no acceptance task.
On any other pull request, the assignee's acceptance step record must accept the head or an earlier commit carried to it.

Each counted record names its source: a check result its recording session and role, or its CI job, run, result and repository, and the App where one run made the result; an attestation its task, step and session, or a task's report its session, attempt and report; the acceptance its writer and the session it acted through, or an acceptance task's report its session, attempt and report.
Each missing item names what is missing, such as `the plan records no attesters for task a` or `no acceptance names #12`.
To a caller who cannot see the project of the decision's issue, `issue` is null, each item gives its kind alone, and a counted item also its commit; for a stored decision, that issue is the one it was stored with.
A decision that fails to read answers that caller `500 INTERNAL` and no detail of the failure.

## The carry across a merge of the base

An attestation or acceptance made at an earlier commit counts at the head only where the conflict worker answers that only merges of the base lead from that commit to the head.
The decision asks the worker once for every such range, through the forward-merge read that the merge gate and the merge window use, with a contents token of the repository.
The base is the repository's default branch at the commit that Dispatch holds for it (the merge window's `base_sha`, unless a newer pushed tip of that branch is kept), or, for a pull request whose base is another branch, the stored head of the one open pull request of the same repository whose head branch is that branch and whose head repository Dispatch has proven, where no newer push of that branch is kept.
Where no such pull request is open, the base is the commit that Dispatch holds for that branch: its newest kept push, as for the default branch, or, where no push is kept, the base commit that the pull request's own row read at its current head, base branch and event.
Where the newest kept push holds no commit (a push deleted the branch, or a push did not follow the held one and no read of the branch came yet), or two events of one second named different base branches of the pull request, its base is unread until GitHub is read again.
A carried record names the earlier commit in `carried.from` and the answer in `carried.answer`: `forward_merge_only` for clean merges of the base, or `base_merges_only` where a merge of the base resolved a conflict.
A task's report on a joined input counts only where the worker's answer carries it to the head.
A testing or review task's report that names the own pull request of the task it attests counts for the pull request that joins that task, as a task the joined work needs.
Where the report or its launch names a third pull request, one that is neither the decided pull request nor the attested task's own, the report counts nothing and the missing item names that pull request.
Under a plan of steps, an attestation record whose attesting step names such a third pull request counts nothing.
Of one attester's records that count, the newest pass at the head or carried to it counts, past a newer pass at a commit that the head does not hold; a newer record that is not a pass is missing as that record.
The decision reads no joined head or merge candidate from GitHub, and it does not ask for the merge candidate's tree that the merge gate compares with a joined delivery's inputs: the worker's answer alone decides whether a joined input's report counts.
Only attestations and acceptances carry.
A passing report of a checking task that attests nothing counts as a check only at the commit it reports: at a later head it is missing, as no check's pass carries.
An acceptance carries only where its report or its launch names the pull request.
An acceptance that names no pull request counts only at the head it reports, where its attempt took the work that binds the pull request.
Where the delivery task's report does not reach the head, the decision still judges every other report, so each missing item is named.
An ordinary commit carries nothing.
A carry that the worker refuses, leaves unanswered or cannot read, an answer that lacks `conflict_merges`, an older worker's answer that is not a clean merge, no worker, and a base that Dispatch cannot read all carry nothing, and the missing item names why, such as `the carry of the attestation from 1111111111 to 2222222222 is unread: the base main is unread: Dispatch holds no commit of main`.
Dispatch asks the worker nothing when it cannot read the base.
Some of these reads failed only for now: the contents token, the worker's call, an answer with an error or for another range, a range that the worker left out, and a base branch that is unread until GitHub is read again.
Where a decision that misses any item asked a carry that such a read left unread, the route still names the items, and the verification writer stores and posts nothing at that head and keeps the issue's mark, with its usual wait, to decide again later: the carry could have decided the item, or counted a record in front of an older failure.
No worker, a name that is not a repository, an older worker's answer and every other unread base carry nothing at each try, so the writer stores and posts that failure.

## The verification writer

A worker process runs the verification writer where `DISPATCH_VERIFICATION` is `on` and `DISPATCH_VERIFICATION_REPOS` names at least one repository.
With the setting off, or no entry, it starts no writer and listens on no channel of it.
The writer posts as the merge window's primary GitHub App, the one that `DISPATCH_APP_PEM_B64` and `DISPATCH_APP_ID` give, and keys each post it stores by that App's id.
If the App's private key or numeric ID is missing, or the API has no canonical origin, the process logs `dispatch: verification writer off: <reason>` with the repositories and starts no writer.
The writer uses the API's canonical origin for decision links.
The API takes the first valid origin, checking the server URL first, then the served origins, then the former origins.
Dispatch startup requires `DISPATCH_SERVER_URL` or `dispatch.serverUrl` in `envoy.json` whenever served or former origins are configured, so a running Dispatch uses the server URL for these links.
When the writer starts, it logs `dispatch: verification writer on` with the repositories, the check, the App's ID and the origin it uses.

The writer runs each pass under the `verification-writer` lease on a dedicated connection.
It makes a pass at startup, on each `dispatch_verification_owed` notification, and when the earliest kept mark falls due.

Each pass begins with catch-up on the lease connection.
Catch-up records the App ID, repositories and canonical origin in `verification_writer_scope`.
When any of those changes, catch-up queues every issue with an open pull request in the configured repositories and every open head with a stored success, including heads whose pull requests have lost their owners.
With the scope unchanged, a process's first catch-up looks for heads that lack a current decision for a deciding pull request's owner, or a confirmed check run of this App at the newest deciding revision.
A journal row with an unresolved publication attempt does not confirm a run.
Catch-up leaves its marks for the same pass to drain and sends no notification.
If catch-up fails, the pass serves no marks and tries again in five seconds.

Each round reads the open heads for all its due issues together, including open pull requests whose newest stored decision names a former owner.
A head passes only when every pull request that decides there passes.
When any open pull request at that head has its branch in the repository itself, only those pull requests decide the head.
When all are forks, all decide.
After the last owner is removed, the writer can replace the old success with a failure that names the unowned pull request.
A failed read puts off every issue that reached that head until a later round.

The writer reads each deciding pull request's evidence twice and keeps the head owed when those reads disagree.
It stores a new revision when the pull request's newest decision differs in head, issue or content.
The writer reads the deciding pull requests and their owners' owed marks in one database snapshot.
It compares the pull requests, branches, owners, visibility, and marks again before rendering.
Before sending a success or a failure, the publisher checks them and the stored decision revisions again.
When a check finds a change, the head waits for a retry.
A confirmed run carrying the same conclusion, title, summary and revision needs no new post.
Each run's summary has, for each deciding pull request that an issue owns, a line with its decision's revision and counts, then a line that reads that stored decision, `Read the decision: [<owner/name>#<n> at revision <r>](<origin>/api/v2/verification?repo=<owner%2Fname>&number=<n>&revision=<r>), or dispatch verification --repo <owner/name> --pr <n> --revision <r>`.
The link opens the route's answer for that stored decision; Dispatch's web app has no page of its own for it.
For a pull request whose issue is in a private project, neither the run nor the link names the issue or its items; the route names the items only to a reader who can see that project.
An input write queues each affected issue in its transaction.
At commit PostgreSQL advances each issue's `verification_owed` generation once in issue-key order and notifies the writer.
An open input transaction can queue marks without locking another open input transaction's issue mark.
A change to head ownership or membership marks the affected issues, including the issues of other open pull requests at the old and new heads.
Head branch changes also mark the pull request's own head, and a stacked pull request is marked when its base pull request opens or closes.
When membership changes at a published head, the writer also queues the head if any pull request stays open there.
A change to a task report's decision wakes its issue even when the report's state and pull request stay the same.

The writer records the id and generation of each due mark and settles only that version.
It deletes a served mark and leaves a superseded post due for another pass.
When any head of an issue fails, the mark backs off even if another head was superseded.
The delay begins at one second and doubles to a maximum of five minutes, or until the publisher's retry time if that is later.
A handed post whose journal lacks a matching confirmed run remains owed.
`verification_published` reads the journal under the lower-case repository key and checks the recorded App and repository scope.
It reports a run as owed while the head or a current owner is owed.
A success is also owed while a former owner whose decision it used is owed.

The writer records each post it hands to the publisher, including the revision for each pull request.
The writer emits `dispatch: verification: posted the check run` before it saves the receipt for a confirmed run or a GitHub-acknowledged update.
The line records the repository, pull request, head, GitHub check run ID, conclusion and that pull request's decision revision.
A crash between the log and the receipt can repeat the same lines during recovery.
The writer recovers earlier lines before replacing their confirmed run, including when their pull requests have moved or closed.

## Checks that prove no check

A Verification check's `ci_check` never names a check that Dispatch's or Legion's own processes post: `Dispatch verification`, `Legion verification`, `legion-verdict`, `Legion merge order`, `merge-window` or `merge-bot`, whichever App posted the run.
Each is a merge or approval decision, not CI evidence.
No run of one of them proves a Verification check: the CI selection that the results routes, the check settler and the merge bot's gate share leaves each out, and a waiting review's head stays unread while its record holds only such runs and statuses.
The issue page's checks chip judges none of them either, and reads `none` for a head with no other run.
Every API write that would introduce such a `ci_check` is refused with `400 INVALID_CI_CHECK`, and settlement removes one from a browser's write with a `block.invalid` event.
No CI run proves a check that an earlier build stored with such a `ci_check`.
A repository's `.dispatch/ci-checks.yaml` may not name one either, as a mapped name, an `apps` name or a `workflows` name.
A stored version of the map that names one fails each read of that repository's map, and of no other repository's: the checks it would prove read as unread, naming the failure, and an agent's result write that needs the map fails.
The merge window counts a commit status of one of those names in none of its check lists: only the check's run counts.
A gap in the commit statuses of one of those names hides none of that check's runs, since the window reads no status of it.
That holds only in a view that the store accepts (`ci_window_evidence_current`): the store refuses a head's whole view while, for example, a receipt of the head has no stored copy.
In a view that an older build stored, which may hold such a name decided by its status, the window decides each of those names from its runs alone when it reads the view; a name that a gap left unread stays unread.
A hold of the head as a whole hides every name, a status made before the CI lane's latest activation its cause or not: such a status proves no check, but its time proves that the head is older than the activation, so a delivery of any run of it may have been lost ([CI backfill](/legion/dispatch/server/ci-backfill/)).
