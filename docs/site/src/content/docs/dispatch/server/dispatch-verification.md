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
It answers `404 NOT_FOUND` only where no stored decision of this pull request has that revision, and it shows the stored decision as the caller may see that decision's own issue.
`live=true` (`--live`) answers a decision made for the read, with `revision` 0, whatever the writer stored.
A `revision` below 1, or `revision` beside `live=true`, answers `400 INVALID_QUERY`, and the command refuses both before it sends a request.
Each read of a decision made for the read is its own statement, so one answer can join records read at two moments, such as a pass read before it was retracted and an acceptance read after it arrived; the route stores nothing of it, so its next read decides again.
The writer takes no lock on the evidence of a decision: it decides each pull request at a head twice, in two separate reads, and where the two decisions differ it stores and posts nothing at that head.
It keeps the marks of the head's issues and tries again later, after a wait that doubles with each failed try, up to five minutes.
A request with no `number`, or a number below 1 or above 2147483647, answers `400 INVALID_QUERY` before the setting below is read.
The setting `DISPATCH_VERIFICATION` turns the route on: `on` serves it, and while the setting is unset, empty or `off` the route answers `404 FEATURE_OFF` and reads no pull request, check or workflow record, and no writer runs.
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
A carried record names the earlier commit in `carried.from` and the answer in `carried.answer`: `forward_merge_only` for clean merges of the base, or `base_merges_only` where a merge of the base resolved a conflict.
A task's report on a joined input counts only where the worker's answer carries it to the head.
A testing or review task's report that names the own pull request of the task it attests counts for the pull request that joins that task, as a task the joined work needs.
The decision reads no joined head or merge candidate from GitHub, and it does not ask for the merge candidate's tree that the merge gate compares with a joined delivery's inputs: the worker's answer alone decides whether a joined input's report counts.
Only attestations and acceptances carry.
A passing report of a checking task that attests nothing counts as a check only at the commit it reports: at a later head it is missing, as no check's pass carries.
An acceptance carries only where its report or its launch names the pull request.
An acceptance that names no pull request counts only at the head it reports, where its attempt took the work that binds the pull request.
Where the delivery task's report does not reach the head, the decision still judges every other report, so each missing item is named.
An ordinary commit carries nothing.
A carry that the worker refuses, leaves unanswered or cannot read, an answer that lacks `conflict_merges`, an older worker's answer that is not a clean merge, no worker, and a base that Dispatch cannot read all carry nothing, and the missing item names why, such as `the carry of the attestation from 1111111111 to 2222222222 is unread: the base main is unread: Dispatch holds no commit of main`.
Dispatch asks the worker nothing when it cannot read the base.

## The verification writer

A worker process runs the verification writer where `DISPATCH_VERIFICATION` is `on` and `DISPATCH_VERIFICATION_REPOS` names at least one repository.
With the setting off, or no entry, it starts no writer and listens on no channel of it.
The writer posts as the merge window's primary GitHub App, the one that `DISPATCH_APP_PEM_B64` and `DISPATCH_APP_ID` give, and keys each post it stores by that App's id.
Where that App's private key or id is missing, the process logs `dispatch: verification writer off: <reason>` with the repositories and starts no writer.
Otherwise it logs `dispatch: verification writer on` with the repositories, the check, the App's id and the `origin` on which its runs link each decision: Dispatch's canonical address (`DISPATCH_SERVER_URL`), or empty where that is unset.

