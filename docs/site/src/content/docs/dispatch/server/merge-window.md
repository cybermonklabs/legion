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

GitHub's review aggregate, effective rules and check rollup can lag a delivered change, so after one the readiness reader can keep the affected facts unread although its reads succeed.
A readiness repair or sweep that writes late can clear the retry mark that a newer read set.
This does no harm: no admission reads the mark, and the next sweep reads the pull request again.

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
That is so where the hold is the same for each value that the missing facts could have, which a pass tries for up to four facts and up to 64 readings of them, or where the pull request is alone at its head and every fact of it, of its lower layers and of the layers above it is read.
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
Where the replay of the unread facts runs and its outcomes do not all give the same verdict, the name comes from the replay: for each fact the verdict lists, a pull request that holds this one in one outcome and not in the outcome that differs only in that fact, or one that an outcome names as a possible holder where the outcome that differs only in that fact neither holds this one by it nor names it.
So a holder that only the replay finds is named too, such as the lower layer of a stack that its upper layer would lend a rank to if the merge bot took that upper layer, where the unread fact is the upper layer's.
The replay tries no outcome in which the merge bot takes a pull request that it refuses on its own facts (a fork, or an issue key that names no issue), since the bot never takes it: such a pull request neither holds this one nor lends a rank to a layer below it, whatever its other unread facts read.
Where the merge queue holds that pull request, or its queue place is unread, the queue may land it whatever the bot does, so it may hold this one or lend a rank.
Where its queue place is unread at its current head, the replay tries both outcomes of that queue place, and still none in which the bot takes it, whether or not its checks are read, its issue is in Backlog or a queue cap applies; it does not try a queue place recorded for an older head.
In an outcome where the queue holds it, it holds what it conflicts with whatever the carry of its approval reads, so that carry does not decide the outcome there.
Under a queue cap, where the merge bot may take a layer whose stack is unread once that stack is read, and its answer can change an outcome, the replay tries both answers of the bot, since the bot answers only for a pull request whose trunk is read and has not answered for that layer yet.
Its answer can change an outcome where the layer is ready, where a fact other than its queue place may make it ready (its state, for one, where an earlier read found a draft but its state at its head is unread), or where its required check still runs, so that it may hold lower work while the check runs.
The replay tries no answer of the bot for such a layer where it is a draft as read at its head, in flight, in the queue, or refused by a fact the window read.
Where only its queue place can make a pull request ready, only the queue can land it, so the replay tries no answer of the bot for it, whether or not its trunk is read.
So too where its queue place is unread and an outcome that reads it outside the queue excludes it whatever its other unread facts read, its state among them: its approval as read refuses it, or a required check did not pass while only facts of its approval are unread.
Where the bot's answer cannot be tried instead, because only the queue can land that layer or it is already in flight, the replay tries the layer's unread queue place, as it does that of a layer whose trunk is read.
An outcome that puts such a layer in the queue takes a place of the default branch's queue only where its stack in that outcome puts it on the default branch, since the queue read covers that queue alone.
For a layer whose stack is unread, the replay tries the stack that a layer below it is read in, where that stack is on the default branch, the read stacks on the default branch of the pull requests it reads, and one other stack; in each but the first the layer lands in no run, but a pull request read in that stack is a layer of one stack with it, so a pull request at its head, for one, does not ask about that pull request.
For a layer with no layer below it read in a stack, it tries the read stacks on the default branch of the pull requests it reads, and stacks that no pull request is read in.
A head takes its rank, the time it became ready, its stack and its place from all the pull requests at it, so the replay tries the unread facts of every pull request at a head together: at this one's head and at the head of one that may take a place under the queue cap, judged or not.
A pull request that was a draft when last read, and whose state at its head is unread, may be ready: the replay tries its state where its change conflicts with this one's, where it would lend a rank to a layer below it, and where it may take a place under the queue cap.
Where it may take such a place, the window asks the conflict questions of its own run too, as it does those of a subject, since their answers decide whether it takes that place once its state reads ready.
Where no stack is unread, the window leaves out the unread facts of a pull request outside the queue and not in flight that no reading could put above any layer of this one's run, except where that pull request can hold this one otherwise: where it could rank above another pull request at the head of a layer of the run, which holds the run where it is held, and, under a queue cap, where its head takes a place first, as a head in the queue, a head kept as recorded or the head of a pull request on its way in does, so that it takes a place whatever its rank.
Under a queue cap a pull request in the queue takes a place first, and a head in the queue takes a place for each pull request at it, so the replay tries an unread queue place where it can decide a place: that of another pull request at this one's head, which decides whether the queue gives that head its place, and, where the places may run out, that of each other pull request, at another head too, judged or not.
Pull requests with no approval whose unread queue places nothing compares with this one are tried together, all of them in the queue against none, and none of them is tried where this one already waits for the cap while a conflict answer of the pass is missing, since a place such a pull request takes only fills the cap more.
That holds only where each layer below a pull request at this one's head is in the queue, since a fuller cap can hold a layer outside it, and the upper layer then waits for its layer instead of the cap.
Where a pull request at this one's head waits for the cap, the replay tries no queue place of a judged pull request on its way into the queue, with or without a missing answer, since that pull request takes a place in both readings, and the places its head takes in the queue only fill the cap more.
It tries that place all the same, and the unread queue places of pull requests with no approval too, where a stack among its facts has stayed unread for 15 minutes, as below, since the replay then reads that stack as no stack, where the wait may not stand.
The count that decides whether the places may run out counts each unread queue place, a draft whose state is unread, and a pull request at the head of one on its way into the queue, whether or not the window judges that one.
A draft whose state is unread at a head that takes a place first, and that could land on the default branch, takes a place with that head once its state reads as no draft, whatever its verdict, so the replay tries that state also where the draft could not land.
So too a pull request there that was no draft when last read and whose state is unread, which takes no place once its state reads as a draft.
Where the readiness of a pull request is unread and its head could hold a rank equal to one that the head of another pull request that may take a place could hold, the rank of any pull request at that head or one that a layer above such a pull request lends or may lend, the replay tries the times just before, at and just after that other pull request became ready, since at equal ranks the head that became ready first takes the place.
One pull request at a head can give the head its rank while another gives it the time it became ready.
A judged pull request whose queue place is unread and that the recorded queue does not name is on its way into the queue: it takes a place first in every outcome, so the replay judges it without its own queue place, in the outcomes where that place reads outside the queue, with a wait for the cap read as free; under strict head checks its own queue place stays a fact that the replay tries.
In the replay of another head, such a pull request reads on its way in or in the queue, not outside the queue, since it takes a place first in both; only in the queue does its head take a place for each pull request at it.
That holds only where no layer of that head's run may be at the head of such a pull request, as read or in a reading of an unread stack of either.
Outside the queue that pull request takes its place only at its rank, and a layer above it waits for it in the order of the cap, so there the replay tries its queue place outside the queue and in it, also where a pull request at the head it replays waits for the cap.
Where a pull request that the merge queue holds, as read, holds every pull request at a head, the replay of that head tries no fact that decides only the places under the queue cap, since that hold stands whatever they read.
Where another pull request's change conflicts with this one's, the replay tries that pull request's facts also where it can hold this one in no outcome, since one of them may still decide another verdict that decides this one's: which head takes a place under the queue cap, how many places a head in the queue takes, or whether a lower layer of this one lands.
So where those facts and the others are more than the replay tries, four facts or 64 outcomes, this one is not judged until enough of them are read, also where no outcome holds it.
A replay of the same facts for another head reuses the outcomes where it tries the same stacks for them and, where it tries a rank, reads the same pull requests, so two upper layers whose stacks are unread, for which the merge bot has not answered, give 36 outcomes under a queue cap, tried once for all the heads, not once for each.
In each outcome it judges again every head that a pull request whose fact it tries is at, judged or not, since that fact can change the verdict of each pull request at that head.
Once the replays of one pass have judged 2^18 pull requests in all (`replayBudget`), where an outcome under a queue cap judges every pull request of the window and one without a cap judges the pull requests at its head, each later replay of that pass tries up to 16 outcomes, so a large window where the heads try different facts costs about what it did when every replay tried 16; a pull request whose facts are more than that is not judged until enough of them are read.
A repair pass reads a stack left unread every 5 minutes (`WindowReconcileInterval`), up to 40 pull requests a pass; where GitHub refuses that read, the stack stays unread at every pass.
Once the stack of a layer has been unread at every judgement for 15 minutes (`mergewindow.GitHubReadBound`, from the first judgement that found it unread), it holds only its own pull requests, the layer, the layers below and above it and the pull requests at its head, and those that one of its outcomes holds.
A judgement that finds the stack read, or no longer holds the pull request, ends that time, so a later failure of the read starts a new wait.
That time stands in the repository's pass row, in a column of its own (`merge_window_passes.unread_stacks`), and every judgement writes it as it begins, with the input it judges, a read-only one too, since the end of the wait changes the verdicts the decision journal records.
A pass that cannot read or write those times judges nothing and has the repository judged again within a minute.
A pass that cannot mint its token for check runs judges nothing and starts no time, so a wait counts from the first judgement; it keeps each time that already runs, so a replica with no token whose mint fails does not start a running wait again.
A judgement by a build that writes no times, as during a rollout or after a rollback, may have read the stack, so the next judgement starts each such wait again.
One of its outcomes holds a pull request where that outcome and the one that reads the layer in no stack give the pull request verdicts that differ in more than a place under the queue cap: one is held, not judged, waits for a lower layer or conflicts with the default branch and the other is not, it waits for another lower layer, or it is held by another pull request.
Every other pull request is judged by the outcomes that read the layer in no stack, so it takes a place under the queue cap, or waits for one, whatever place the layer would take once its stack is read.
Where the outcomes of such a pull request are more than the replay tries, it still waits for the stack.
Where the replay does not decide the verdict, because a conflict answer of the verdict is unread, this pull request's own checks are unread, or the facts are more than the replay tries, the name comes from the conflict question that asked about the other pull request.
There an unread fact of that pull request decides whether it holds the subject: its checks, reviews, stack, queue place or rank, the rank of a pull request that lends it one, or the approval carry of such a lender where the lender's rank can be above every rank the pull request holds at without it; for a pull request that only the queue can land, because the merge bot does not take it (it refuses it, excluded its head or answered that it does not take it), because a request for changes, a failed approval check or a rule the window cannot enforce refuses it at its head, or because a required check failed at its head, its unread queue place decides it; for a pull request in the queue or in flight, which holds what it conflicts with whatever its own facts read, a failed required check included, the unread conflict answer decides it, and after the answer the line lists one unread readiness fact (its checks or reviews, for example), stack or approval carry of that pull request, where it has one; its unread rank adds none, since the queue lands it at any rank.
There it is asked about and named only where it is in the queue, its queue place is unread or it is in flight, or where its rank can still be above this one's.
While this one's own issue is unread, the window neither asks about a pull request with no Dispatch issue nor waits for its facts, since at best the two ranks tie, and a tie holds nothing; it still does where a layer above that pull request lends it a rank or may lend it one, because that layer has a Dispatch issue or its rank is unread, a layer that the merge queue holds among them, also where that layer's stack is unread, since it lends its rank once its stack reads onto the default branch.
It is named only where it could land on the default branch and hold something: a draft as read at its head that the queue does not hold, a pull request whose trunk is another branch, one that can land only through a layer at this pull request's own head, one that a request for changes or a failed approval check at its head refuses, and one the merge bot refuses on its own facts (a fork, or an issue key that names no issue) are never named.
A draft whose state at its head is unread is named where an outcome of that state makes it hold this one, since the failed read of that state includes the draft flag.
But a request for changes, a failed approval check and a refusal of the merge bot do not rule out a pull request in the queue, in flight, or whose queue place is unread, since it may land whatever they say, so such a pull request is named.
Under the approval check a run that failed at the head refuses it whatever its state reads, but a request for changes does not while its state is unread, since that request may be of an older head.
Where the replay runs and every outcome gives the same verdict, the names are those of the first outcome that the replay tries, and those that the conflict questions give.
A verdict names a possible holder only by a fact it lists as unread, whatever path judged it: a pull request that shows the verdict of the top subjects at a head it shares names a holder only by a fact of that verdict.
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
