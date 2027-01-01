---
title: Merge window
---
## Merge window

Set `DISPATCH_MERGE_WINDOW_APPROVAL_CHECK` and `DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID` before any repository's rules require the approval check they name, but not before `DISPATCH_MERGE_WINDOW_REPOS` names a repository: Dispatch refuses to start with them set and no repository named.

`DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS` gives repositories of that list a running-holder limit: comma-separated `owner/name=<limit>` entries, each repository one `DISPATCH_MERGE_WINDOW_REPOS` names and named once, and each limit a Go duration of at least `1m`, such as `cybermonklabs/legion=90m`.
A repository with no entry has no running holder, and Dispatch refuses to start on any other entry, naming the setting and the entry.
A running holder is a pull request of higher effective delivery rank whose only missing facts of readiness at its head wait for the CI of that head (`mergewindow.RunningHolder`): GitHub's review decision there is `APPROVED` and its conflict result `MERGEABLE`, every other fact holds, and no required check failed, was cancelled or ended without success.
A required check still runs where a counted run has no conclusion yet or a counted status is pending: for a check the rules pin to an App, only that App's newest run counts, and for any other, the newest run of its name by each App and each status of its name (`mergewindow.RunningRequiredChecks`).
Merge-bot counts the same way where the rules take it from an App other than the bot's own (`mergewindow.MergeBotApp`); the bot's own merge-bot, and merge-bot pinned to no App, are the bot's output and no input of a running holder.
Readiness counts merge-bot by the same rule: the checks that judge a head (`requiredChecksRefusal`, `FirstUnsuccessfulCheck`) take it only from an App other than the bot's own.
A required check with no run yet runs where a check run of the App the rules take it from, or of any App where they name none, is queued or in progress at the head: the settlement carries each run's status while it has not completed (`cistore.CheckRunRef.Status`), and a run that completed with no conclusion, or whose settlement carries no status, shows no CI that still runs.
A `before_merge` result whose answer at the head is `not_completed`, a CI run there that has not concluded with no failure standing for the check (`mergebot.IssueResults.NotCompleted`), is no missing fact either, so the window asks the merge bot about such a pull request (`BotTake.Running`).
A running holder holds lower pull requests whose merge would add a conflict to it, as a ready holder does, until the first window pass after the limit from the head's first required-check start, and the held line names it, the check that shows its CI runs, and the end of its limit.
For a `before_merge` result it names the GitHub check of the repository whose run the result waits for (its `ci_check`, `mergebot.IssueResults.NotCompletedRuns`), where the result's `ci_repo` names no repository or names this one, in any case; it never names the result's block id: GitHub shows the check run to every reader of the repository, and the issue's project can be private.
On a public repository whose holder's own issue is of a private project, the line names only the check, and not that an issue's result waits for it, as its rank names nothing of that issue.
It is not ready: the bot takes it into no group, it lends no rank to the layers below it, and it holds no member of a group in flight, which still holds it.
The first required-check start is Dispatch's own time of its first read, at the head, of a run or a status of a required check, or of a check run that counts as evidence for one.
The intake's record of a head's checks, from a checks settlement or from CI events, and the reconcile's read of them store in the head's row of `pull_request_window_check_first_reads` (migration `20261224062257`) the earliest read of each check run of a name by an App, each commit status and each queued or in-progress run by an App, taken from the observation as it was read (`records`): a read whose transaction commits after a later read's keeps its own time.
The reconcile deletes the row of a head that is no longer an open pull request's head once the row is older than 72 hours.
Once the repository's rules are known, the read that writes the head's row stores the start (`required_check_started_at`): the earliest of those reads that counts by the rules in force at that read, the head's reads from before the rules were recorded included where no start is stored yet, and this read alone where one is.
The stored start only moves to an earlier read; no change of the rules and no pass judges it again (`RunningHolderLimits.Apply` reads it).
A new head starts a new limit, a merge of `main` included, and a run again at the same head starts none.
The end of a limit changes the window's input (`RunningHolderLimits.Apply`), so the first pass after it judges the repository also when nothing else changed.
Passes are scheduled by the evaluator's interval (`PassInterval`), not at the end of a limit: a pass that waits for the evaluator's lease, or for a GitHub token after a backoff, judges later, and the hold lasts until that pass.
The value is read at boot, so a new value takes effect at the evaluator's first pass after the restart that reads it.

Outside the merge queue, a pull request is not ready where a required check that counts for readiness was read at its head and has not passed.
Unless it is a running holder, it then holds nothing by its rank, also while GitHub's conflict result, its state or its reviews are unread.
This is on purpose: none of those three unread facts makes another pull request wait for it.
The approval check is no such check: where it alone has not passed, an unread state still makes others wait.

`DISPATCH_MERGE_WINDOW_APPROVAL_CHECK` and `DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID` name the deployment's approval check: the name of a check run, and the GitHub App, by its id, whose run of it counts.

Before enabling a repository in `DISPATCH_MERGE_WINDOW_REPOS`:

- Grant the listener's App Merge queues read and subscribe it to `merge_group`: GitHub sends the event only to an App with both.
  Without them, the window learns of a merge group only from its own queue reads.

- Check that the deployed App can read `mergeQueue`, `stack` and the writers' reviews, since a refused read fails or leaves its facts unread at every pass.
  Use the deployed App's own installation token for this check, not a `gh` credential, which can hold other permissions.

- Grant the App Checks write, so the evaluator can post the `merge-window` check run.
  Without it, each `worker` process that tries to mint the token logs one error for a repository, and no other until it can mint the token.