The writer runs under the lease `verification-writer`, so one process of a deployment writes at a time, on a lease-pool connection of its own.
It makes a pass at its start, on each notification of the channel `dispatch_verification_owed`, and when its earliest kept mark falls due.
Each pass first catches up, in one transaction on that connection.
The catch-up records the writer's scope, its App's id and its repositories, in `verification_writer_scope`.
Where the recorded scope names another App or other repositories, or no scope is recorded, the catch-up marks owed every issue that owns an open pull request of the writer's repositories.
So a head that was outside the scope while its inputs changed is decided again when it returns, and after an App switch each head gets a run of the new App.
Where the scope is unchanged, the first catch-up of a process marks owed only each issue that owns an open pull request whose head has no stored decision, or has no confirmed run of `Dispatch verification` of this App that carries the newest stored decision of the open pull requests there.
So a decision whose post never went out is posted, and a restart with nothing changed marks nothing.
Later catch-ups of the same process mark nothing.
The catch-up deletes no mark.
A catch-up that fails records no scope and marks nothing, the pass serves no mark, and the writer logs `dispatch: verification writer catch-up failed` and makes the next pass 5 seconds later.
Each pass decides each owed issue's open pull requests of its repositories again, stores each changed decision in `verification_decisions` with a new `revision`, and posts one finished run of `Dispatch verification` at each head through the merge window's named check publisher.
A head passes only where every pull request that decides there passes.
Where a pull request whose head branch is in the repository itself is open at a head (`pull_request_head_in_repo`, the rule the merge gate reads), the forks there decide nothing; where none is, every pull request there decides.
Each deciding pull request is decided twice: where the two reads differ, the writer stores and posts nothing for that head and keeps its marks for a later pass.
Just before it posts a success, the writer reads the open pull requests at that head again with the same rule.
It posts the success only while the pull requests that decide there are the ones in the run, each with the issue the run decided it for, and each one's newest stored decision is the one in the run.
Otherwise it posts nothing for that head and marks its issues owed again.
A run whose conclusion, title, summary and revision are already posted is not handed to the publisher again.
Each run's summary has, for each deciding pull request that an issue owns, a line with its decision's revision and counts, then a line that reads that stored decision, `Read the decision: [<owner/name>#<n> at revision <r>](<DISPATCH_SERVER_URL>/api/v2/verification?repo=<owner%2Fname>&number=<n>&revision=<r>), or dispatch verification --repo <owner/name> --pr <n> --revision <r>`.
The link opens the route's answer for that stored decision; Dispatch's web app has no page of its own for it.
Where `DISPATCH_SERVER_URL` is unset, the line names the command alone, since GitHub would read a link with no address as one of its own pages.
For a pull request whose issue is in a private project, neither the run nor the link names the issue or its items; the route names the items only to a reader who can see that project.
An input that can change a decision marks its issue owed in `verification_owed`, in the input's own transaction; a change of which pull requests decide at a head (one opens, closes, moves or changes issue, or its head repository fact changes) marks every open pull request at that head, and a move marks those at the head it left as well as those at the head it reached.
`verification_owed` holds one row for each owed issue, however often its inputs change and whether or not a writer runs.
A mark of an issue that is already owed moves its row to the next generation (`gen`), due at once, with no failure counted.
The writer reads the id and the generation of each due row, holds no lock on the row while it decides and posts, and then changes the row only where both are still the ones it read.
So an input that changes while the writer decides its issue leaves the issue owed, and a later pass decides it again.
A row served in full is deleted.
A row whose head failed counts one failure more and waits: 1 second after its first failure, twice as long after each further failure, up to 5 minutes, or until the publisher's retry time where that is later.
A row whose success the publisher found superseded stays due.
A confirmed run of `Dispatch verification` at a head counts as posted (the SQL function `verification_published`) only where it is of the App that the recorded scope names, its repository is in that scope, and no issue that owns a pull request open at that head is owed, whether its row is due or waiting.
Its log lines start `dispatch: verification:`, such as `dispatch: verification: decided` and `dispatch: verification: posted the check run`; the publisher logs its own lines under `dispatch: check publisher:`.
`dispatch: verification: posted the check run` is logged once for each post and each pull request that decides it, and names the `repository`, the pull request (`pr`), the `head`, the GitHub check run's id (`check_run_id`), its `conclusion` and the `revision` of that pull request's own decision, which `dispatch verification --repo <repository> --pr <pr> --revision <revision>` reads (0 for a pull request of no issue, which has no decision); a run that no pull request decides gets one line with `pr` 0 and the run's revision.
After each publish step the writer logs each run that the publisher's journal holds as posted for a head of the pass and that differs from the run it logged last at that head, which it keeps in `verification_logged_runs`, so a post whose read failed is logged once, by the pass that retries its head.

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