- Grant Contents read, for the conflict worker's fetches, and Pull requests read, for the window's lists of pull requests and changed files, in every repository.
  Reading a team's members needs an organization permission, so the window uses GitHub's `reviewDecision`, which counts team code owners.

Before a ruleset requires `merge-window`, read what a complete read costs in a `dispatch: merge window reconcile pass` line with `complete_reads` above 0 and `failed` 0.
Its queries, points and time are totals over every repository of the pass.
The `dispatch: merge window repository read` line gives the repository's `wall` time before the separate REST file-list reads.
A `merge window: answered conflict questions` line of the conflict worker belongs to the `dispatch: merge window pass` line whose `ask_by` equals its `deadline`.
In the pass line's `requests` field, an empty `installation` means that the client did not know it, and `answer` 0 that no HTTP response came.
The Envoy App's manifest (`scripts/github-apps/envoy.json`) subscribes to no `repository_ruleset` event, so each repair pass must read the default branch's rules, or the window judges a newly required check by the old ones.

GitHub leaves a small share of new connections without an answer, and git waits for such a connection for up to 300 seconds.
So the conflict worker's git reaches an `https` origin through a relay in the worker's own process.
The relay gives a connection up where the name lookup and the connection take more than 5 seconds, or where the origin sends no byte within 5 seconds of the client's first message, and sends that message again on a new connection, on three connections at most.
For one connection of git, the relay's three connections of 10 seconds at most make git wait at most 30 seconds for an answer or an error, well within the 5 minutes that the window gives each of its requests to the worker.
A request whose joint fetch fails fetches for each of its questions alone, so one request can still wait on several such connections of git.
Each connection that the relay gives up logs one line, by what happened to it: `merge window: the relay could not open a connection to the origin` where the name lookup failed or took more than its 5 seconds, or the origin refused the connection, `merge window: the origin left a new connection without an answer` where the origin did not answer the connection within its 5 seconds, or sent nothing within 5 seconds of the client's first message, and `merge window: the origin closed a new connection without an answer` where the origin closed it first.
A count of the second line is the count of connections that GitHub left without an answer, whether it took the connection or not.
The worker stops with an error when its relay stops, as it does when its own server stops.
A request that names a proxy of its own, as the merge bot's do, goes through that proxy and has no such bound.

GitHub's push time has whole seconds, so a force push, or a push that creates or deletes the branch, still invalidates the branch's saved file lists when it has the same time as the last recorded push: it can be a return to an earlier tip.
A read that finds the default branch at a tip whose push event Dispatch has not applied asks GitHub whether that tip contains the stored one, since a merge a few seconds old looks the same there as a force push whose event was lost.
The branch's saved file lists stay where it does, and are dropped where it does not or where GitHub proves that it no longer holds the stored commit.
Where GitHub cannot say, as for a new tip its comparison does not know yet, the read fails and keeps the stored tip, so the next pass asks again.
A force push whose event Dispatch received but could not record within its delivery bound is kept as owed until a reconcile pass, repair pass or refresh invalidates the branch's saved file lists for it.
Each pass and each refresh tries that when it starts, for every repository of the window that owes one, before it reads GitHub, so a failed read, or a pass whose time ends before a repository's turn, does not leave the old lists in use.
A pass tries again at each repository's turn, before the queue read and, where the queue read and comparison succeed, after them.
A try records each owed branch on its own, so a branch whose record fails stays owed and keeps no other branch owed.
A try waits at most two seconds for the repository's base lock and for each owed branch's row, which the intake holds for a moment while it owes that branch a newer force push; a row held longer keeps only its own branch owed.
Where the comparison finds that the tip does not contain the stored one, the record of that also waits at most two seconds for the base lock; where it gives up, the read fails and keeps the stored tip, so the next pass asks again.
A force push parked after the last try at its repository in a pass or refresh, or whose try failed, waits for the next pass or refresh, even where every read succeeds.
After invalidation, Dispatch can restore a complete list from the open pull request scan when the returned head matches the held head.
The conflict worker checks its cached Git history for an ancestor base and the same unique merge base with the pull request head.
When the worker cannot prove the history, the list stays on the capped REST path.
The `dispatch: merge window file-list recovery` line counts lists restored from the scan, lists still pending for REST and reasons the scan could not restore them.
A push whose body was too large for one message arrives as a marker.
Where the envelope's own fields, which the listener writes from that same body, name the same repository, branch, and old and new tips, the window takes their `forced` flag, their push time and a deleted branch's zero tip of the old tip's width, so the marker moves the branch as the whole push would.
Where its fields name no `forced` flag and the push deletes no branch, or name another push, a new tip that differs from the marker's old tip, or is missing, is a move the window cannot judge if the marker names that old tip: it drops the branch's saved file lists, and those the open pull request scan cannot restore wait for the catch-up allowance of `windowFileBootstrapRequests` requests an hour.
A marker to the default branch always marks its CODEOWNERS as owed a read, since the marker holds no commit paths that rule out a change to that file; the read itself follows the rules of the code-owner step.
A complete changed-file list can be read again once it is `windowFileMaxAge` old, even at an unchanged head and base branch name, because an ordinary base merge can change GitHub's list.
Keep `windowFileReadTimeout` below `windowFileReadsLeast`, so the first listing ends at its own bound and leaves time for the next pull request.
The regular file step reads the dropped lists of a confirmed rewrite again, at up to `windowFileReads` pull requests of a repository a pass: of a push whose event says it was forced or that creates or deletes the branch, also when its event was parked and a repair pass records the move, and of a move that GitHub proves a rewrite.
Within each of its groups, it reads the heads whose last read did not fail before the others, and among those a head with no list first and then the list read longest ago, so a branch rewritten before every pass does not keep another branch's lists unread.
A move that the window cannot judge, from a push that names no `forced` flag, drops only the lists read since the branch's last confirmed rewrite to the catch-up allowance of `windowFileBootstrapRequests` requests an hour, which every replica shares, so a busy repository's lists can take hours to read again.
A forced push that is applied after a later push with no `forced` flag still confirms the rewrite of the lists read before its push time, by GitHub's clock; the lists read between the two pushes still wait for the allowance.
A confirmed rewrite also sends the lists that the upgrade to saved file lists left to the allowance to the regular file step, where they were read before the rewrite.
Parked moves of one branch that a repair pass records together count as one confirmed rewrite if any of them is one.
During a roll, a replica of an earlier release still records every parked move as uncertain.
Keep `windowPushCommitsWhole` at or below GitHub's [push-payload commit limit](https://docs.github.com/en/webhooks/webhook-events-and-payloads#push): a payload at that limit can omit the commit that changed CODEOWNERS.

When you add draft or stack fields of a pull request, roll the listener before Dispatch, or Dispatch can judge a new head by a missing or an old value.
Do not roll the listener back alone to a build that omits the push's `forced` flag: where the envelope carries no GitHub body, a changed branch tip without that flag invalidates its saved file lists even for an ordinary push.
A Dispatch build that ignores those invalidations can judge by a stale file list, and no command refreshes the lists.
So before you return to one, switch the window off:

1. In each rule's required checks, remove `merge-window` and put `ci` back in place of `merge-bot`: with both off no new head gets either check, and a rule that still requires one blocks it.

2. Take each merge bot from `land` to `drain`, and wait until nothing of it is in flight ([Merge bot](/legion/dispatch/merge-bot/#configuration)).

3. Empty `DISPATCH_MERGE_WINDOW_CI_GATE` alone, and wait until the window has removed its `merge-window:held` label from the open pull requests: a closed one keeps it.

4. Empty `DISPATCH_MERGE_WINDOW_REPOS` and unset the approval-check, queue-cap and merge-bot settings, which Dispatch refuses at startup while the window serves no repository.

Set them again only with a build that heeds invalidations.
No push was recorded meanwhile, so where the rules require a code owner's review and not the approval check, require `merge-window` again only once this query, with the time at which you set them again, answers 0:

```sql
select count(*)
from pull_request_window_files f
join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
  and h.head_sha = f.head_sha and h.base_ref = f.base_ref
where lower(f.repo) = lower('<owner/name>') and f.unread = '' and f.read_at < '<time>';
```

When crossing from a Dispatch build that cannot record or check invalidations, deploy the listener first, then stop that build's intake and file reads before the new build migrates, while keeping the listener and delivery queue running.
The old writer could otherwise acknowledge an unrecorded invalidation or finish a stale file read after migration.

GitHub counts no approval from an account that cannot write to the repository, but a public repository by default accepts reviews from any account.
A review event does not say whether its author can write, so an approval counts only after a writers-only read: a pass's own, or one that waits while a pass holds the lease (`windowPassMost`).

A fork's head branch can share a stack layer's name, so branch-name matching excludes pull requests known to come from forks.

The intake settles a review of a repository outside the window before it decodes it, so that none waits in one of the `intakeMaxAckPending` in-flight slots.
NATS advances a durable's acknowledgement floor only on subjects that the durable takes, and the stream also carries other lanes.
A caught-up delivery durable can therefore stay below the stream's last sequence, so the repair pass also takes a bound durable with nothing pending or unacknowledged as caught up.
A partial read moves `read_at` to the pass's start only where it made every read owed at the repository's turn and the delivery durable counts as caught up at that turn.
A partial read that leaves `read_at` because more pull requests are owed than one pass reads, or because the durable is behind, has the next pass read the repository whole (`repair_passes`), and that complete read renews `read_at`.
A partial read that cannot get the CODEOWNERS file or fails only on a repair read leaves the next pass partial.
A complete scan can save the facts it reads while GitHub refuses the CODEOWNERS file, and keeps the previous `read_at` until the file can be read.
A complete read ends a repair when it stores the facts the repair needs and the recorded repair generation still matches the one it read.
To end a mergeability repair, GitHub must answer `MERGEABLE` or `CONFLICTING` for the current head and base branch.
If a complete pass skips an unapproved pull request, it can still end a mergeability-only repair when Dispatch already holds that head and base and saves the answer.
The `uncounted` field on the `dispatch: merge window repository repair` line lists the reasons a partial read kept `read_at`.
The reasons are `repairs_past_bound` when more repairs were owed than `windowRepairReads`, `repair_read_failed` when a repair read failed, `repair_facts_unproved` when responses left facts owed, `codeowners_unread` when the CODEOWNERS file stayed unread, and `events_behind` when events lagged the pass's start.
The window keys its own `mergeable` answers by head and base branch name, not by the base commit, so after a push to the base each of them is GitHub's at the old base.
GitHub can answer `mergeable` with `UNKNOWN` while it computes the merges after such a push, so a complete read after a push to the default branch that leaves a pull request outside draft with no stored answer at its head owes more, up to `windowUnknownReads` at that base.
Only a pull request that the complete read itself wrote counts as unanswered (`mergeable_read_at`): the read can pass over one with no approval, and counting that one would add reads that answer nothing.
A complete read reads whole a pull request that the list answers with no approval and with all its reviews on one page, where it owes a repair for more than its mergeable answer.
It passes over such a pull request where Dispatch holds an approval, a review that no writers-only read has confirmed, a queue place, unread reviews or an approval check to read for it, which the same pass then reads directly.
It also passes over such a pull request where its `event_at`, the latest GitHub update time that an event or a read gave, is later than the list's update time or the list gives none, so that the list's older answer replaces nothing that an event wrote.
Where many are unanswered, a complete read takes fewer queries than owed direct reads, because the open list answers 100 pull requests in a query and a direct read answers 20.
If another bounded pass could finish after the last observation expires, the reconciler reads the repository completely before trying another bounded pass, unless the CODEOWNERS file is already owed and can be retried by a partial pass.
One measurement found 87 of 100 open pull requests `UNKNOWN` 12 seconds after a push to the base, and none 78 seconds after it.
GitHub computes the answer once it is asked: in another measurement 59 of 60 approved pull requests were `UNKNOWN` 6 seconds after a push, and none of them 7 seconds after that first question.
So a complete read asks again for each pull request outside draft that it wrote with an `UNKNOWN` answer, at once and then up to two more times 5 seconds apart (`windowUncomputedReads`).
It spends at most 30 seconds on that and keeps the last 30 seconds of the pass for the stages after it.
A default branch that moves more often than the passes run would otherwise leave the same answers missing in pass after pass.
A definite answer to a question asked again ends a repair of the pull request as a definite answer of the list would have, since the same read wrote the rest of its facts, and an event that owes its read again in the meantime keeps the repair owed.
On the `dispatch: merge window reconcile pass` line, `mergeable_asked_again` counts the pull requests that a pass asked for again, and `mergeable_uncomputed` those that its complete reads leave without an answer, whether or not it asked again.

A first delivery lowers the delivery durable's `NumPending` by one, and a newly stored message that the durable takes raises it.
A larger fall between two first deliveries therefore usually means that messages left the stream undelivered, by a purge, an expiry or a loss.
A purge while no intake runs, or one that as many new messages mask, shows no such fall.
A lost event that leaves no other evidence can therefore keep a pull request's state wrong until a complete read succeeds and reads it; the next complete read is due at the latest `windowColdReadAge` after the last one.
A webhook delivery that GitHub records as failed may still have reached the stream, since a publish can be stored and lose its acknowledgement.
Dispatch's [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/) has GitHub send it again.

The open pull-request list is GitHub's record of open pull requests and reviews, unlike the search index, which can trail an approval and omit an approved pull request.
The approval-check read filters suites by App alone because GitHub's `CheckSuiteFilter.checkName` filters a suite's name, not a run's name: on 2026-12-07 it answered no suite at a head where `CheckRunFilter.checkName` found three runs.
The response must still identify the expected App, commit and run name: a filter is a request, not proof of the returned run's identity.
An App has one check suite at a commit unless it creates more, and the runs' filter answers one run of a name in a suite, so the read asks for two suites and two runs in each (`windowApprovalCheckPage`).
A read that finds a run still running must not use up the one ask of that run id, so no read writes `approval_check_asked`.

For repositories whose merge bot is enabled, a pass judges a stored body claim by GitHub's `lastEditedAt`, because reviews and comments can advance `updatedAt` without changing the body.
A pass that reads the whole pull request compares `lastEditedAt` even where the head has not moved, because the event of a body edit can be lost.
GitHub's answer to a read can name a deleted fork's head repository as null, which is an answer, not an unread repository that needs another request.
A permanent commit-list refusal can stop ordinary retries but does not complete an already-owed issue-link read.
A pass reads up to `windowHeadReads` of each repository's attributions already owed before it repairs heads, so it does not read a failed repair a second time.
An issue link's change and the read it owes commit together, so neither a late head nor a process that stops after the commit loses the read.
That owed-read statement must not lock a head row: an issue write holds the issue's owner, and a head write locks its row before its owners, so each could wait for the other.
A link read ends only the generation it selected, so a concurrent link change keeps its own read owed.
Before the pass parks a pull request's pending link read, it takes the advisory lock that a head write takes (`advisorystore.LockPullRequestLinkReads`), so it cannot park a read that the head write has just made due.

`ReadWindow` can run outside a transaction, where its head statement and its review statement see different snapshots.
So the review statement itself marks an opinion that no writers-only read has returned, or an approval replaced between the two would count unconfirmed.

GitHub can return a review with no author after its account is deleted ([a reported null author](https://github.com/anthropics/claude-code-action/pull/1490)), so the window has no reviewer to credit and leaves the review out.
The write after a cut-off review listing has a bound of its own, so the end of the pass does not also lose the pull request's window facts.
Where GitHub rate-limits the listing or the pass ends, the pull request's missing head row waits for the next pass, a direct read, a later `pull_request` event or a results read that learns the pull request, because the pass writes one only from a GitHub read of the pull request.

GitHub budgets each installation's primary GraphQL points and REST calls apart, so a primary limit that one installation meets does not stop another installation's repositories.
GitHub documents a secondary limit of 2,000 GraphQL points and 60 seconds of GraphQL processing a minute, and prices a query without a mutation at one point ([GitHub's GraphQL limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#secondary-rate-limits)).
An installation has 5,000 primary points an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).
On 2026-12-07 GitHub's dry run (`rateLimit(dryRun: true)`) priced a list page of 100 open pull requests of cybermonklabs/legion at 1 primary point without the approval check's selection, before the query read labels; by GitHub's formula it is now 2.
It priced that selection alone at 4 points with two suites and two runs in each, 4 with two suites and one run, 3 with one of each and 7 with five of each.

### GitHub readiness observations

GitHub's review aggregate, effective rules and check rollup can lag a delivery.
Dispatch wakes the readiness repair when an event invalidates a pull request's observation.
An invalidated pull gets the full readiness query so a change in eligibility can be recorded in one read.
It reads that pull request again five minutes after the event if the earlier read started before that deadline.
The repair also reads open pull requests with missing or incomplete evidence or with evidence for an earlier head or target branch.
A pull request eligible for a full readiness read gets one retry 15 seconds after its first pending mergeability answer at a given head and base, then retries at five-minute intervals while both stay the same and mergeability remains pending.
When a census covers a recorded push and first sees pending mergeability for a pull outside a staging run, the retry is due after five minutes.
An owed census can cover that retry.
If a census request fails, the repair can read the pull by number while the census backs off.
A pull request ineligible for a full read gets at most one five-minute retry while its head and base stay the same, unless it lands with unknown mergeability.
A base move makes a pull in a passed or landing staging run due immediately, even when an earlier head read failed for another base.
A landing pull targeting the default branch remains due while mergeability is unknown, subject to the repair worker's minimum interval and any retry delay for the same base.
A landing pull targeting another branch is due at once when a push marks its mergeability unknown.
Any other unknown mergeability of a landing pull, such as GitHub's own unknown answer or a test merge that stands on an older commit, is read again five minutes after the last read.
When a repository spends the repair pass's budget, other eligible repositories get a turn before its next retry.
The exhausted repository can retry as soon as those repositories have no more work in that pass, or after five minutes.
If a by-number answer disagrees with the stored open state, head, or target branch, Dispatch confirms it through the normal pull request head read.
Both answers must agree before Dispatch changes the stored head or state.
An unconfirmed answer waits five minutes after Dispatch sends its REST confirmation, unless newer head information or an invalidation arrives first.
The repair keeps the other pull requests' deadlines when GitHub leaves one answer incomplete.
These reads work with or without the notification stream.
Dispatch lists a repository's open pull requests for initial coverage, after a recorded event gap, and once an hour to recover changes that have no event.
The census's first page also reads the repository's name as GitHub spells it, the default branch and that branch's tip, so a census sends no GraphQL request before its list; the merge queue is read by ordinary reconciliation alone.
The first recorded move of the default branch or the target of an open pull request also schedules a census after five minutes.
Later pushes keep that deadline, and a push during a census can schedule the next one.
When ordinary reconciliation discovers a different default-branch tip, it schedules the same census.
A census that still reports the old default-branch tip leaves the newer tip owed for another census after five minutes.
A push to any target branch stores its pushed commit as the branch's tip, also when it arrives before the push that made its parent commit.
Only a branch deletion leaves the tip unknown.
A push marks the mergeability of its branch's pull requests unknown, except where their evidence already names the pushed commit, or where the branch is the default branch and the repository's record of it already holds that commit.
On any branch, evidence that names the pushed commit is marked unknown too if it was read before the branch's stored tip that the push replaces.
For ten minutes after a push, Dispatch does not believe a read that names another commit for that branch, because GitHub's answer can still be stale.
A newer push of the commit already stored, such as a push back to it, starts the ten minutes again.
After ten minutes the read wins.
A pull request read by number whose answer is not believed keeps its earlier evidence.
While it lands, the repair reads it again after 15 seconds and then after 30 more seconds; otherwise, and after those two, it waits five minutes.
The wait also holds when the pull request's evidence already names the stored commit, until an event of the pull request arrives after the refused read.
The count starts again when the pull's head or the stored commit changes.
A census whose answer for a branch is not believed keeps that branch's push owed for another census after five minutes.
A write that makes a pull request open in a watched repository, or moves an open pull request's head or target branch, wakes the readiness reader only while an event's invalidation of that pull request is unread.
So a head row stored after its delivery's window part ran is still read, and a delivery that stores its head row first is read when its window part's invalidation wakes the reader, once more if a wake of another repository comes between the head write and the window part.
A new head that comes without an unread invalidation, such as one that a `labeled` event brings after a lost `synchronize`, is read when its evidence falls due.
If a readiness read starts less than five minutes after a recorded default-branch move and still reports another commit, the repair retries that pull by number five minutes after the read began when the repository owes no census or the census request failed.
During a rollout, the readiness worker uses the stored default-branch move time if an older worker recorded it since the last census attempt.
The census worker checks deadlines in PostgreSQL at least every five minutes, and so does the repair worker, which sends no GitHub request when nothing is due.
Workers share the five-minute census retry deadline after a request fails.
A finished listing that leaves a pull request uncovered waits five minutes before another census.
The repair can still read that pull request by number.
Each listing logs its start, end, and number of pull requests read.
An empty listing reports `UNKNOWN` and leaves the coverage timestamp unchanged.
If the repository owes no census or the census request failed, the empty listing makes known open pull requests due for a by-number read if their evidence predates the listing.
A gap remains due until a census started after the gap returns complete coverage or two censuses started after the gap return empty.
A gap census starts at least five minutes after the start of the last census attempt, however often gaps are recorded; a push census that is owed sooner is not delayed.
The first empty census for a gap schedules the second after five minutes.
An empty listing also keeps an owed base-push census due if Dispatch still knows of open pull requests.
When neither case applies, the next regular recovery is hourly.

### The `merge-window` check run

Dispatch reports `success` when it clears a pull request and `failure` when it finds a reason to hold it.
If unread facts prevent judgment, Dispatch reports `action_required`.
This includes an unqueued head in a repository whose GitHub observations have fallen behind by more than 15 minutes.
A confirmed hold or queue wait at a shared head can still determine a `failure` when another pull request's facts are unread.
A confirmed queue entry or merge group keeps its `success` while Dispatch recovers a repository read.
GitHub blocks a merge on `action_required` when that check is required.
To see all settlements posted at a commit, request `/repos/OWNER/REPO/commits/HEAD/check-runs?check_name=merge-window&filter=all` in GitHub's REST API.
With `check_name=merge-window` alone, GitHub returns the latest result.
Dispatch adds this instruction to a check's summary when it posts a run or updates its output for another reason.
The worker uses half the check-write allowance to relabel a confirmed failure as `action_required` when the prior title carries no queue-wait instructions.
Earlier workers can still publish their original conclusions until they exit during an upgrade.

For readiness in review approval mode, a standing approval counts at later heads as GitHub counts it under rules that neither dismiss stale approvals nor require approval of the last push.
To have priority outside the queue, a pull request must be ready, belong to no issue in Backlog, and in review mode an approval of it must be at the head, or at an earlier commit from which only merges of the default branch lead to it.
Where a rule requires reviews, GitHub holds a writer's request for changes until that writer approves or someone who may dismiss reviews dismisses it.

A queued entry on the default branch can hold a pull request outside the merge queue and outside its stack that would conflict with it, whatever the entry's rank.
Unless the entry leaves the queue, it normally lands first, and GitHub would only take the pull request out of the queue later for the conflict.

GitHub's merge queue takes a stack bottom layer first and queues a layer with the layers below it, so a queue cap must not free a layer before the layers below it.
While places are short, the cap ranks a head where no pull request has priority after the heads with one that can enter: its success would let it in as soon as it turns ready, ahead of a ready one that waits.
One check frees every pull request at its head, so a head needs a place for each one that the check would free, unless no place is taken yet.
A passing verdict for another pull request at the same head does not show that a pull request's own stack is current, or that its queue place was read under strict head checks.
A pull request missing either can keep its own verdict.
While that verdict fails the head's check, the cap usually gives the head no place, since the cap cannot free a head that its own check holds.
A queue cap alone does not make a pull request wait whose queue move waits for a read and that the queue record does not name: a failure would stand on a pull request that GitHub may already have queued.
When the last queue read names a pull request whose move still awaits a read, the cap counts it as settled for the stack above it only if its head has a confirmed `success` and no unresolved check write.
GitHub answers the queue in pages, so a queue that moves between two of them can be read torn: an order that disagrees with GitHub's positions counts as unread.

While each fact that a head's verdict lacks has been missing for less than 15 minutes (`mergewindow.GitHubReadBound`), a pass writes nothing to that head's `merge-window` check run: a posted run stays, and a head with none gets none.
A posted `Not judged` means a fact it names stayed unread for 15 minutes, or a ruleset requires the check.
The time counts for each fact, not for each head: a head whose facts go missing one after another can keep its check run for longer than 15 minutes.
It stands in the repository's pass row (`merge_window_passes.missing_facts`), because replicas take the passes in turn, and a pass that cannot read the merge bot's facts, or the repository, leaves the times of the other facts as they are.
Times whose last judgement is more than 30 minutes old are dropped, as after a time with the window off.
A pass that cannot read those times counts each fact from then, a pass that cannot write them counts each new fact from then, and both have the repository judged again within a minute.
A hold is posted at once, also while another fact of the verdict is missing, where Dispatch can tell that no missing fact of the pull request, its stack or its head would lift it.
That is so where the hold is the same for each value that the missing facts could have, which a pass tries for up to four facts and up to 16 readings of them, or where the pull request is alone at its head and every fact of it, of its lower layers and of the layers above it is read.
A missing fact of the holder can still end such a hold, as it can end one whose verdict names no missing fact.
Any other hold waits with the missing facts.
A posted nonpassing result stays in that time too, with its old title, so it can name a fact that was read since or a holder that merged.
Where a ruleset requires the window's check nothing waits, because GitHub could merge on the success that a wait leaves standing; the window reads no branch protection rule, so require the check by a ruleset.
The label, the decision journal and what the merge bot takes keep their own rules, so the label can differ from the check run in that time.
The `waits_for` field of a `dispatch: merge window: computed the check-run plan` line names the facts a head waits for.
A `Not judged` title starts with the pull request that the check covers, the first one Not judged with an unread fact where several pull requests share the head, then names one fact it waits for, a fact of its own before a fact of another pull request, as in `Not judged: #3 waits for changed files or CODEOWNERS data for it` or `Not judged: #3 waits for whether #1 holds it; the checks of #1 at abcdef0`.
The line of each pull request in the summary names every fact, unless the summary is longer than its bound of 60,000 bytes (`mergewindow.MaxSummaryBytes`): it is then cut there, so its last lines can be cut short or left out.
The title shows a changed file's path in double quotes, escaped as Go quotes a string, as in `Not judged: #3 waits for the owners of "docs/" in it`, so a `#` or ` in ` in the path does not read as a pull request; a title longer than GitHub's 255 bytes is cut on whole runes and shows `…`, after the closing quote where a path is cut (`"docs/ticket"… in #30`), and a cut path stops before its first `#`.

GitHub blocks a pull request that conflicts with the default branch until the conflict is resolved.
When the window confirms that conflict but still lacks facts about a peer, it can describe the base conflict in the check title.
The check reports `action_required` for the unread judgment, which the queue cap and the replay of unread facts also treat as unread.
On a public repository, issue-link advice must read the same for a pull request of a private project's issue whose rank is read as for one with no issue, because the check is public.

Where a pull request is not judged because the window could not tell whether another pull request holds it, the line says so, and so does the title where the fact it shows is the one that decides it and no confirmed holder holds the pull request: the title reads `Not judged: #<it> waits for whether #<other> holds it; <the fact not read>`, and the line reads `is not judged: the window cannot tell whether #<other> holds it`.
Where a confirmed holder holds it too, the title is `Held by #<holder>`, and only the line names the possible holder: `The window cannot tell whether #<other> holds it too.`
The window names another pull request so only where some outcome of the unread fact makes that pull request hold this one.
Where the replay of the unread facts runs, the name comes from the replay: for each fact, a pull request that holds this one in one outcome and not in the outcome that differs only in that fact.
So a holder that only the replay finds is named too, such as the lower layer of a stack that its upper layer would lend a rank to if the merge bot took that upper layer, where the unread fact is the upper layer's.
The replay tries no outcome in which the merge bot takes a pull request that it refuses on its own facts (a fork, or an issue key that names no issue), since the bot never takes it: such a pull request neither holds this one nor lends a rank to a layer below it, whatever its other unread facts read.
Where the merge queue holds that pull request, or its queue place is unread, the queue may land it whatever the bot does, so it may hold this one or lend a rank.
Where its queue place is unread at its current head, the replay tries both outcomes of that queue place, and still none in which the bot takes it, whether or not its checks are read, its issue is in Backlog or a queue cap applies; it does not try a queue place recorded for an older head.
In an outcome where the queue holds it, it holds what it conflicts with whatever the carry of its approval reads, so that carry does not decide the outcome there.
Where the replay does not run, because a conflict answer of the verdict is unread or the facts are more than the replay tries, the name comes from the conflict question that asked about the other pull request.
There an unread fact of that pull request decides whether it holds the subject: its checks, reviews, stack, queue place or rank, the rank of a pull request that lends it one, or the approval carry of such a lender where the lender's rank can be above every rank the pull request holds at without it; for a pull request that only the queue can land, because the merge bot does not take it (it refuses it, excluded its head or answered that it does not take it), because a request for changes, a failed approval check or a rule the window cannot enforce refuses it at its head, or because a required check failed at its head, its unread queue place decides it; for a pull request in the queue or in flight, which holds what it conflicts with whatever its own facts read, a failed required check included, the unread conflict answer decides it, and after the answer the line lists one unread readiness fact (its checks or reviews, for example), stack or approval carry of that pull request, where it has one; its unread rank adds none, since the queue lands it at any rank.
There it is named only where it is in the queue or in flight, or where its rank can still be above this one's: a pull request with no Dispatch issue is not named while this one's own issue is unread, since at best the two ranks tie, and a tie holds nothing.
It is named only where it could land on the default branch and hold something: a draft the queue does not hold, a pull request whose trunk is another branch, one that can land only through a layer at this pull request's own head, one that a request for changes or a failed approval check at its head refuses, and one the merge bot refuses on its own facts (a fork, or an issue key that names no issue) are never named.
But a request for changes, a failed approval check and a refusal of the merge bot do not rule out a pull request in the queue, in flight, or whose queue place is unread, since it may land whatever they say, so such a pull request is named.
Under the approval check a run that failed at the head refuses it whatever its state reads, but a request for changes does not while its state is unread, since that request may be of an older head.
The title names the possible holder of the one fact it shows, and the line names each pull request the verdict names as a possible holder, once for each such pull request, whatever the number of its facts the line lists.
Where one unread fact decides two holders, both the title and the line name one of them, which is true of that one and is not a complete list.
A verdict whose unread facts decide something else, a place under the queue cap for instance, names no possible holder, and nor do the subject's own facts, those of its stack or those of another pull request at its head.
A fact another pull request at the same head brought carries the relation that pull request's verdict names for it in the title the head shows, which then names that pull request too: `Not judged: #<it> waits for whether #<other> holds #<that pull request>; <the fact not read>`; each member's own line says only what its own verdict names.

A fact of the bot's that the pass cannot read, an issue's results or design gate whose read failed among them, makes each verdict it could change not judged.
After a failed read of an issue's results or design gate the pass is due again by itself, since no input of the window moves when that read works again: 5 seconds after the pass ends at first, and at most a minute, or at the end of a mint hold that is later for a replica with no cached check token.
Where the bot's facts as a whole cannot be read, the pass does not complete, and it is due again after the same waits.
No other unread fact sets a retry of its own, though the retry of another issue's read reads it again too.
GitHub drops its `mergeable` answer for many pull requests at each push to the default branch.
Until it answers again, the bot's answer is unread only for a pull request that nothing else keeps out: one that its checks, its own CI, its design gate or its issue's results keep out holds nothing meanwhile.
One of the snapshot's moves the input when its read works, and the pull request's own `ci`, which the bot reads at GitHub, is asked for again at the next pass that judges the repository.
It then asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow`'s `window.evaluate`), and posts changed verdicts.

A changed pass clears the shared completed input before it posts, and only a complete pass writes it again, so neither a partial pass nor another replica skips a stale verdict.
An evaluator must run and reach its database and GitHub to replace an existing conclusion.
While all Dispatch processes are down, the existing check stays.
No event marks the moment the window gives way, so a pass that sees it coming sooner than the next pass schedules one for it.

GitHub's check-run API takes no idempotency key, so create recovery matches `external_id` to the head and recorded attempt.
A success create can still arrive after its sender loses the lease, so `createHeld` prevents a second success from racing it.
A run adopted during that hold remains unconfirmed because the delayed create can still arrive above it.
The send deadline `postSendBy`, GitHub's documented ten-second processing timeout and the clock margin bound that hold.
A 408 says only that GitHub could not answer in time, so like a 5xx it leaves the create unresolved, and only a later complete read of the head's runs shows that it made none.
`success_held_until` stands apart from `observe_after`, because a head's absence and a retried read rewrite `observe_after`.
`PostsPerMinute` and `PostsPerHour` stay below GitHub's [secondary limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits) of 80 content-generating requests a minute and 500 an hour.
A patch of a title or summary outside a merge group or a queue stay uses at most half of each limit, so such patches alone never use up the attempts that a new verdict needs.
A title or summary on GitHub can therefore be stale while new runs use that half, and name a pull request that no longer holds it.
Writes held to half of each limit go last, because an attempt that a limit refuses stops its repository's writes after it, and a new verdict may still use the rest of the limit.
A change of the title or summary alone makes no new run where the posted run is confirmed and GitHub accepts its patch, because the CI settlement of a new run wakes a Legion merger.
The line of a pull request that waits for a lower layer names no queue length or count, so while it waits for the same layer, a change of the queue's length patches nothing of it.
While GitHub is unread, a pull request that comes, goes or changes can rewrite the give-way summary at each such head, so such a change alone causes no patch at a head with no queue stay where every pull request gives way.

A verdict that revokes a recorded pass is ordered before its repository's first success, so GitHub does not show two conflicting pull requests as passing.
A refused write can leave the old success visible until a later pass.
Among one installation's successes, merge-group acknowledgements post before ordinary pull-request heads: their entries are already in the queue, their check holds the queue, and it has no delivery rank.
Queue-position ordering selects the first eligible slot among groups; it does not guarantee a post before destruction or timeout when the create and patch limits stay exhausted.
At ordinary pull-request heads, a success that replaces a `failure` or an `action_required` recorded at the same head posts before every other new verdict, whatever the delivery rank of its pull request; such successes post in delivery-rank order among themselves.
While the hour's attempts are spent, a red check that a pull request no longer earns would otherwise wait behind each ranked head's new verdict, and a pull request with no Dispatch issue ranks below them all.
Such a success still posts after the installation's merge-group acknowledgements and after the clearing successes ranked above it, and so after the failures that revoke a recorded pass in the repositories of those writes, since each such failure posts just before its repository's first success.
Whether a success replaces one of them is read from the run recorded at the head, not from GitHub, so a head whose recorded run lags GitHub, or whose record was pruned, is ordered as its record says.
When the installation's limit refuses the reservation of a create, the pass also ends its writes in every other repository of that installation that still has writes to send, so a write ordered after the refused one cannot take an attempt that the limit frees a moment later; a repository with nothing left to send completes its pass as usual.
A pass can outlast a repository's check token, so it renews a token that has ended or is in its last minute where it groups the repositories by installation, before it reads back the writes at each head that got no clear answer, and before each run that it creates or updates.
Where GitHub gives no new token, that repository's checks wait for a later pass at the retry time of the mint.
Where a token has ended by the time the pass groups the repositories and a stored mint retry time has not passed, the pass holds that repository until that time, as at its start, and sends none of its checks, but the one mint at the give-way bound below goes out all the same.
The named check publisher renews its token before it reads back a write and before each run that it creates or updates too, and answers a refused mint with its error and retry time at once.
The mint at the give-way bound is recorded before it is tried, so a refused mint counts as that gap's one try outside the stored retry time.
A replica also remembers a failed check-token mint, so a pass that cannot write the stored retry time rarely asks GitHub sooner.

GitHub holds each merge-group commit (with `HEADGREEN` grouping, only the group's last) to its required checks for the ruleset's `check_response_timeout_minutes`, so a group still waiting for `merge-window` fails if Dispatch cannot post it before that timeout.
Require `merge-window` only after the App and its installations have the grants above.
Until a ruleset or a branch protection rule requires it, GitHub shows the check but does not block a merge on its result.

### The named check publisher

Each run the publisher creates has the check's own name, so give each named check a name distinct from `merge-window` and from the App's other checks: the publisher does not refuse a name in use.

### The one removal of a queue's tail

When a queue cap first applies to a repository, its queue can hold more entries than the cap, and the window never takes a queued entry out.
Run `envoy-dispatch merge-window-tail <owner/name>` once then, with the server's settings; it lists the entries behind every merge group that GitHub was building at the last recorded read of the queue, whose time it prints, and dequeues nothing.
Dequeue the listed entries tail first with a Legion App that may dequeue.
The plan counts every state but `QUEUED` as being built, `UNMERGEABLE` and a state it does not know included, the safe side.
GitHub starts building entries while the removal runs, so before each dequeue read that entry again.
Dequeue it only while it is still `QUEUED` and behind every entry that is not; otherwise stop, and run the command again once a newer read of the queue is recorded.
Exit status 1 with `lists nothing` gives the reason there is no plan: run it again once that reason is gone.
It says `has no queue cap` also where the recorded rules do not require `merge-window`, or no complete read is recorded.

### The decision journal

An issue's design gates change with no Dispatch event, on purpose: an event would feed the daemon's intake with facts that it can have caused.
Of the window's own tables, the triggers that record a Dispatch change read only `merge_window_repositories`, and only whether it holds a row, so an issue write does not depend on the facts that the window reads.
