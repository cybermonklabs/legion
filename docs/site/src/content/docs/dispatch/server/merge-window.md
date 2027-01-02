---
title: Merge window
---
## Merge window

`DISPATCH_MERGE_WINDOW_RUNNING_HOLDER_LIMITS` gives repositories of that list a running-holder limit: comma-separated `owner/name=<limit>` entries, each repository one `DISPATCH_MERGE_WINDOW_REPOS` names and named once, and each limit a Go duration of at least `1m`, such as `cybermonklabs/legion=90m`.
A repository with no entry has no running holder, and Dispatch refuses to start on any other entry, naming the setting and the entry.
A running holder is a pull request of higher effective delivery rank that GitHub's facts at its head and base would make ready if each required check that is queued or runs had passed (`mergewindow.RunningHolder` judges a copy of those facts with `mergewindow.GitHubAdmission`, the readiness rule): GitHub's review decision is `APPROVED`, or empty where the rules require no approving review, its conflict result is `MERGEABLE`, every other fact holds, and no required check failed, was cancelled or ended without passing; a neutral or skipped conclusion passes, as it does for readiness.
A queued pull request, or one whose queue place was not read, is no running holder.
A required check runs where the newest run that readiness reads of it has not completed, or its commit status is pending or expected: readiness reads a check at the merge commit where GitHub's rollup there has it, and `ci-ok` under the merge bot's strict head checks also at the head.
A check that the window or the merge bot posts itself, from that App, is skipped as readiness skips it, so it is no input of a running holder.
A required check with no run yet runs where another required check's run in the same rollup has not completed, from the App the rules pin the check to, or from any App where they pin none: that run's name is the check's evidence.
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

Before enabling a repository in `DISPATCH_MERGE_WINDOW_REPOS`:

- Grant the listener's App Merge queues read and subscribe it to `merge_group`: GitHub sends the event only to an App with both.
  Without them, the window learns of a merge group only from its own queue reads.

- Check that the deployed App can read `mergeQueue`, `stack`, `reviewDecision`, the branch rules and the check rollup, since a refused read fails or leaves its facts unread at every pass.
  Use the deployed App's own installation token for this check, not a `gh` credential, which can hold other permissions.

- Grant the App Checks write, so the evaluator can post the `merge-window` check run.
  Without it, each `worker` process that tries to mint the token logs one error for a repository, and no other until it can mint the token.

- Grant Contents read, for the conflict worker's fetches, and Pull requests read, for the window's lists of pull requests, in every repository.
  The window reads GitHub's `reviewDecision`, which counts team code owners, and reads no team's members.

Before a ruleset requires `merge-window`, read what a complete read costs in a `dispatch: merge window reconcile pass` line with `complete_reads` above 0 and `failed` 0.
Its queries, points and time are totals over every repository of the pass; the `dispatch: merge window repository read` line gives the `wall` time of that repository's read.
A `merge window: answered conflict questions` line of the conflict worker belongs to the `dispatch: merge window pass` line whose `ask_by` equals its `deadline`, or, for the questions that name a conflict as information only, whose `information_by` or `information_refresh_by` equals it.
`information_by` is 30 seconds after the information phase starts, or `ask_by` or the end of the pass's context where that comes first, so a pass line can show the two times equal.
`information_refresh_by` is 30 seconds after the wave that the pass runs after it posts starts.
In the pass line's `requests` field, an empty `installation` means that the client did not know it, and `answer` 0 that no HTTP response came.
Each decision pass reads the default branch's rules from GitHub once (`GET /repos/{owner}/{repo}/rules/branches/{branch}`) and decides under that read.
The reconcile pass reads them through the same reader, but only to time the first read of each head's required checks (`required_check_started_at`); it records no rules on the repository, and a failed read fails the repository's read.
The reader keeps the ETag of its last read for each installation and sends it with the next read; GitHub answers an unchanged read with 304, which does not count against the primary rate limit.
GitHub gives each token its own ETag for the same rules, so the first read after the installation's token is renewed is a whole 200 again; the ETag only validates a read, and the hash of the rules themselves is their version.
A read that fails decides nothing: every pull request of the repository stays not judged (`unread` in the decision journal), and the pass stores its next try as its retry time, so the pass at that time, on any replica, reads again.
A rule of the answer that requires checks, reviews or code scanning tools and lacks the parameter that says which (`required_status_checks`, `required_approving_review_count` or `code_scanning_tools`), or lists a check with no context or a tool with no name, fails the read, since it cannot say what it requires.
Such a rule closes the window for the whole repository, since the window reads the rules of the default branch only: no pull request outside the merge queue is judged, and the merge bot starts and lands nothing.
The log line `dispatch: merge window decides nothing: the rules of the default branch could not be read` names the repository and the branch, and its `error` names what the rule lacks.
To open the window again, give that rule on GitHub the parameter it lacks, remove the check or tool with no name, or remove the rule; the pass reads the rules again at its retry time.
A pull request whose GitHub facts were read under rules that require other checks, other check Apps or other reviews than the rules read now stays not judged for its effective rules (`review_rules`) until a readiness read reads its facts again: GitHub's review decision and the check runs that a read kept answer the rules read with them.
Only rulesets apply: GitHub's endpoint returns the active rules of every ruleset that targets the branch, of the repository or of its organization, and no branch protection rule.
A `repository_ruleset` delivery of the webhook of the merge window's App (`ENVOY_MERGE_WINDOW_APP_ID`), for the repository or for its organization, carries no rules: it starts a decision of each window repository the ruleset can reach, and owes a readiness read of each of their pull requests that has GitHub facts.
GitHub sends that event only to an App with Administration read, of the repository or of the organization ([GitHub's webhook events](https://docs.github.com/en/webhooks/webhook-events-and-payloads#repository_ruleset)); the Envoy App's manifest (`scripts/github-apps/envoy.json`) asks for both and subscribes to the event.
Without the event, a changed rule reaches the next decision that the window makes for another reason, and the readiness census reads each candidate's facts again within its 5-minute interval.
The listener of the release before this one (legion-envoy-v67.4.1) sends that delivery with the kind `policy`, and this build's Dispatch takes it as the same wake, so a ruleset change reaches this build while the two releases run.
Each `repository_ruleset` delivery records the repository's wake in `merge_window_readiness_policy_fences`, with the ruleset id 9223372036854775807 and the witness `{"action":"deleted","id":9223372036854775807}`; this build reads only the time of that row.
A release before this one (legion-envoy-v67.4.1) reads each row of that table as a ruleset that GitHub delivered, and reads the row of a wake as a deleted ruleset that no effective rule names, so after a roll back it reads each pull request's facts over that row as it does where no wake was recorded.
That release also stores a row of its own for each ruleset delivered to it, under the ruleset's id and with the ruleset's rules, and fails each read of the repository where those rules are not the rules GitHub applies now: after a roll back, a rule changed since such a row was stored leaves every pull request of the repository unread.
So each wake also deletes every other row of the repositories it wakes, in its own transaction.
In production that covers the row of ruleset 30826390 that the release before recorded at 2026-12-31 01:34:44Z, the table's only row when read at 10:50:55Z.

A rule can change with no wake after it: a delivery can be lost, and a change can come from where no delivery reports it.
So before you roll back to that release after a ruleset edit, read the time of each window repository's last wake:

```sql
select recorded_at from merge_window_readiness_policy_fences where repo = '<owner/name>' and ruleset_id = 9223372036854775807;
```

Where it answers no row, or a time before the edit, no wake has run since the edit: delete every row of that repository, before the roll back.

```sql
delete from merge_window_readiness_policy_fences where repo = '<owner/name>';
```

The delete takes every row of the repository, not only a wake's, since that release refuses the row of any ruleset whose rules changed after it stored them.
If you did not run it before the roll back, and that release logs `a pull request's facts are left unread` with `effective branch rules do not show the delivered policy of ruleset <id>`, run it for the repository in the log line.
Run it once only: if the error comes back after the delete, do not delete again, and roll forward to a build that has the fix.

GitHub leaves a small share of new connections without an answer, and git waits for such a connection for up to 300 seconds.
So the conflict worker's git reaches an `https` origin through a relay in the worker's own process.
The relay gives a connection up where the name lookup and the connection take more than 5 seconds, or where the origin sends no byte within 5 seconds of the client's first message, and sends that message again on a new connection, on three connections at most.
For one connection of git, the relay's three connections of 10 seconds at most make git wait at most 30 seconds for an answer or an error, well within the 5 minutes that the window gives each of its requests for a verdict to the worker.
A request about conflicts named as information only has 30 seconds, so such a connection can leave its questions to a later pass.
A request whose joint fetch fails fetches for each of its questions alone, so one request can still wait on several such connections of git.
Each connection that the relay gives up logs one line, by what happened to it: `merge window: the relay could not open a connection to the origin` where the name lookup failed or took more than its 5 seconds, or the origin refused the connection, `merge window: the origin left a new connection without an answer` where the origin did not answer the connection within its 5 seconds, or sent nothing within 5 seconds of the client's first message, and `merge window: the origin closed a new connection without an answer` where the origin closed it first.
A count of the second line is the count of connections that GitHub left without an answer, whether it took the connection or not.
The worker stops with an error when its relay stops, as it does when its own server stops.
A request that names a proxy of its own, as the merge bot's do, goes through that proxy and has no such bound.

A push time more than `envelopeClockLead` after Dispatch received the push, one at or before the Unix epoch, or none, counts as no push time, and the window then records the push as the branch's newest move.
A read that finds the default branch at a tip whose push event Dispatch has not applied asks GitHub whether that tip contains the stored one, since a merge a few seconds old looks the same there as a force push whose event was lost.
Where GitHub cannot say, as for a new tip its comparison does not know yet, the read fails and keeps the stored tip, so the next pass asks again.
A read that begins less than `windowBaseLag` after Dispatch applied a push to the branch, and finds an older tip that the stored tip descends from, takes it for GitHub's lag: it keeps the stored tip, records no invalidation, and does not count as a complete read.
A read that begins `windowBaseLag` or more after that push and still finds that tip takes it for a reset to an older commit, and records an invalidation.
A push that Dispatch applies to the branch while the read compares the tips keeps the stored tip, even where it moves the branch away and back to the same commit, so the read records no invalidation and the next pass compares again.
The window reads no changed-file list and no CODEOWNERS file.
It still records each invalidation of a base branch in `merge_window_base_force_pushes`: a repair whose read came before that invalidation stays owed, and an earlier release that reads file lists heeds the record after a roll back.
A force push whose event Dispatch received but could not record within its delivery bound is kept as owed until a reconcile pass, repair pass or refresh records it.
Each pass and each refresh tries that when it starts, for every repository of the window that owes one, before it reads GitHub, so a failed read, or a pass whose time ends before a repository's turn, does not keep it owed.
A pass tries again at each repository's turn, before the queue read and, where the queue read and comparison succeed, after them.
A try records each owed branch on its own, so a branch whose record fails stays owed and keeps no other branch owed.
A try waits at most two seconds for the repository's base lock and for each owed branch's row, which the intake holds for a moment while it owes that branch a newer force push; a row held longer keeps only its own branch owed.
Where the comparison finds that the tip does not contain the stored one, the record of that also waits at most two seconds for the base lock; where it gives up, the read fails and keeps the stored tip, so the next pass asks again.
A push whose body was too large for one message arrives as a marker.
Where the envelope's own fields, which the listener writes from that same body, name the same repository, branch, and old and new tips, the window takes their `forced` flag, their push time and a deleted branch's zero tip of the old tip's width, so the marker moves the branch as the whole push would: an ordinary push records no invalidation.
Where its fields name no `forced` flag and the push deletes no branch, or name another push, a new tip that differs from the marker's old tip, or is missing, is a move the window cannot judge if the marker names that old tip, and the window records it as an uncertain invalidation.
A `forced` flag other than `true` or `false` counts as no flag, in a marker's fields and in the fields of an envelope with no GitHub body alike; the listener writes the flag only as `true` or `false`, so another value does not come from it.
Where such a push changes the tip of a branch, the window records an uncertain invalidation; where it creates or deletes the branch, a confirmed one.
A push of a tag moves no branch.
A repair pass records the parked pushes of one branch that name no `forced` flag as one uncertain invalidation at the newest of their push times, and then the parked forced pushes as one confirmed rewrite at the newest of theirs.
A parked push with no usable push time is recorded as the branch's newest move.
The repair records a parked push at its own push time, so a later move of the same branch that the window recorded first stays the branch's newest.
Until the repair pass records a parked move, none of the branch's saved file lists counts as current in `merge_window_current_file_lists`, which only an earlier release that reads file lists uses after a roll back.
During a roll, a replica of an earlier release still records every parked move as uncertain.

When you add draft or stack fields of a pull request, roll the listener before Dispatch, or Dispatch can judge a new head by a missing or an old value.
Do not roll the listener back alone to a build that omits the push's `forced` flag: where the envelope carries no GitHub body, a changed branch tip without that flag invalidates its saved file lists even for an ordinary push.
A Dispatch build that ignores those invalidations can judge by a stale file list, and no command refreshes the lists.
So before you return to one, switch the window off:

1. In each rule's required checks, remove `merge-window` and put `ci` back in place of `merge-bot`: with both off no new head gets either check, and a rule that still requires one blocks it.

2. Take each merge bot from `land` to `drain`, and wait until nothing of it is in flight ([Merge bot](/legion/dispatch/merge-bot/#configuration)).

3. Empty `DISPATCH_MERGE_WINDOW_CI_GATE` alone, and wait until the window has removed its `merge-window:held` label from the open pull requests: a closed one keeps it.

4. Empty `DISPATCH_MERGE_WINDOW_REPOS` and unset the queue-cap and merge-bot settings, which Dispatch refuses at startup while the window serves no repository.

Set them again only with a build that heeds invalidations.
A build that reads no changed-file list, as this one, takes code owners from GitHub's `reviewDecision`, so with it require `merge-window` again at once: it writes no row of `pull_request_window_files`, and the query below would never answer 0.
With an earlier build that reads file lists, no push was recorded meanwhile, so where the rules require a code owner's review, require `merge-window` again only once this query, with the time at which you set them again, answers 0:

```sql
select count(*)
from pull_request_window_files f
join pull_request_heads h on lower(h.repo) = lower(f.repo) and h.number = f.number and h.state = 'open'
  and h.head_sha = f.head_sha and h.base_ref = f.base_ref
where lower(f.repo) = lower('<owner/name>') and f.unread = '' and f.read_at < '<time>';
```

When crossing from a Dispatch build that cannot record or check invalidations, deploy the listener first, then stop that build's intake and file reads before the new build migrates, while keeping the listener and delivery queue running.
The old writer could otherwise acknowledge an unrecorded invalidation or finish a stale file read after migration.

The window counts no review itself: GitHub's `reviewDecision` already counts only approvals from accounts that can write.

A fork's head branch can share a stack layer's name, so branch-name matching excludes pull requests known to come from forks.

The intake settles a review of a repository outside the window before it decodes it, so that none waits in one of the `intakeMaxAckPending` in-flight slots.
NATS advances a durable's acknowledgement floor only on subjects that the durable takes, and the stream also carries other lanes.
A caught-up delivery durable can therefore stay below the stream's last sequence, so the repair pass also takes a bound durable with nothing pending or unacknowledged as caught up.
A partial read moves `read_at` to the pass's start where the delivery durable counts as caught up at the repository's turn, also while reads stay owed: a read that a pull request has owed for longer than `GitHubReadBound` makes only that pull request unread.
A failed read moves `read_at` in the same way, whether it is a repair read, the read of a head that an issue link owes, or a complete read, and the work it failed stays owed.
A failed complete read leaves `read_at` where a gap in the window's events was recorded after the last complete read, or where the queue read found GitHub's base other than the recorded one, since events of the repository may then be lost; a push to the base that the window applied does not.
A partial read that leaves more pull requests owed than one pass reads, or that finds the durable behind, has the next pass read the repository whole (`repair_passes`), and that complete read renews `read_at`.
If another bounded pass could finish after `read_at` expires, the reconciler reads the repository completely before it tries another bounded pass.
A repair read that fails brings no complete read forward.
A read ends a repair owed before it began only for a pull request it read whole: GitHub's answer and the head row are written, and for an approved pull request Dispatch answered its CI record of the head (a head with no record yet counts; a failed read of the record does not).
Where the merge bot is off, the complete read passes over a pull request that GitHub reports as needing a review or with changes requested, but it reads whole such a pull request that owes a repair, as a repair pass reads it.
The window then gives such a pull request no verdict.
In every other mode of the merge bot it gives a verdict to each open pull request, draft or not.
It still passes over one that the same pass reads directly (a queue place, an unread queue place, or a head that GitHub's review decision admits), and one whose `event_at`, the latest GitHub update time that an event or a read gave, is later than the list's update time or where the list gives none, so that the list's older answer replaces nothing that an event wrote.
A repair owed again during the read, one of a pull request that the read passed over, and one of a pull request that the read left part unread stay owed.
The `dispatch: merge window repository repair` line's `left` field lists what a partial read left: `repairs_past_bound` (more pull requests owed than `windowRepairReads`), `repair_read_failed`, or `events_behind` (events not applied through the pass's start), the only one of them that leaves `read_at`.
The window uses a conflict result only at the pull request’s current head and base commit, with one exception.
After a push to the default branch, the last result of a pull request into it counts, with the checks of its test merge, until a newer read replaces it.
Where the default branch moves faster than GitHub computes test merges, GitHub answers `MERGEABLE` with a test merge that joins the current head to an older commit of the branch, hours behind its tip.
Where GitHub names the default branch as the pull request's base and its comparison places that commit in the history of the tip that the read saw, the read keeps the answer as the result at that commit (`base_behind_read`), and the same exception counts it.
A test merge on a commit outside that history, as one that GitHub kept from the branch that a retargeted pull request left, gives no result, and neither does one where the comparison fails.
A member of a staging that passed has no such exception: it is about to land, so it counts only at the tip that its read saw, and the readiness repair reads it again at once.
On another base branch, a test merge of an older commit gives no result either.
An `UNKNOWN` answer replaces the last result and leaves that pull request’s conflict result unread.
Where nothing else that GitHub answers keeps the pull request out, the readiness repair asks GitHub again 5 seconds later, and then later each time, at most 5 minutes apart, until GitHub answers.
While a release rolls, the release before still owes GitHub's mergeable answer under the repair reason `mergeable`, in the same table, `merge_window_repairs`, and its write of that reason replaces the reason of a row already there, a real one too.
The snapshot takes a row's owed time, which decides when a pull request is overdue and Not judged, where `read_owed or reason <> 'mergeable'` (`read_owed` is true on each row this release writes or takes over): a row only the release before wrote whose reason is `mergeable` never makes a pull request overdue.
The repair pass reads every row, since that reason can hide a real repair, and ends it after a whole read.
A repair of a pull request whose base moved at or after its read stays owed, so a later pass reads the pull request again: a move counts where the window recorded it, where it moved the stored default branch, or where the intake parked it in `merge_window_base_moves_owed` and the park is visible when the repair's deletion statement takes its snapshot.
A park that commits after that snapshot does not keep the repair; a later pass records the move.
A repair this release owes over a row where `not read_owed and reason = 'mergeable'` is owed from its own time, with its own reason; over any other row it keeps that row's time, a microsecond later, and its reason.

A first delivery lowers the delivery durable's `NumPending` by one, and a newly stored message that the durable takes raises it.
A larger fall between two first deliveries therefore usually means that messages left the stream undelivered, by a purge, an expiry or a loss.
A purge while no intake runs, or one that as many new messages mask, shows no such fall.
A lost event that leaves no other evidence can therefore keep a pull request's state wrong until a complete read succeeds and reads it; the next complete read is due at the latest `windowColdReadAge` after the last one.
A webhook delivery that GitHub records as failed may still have reached the stream, since a publish can be stored and lose its acknowledgement.
Dispatch's [webhook redelivery sweep](/legion/dispatch/server/webhook-redelivery/) has GitHub send it again.

The open pull-request list is GitHub's record of open pull requests and reviews, unlike the search index, which can trail an approval and omit an approved pull request.

For repositories whose merge bot is enabled, a pass judges a stored body claim by GitHub's `lastEditedAt`, because reviews and comments can advance `updatedAt` without changing the body.
A pass that reads the whole pull request compares `lastEditedAt` even where the head has not moved, because the event of a body edit can be lost.
GitHub's answer to a read can name a deleted fork's head repository as null, which is an answer, not an unread repository that needs another request.
A permanent commit-list refusal can stop ordinary retries but does not complete an already-owed issue-link read.
A pass reads up to `windowHeadReads` of each repository's attributions already owed before it repairs heads, so it does not read a failed repair a second time.
An issue link's change and the read it owes commit together, so neither a late head nor a process that stops after the commit loses the read.
That owed-read statement must not lock a head row: an issue write holds the issue's owner, and a head write locks its row before its owners, so each could wait for the other.
A link read ends only the generation it selected, so a concurrent link change keeps its own read owed.
Before the pass parks a pull request's pending link read, it takes the advisory lock that a head write takes (`store.PullRequestHeadLockOf`), so it cannot park a read that the head write has just made due.

GitHub can return a review with no author after its account is deleted ([a reported null author](https://github.com/anthropics/claude-code-action/pull/1490)), so the window has no reviewer to credit and leaves the review out.
The write after a cut-off review listing has a bound of its own, so the end of the pass does not also lose the pull request's window facts.
Where GitHub rate-limits the listing or the pass ends, the pull request's missing head row waits for the next pass, a direct read, a later `pull_request` event or a results read that learns the pull request, because the pass writes one only from a GitHub read of the pull request.

GitHub budgets each installation's primary GraphQL points and REST calls apart, so a primary limit that one installation meets does not stop another installation's repositories.
GitHub documents a secondary limit of 2,000 GraphQL points and 60 seconds of GraphQL processing a minute, and prices a query without a mutation at one point ([GitHub's GraphQL limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#secondary-rate-limits)).
An installation has 5,000 primary points an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).
On 2026-12-07 GitHub's dry run (`rateLimit(dryRun: true)`) priced a list page of 100 open pull requests of cybermonklabs/legion at 1 primary point before the query read labels; by GitHub's formula it is now 2.

### GitHub readiness observations

GitHub's review aggregate, effective rules and check rollup can lag a delivery.
A required check run that a CI record of the head holds and the rollup does not show yet keeps the head's checks unread: a run in the listener's record, and, after [`ci-lane serve`](/legion/dispatch/server/ci-lane/), a run in Dispatch's own record.
Dispatch wakes the readiness repair when an event invalidates a pull request's observation.
Each repair read gets the full readiness query, so a change in eligibility is recorded in one read.
Because the read right after an event can get GitHub's answer from before the event, a pull request that a read answered less than five minutes after its event owes a census of the repository, unless a census has started since five minutes after the event; the census is due five minutes after the start of the last census attempt, and events on any number of pull requests owe at most one such census in five minutes.
The stored read keeps that obligation while it keeps the early read's answers: a later review, check or status event on the pull request, which makes it unread again but leaves its other answers, does not remove the census it owes, and an event that clears every answer, such as a push, does.
The repair wakes the census when it stores a read that owes one, so the census looks at its deadline at once; the deadline still counts from the start of the last census attempt.
An event that no read has answered yet is the repair's to read.
The repair also reads open pull requests with missing or incomplete evidence or with evidence for an earlier head or target branch.
GitHub computes a conflict result only once it is asked, and answers `UNKNOWN` until then.
A pull request eligible for a full readiness read whose conflict result GitHub has not computed is read again 5 seconds later with no event to come, and after each such read in a row twice as long as before, up to five minutes, until GitHub answers; a read at a new base starts the waits again.
A sweep that leaves such a retry wakes the readiness repair, which can run in another process and sends GitHub no request while nothing is owed; a sweep that got every answer wakes nobody.
A pull request ineligible for a full read needs no conflict result and gets no such retry, unless it lands with unknown mergeability.
A base move makes a pull in a passed or landing staging run due immediately, even when an earlier head read failed for another base.
A landing pull targeting the default branch remains due while mergeability is unknown or GitHub's test merge stands on an older commit of the default branch, subject to the repair worker's minimum interval; a retry time does not delay it.
A landing pull targeting the default branch whose evidence names another commit than the repository's record of the default branch is due again 15 seconds after its last read, until the two agree; another landing reason can make it due sooner, and a refused read or a REST confirmation's hold can make it wait longer.
A landing pull targeting another branch is due at once when a push marks its mergeability unknown.
Any other unknown mergeability of a landing pull, such as GitHub's own unknown answer for another target branch, is read again five minutes after the last read.
When a repository spends the repair pass's budget, other eligible repositories get a turn before its next retry.
The exhausted repository can retry as soon as those repositories have no more work in that pass, or after five minutes.
If a by-number answer disagrees with the stored open state, head, or target branch, Dispatch confirms it through the normal pull request head read.
Both answers must agree before Dispatch changes the stored head or state.
An unconfirmed answer waits five minutes after Dispatch sends its REST confirmation, unless newer head information or an invalidation arrives first.
The repair keeps the other pull requests' deadlines when GitHub leaves one answer incomplete.
These reads need the notification stream: without the event feed, or without a wake, the repair does not run and the census lists every five minutes in its place.
Dispatch lists a repository's open pull requests for initial coverage, after a recorded event gap, after an event as above, and once an hour to recover changes that have no event (every five minutes without the repair).
The first recorded move of the default branch or the target of an open pull request also schedules a census within five minutes, at the next time of the census schedule below.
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
A finished listing that leaves a pull request uncovered owes no other census for it: the repair reads that pull request by number.
Where the repair cannot read it, because Dispatch holds no open head for it or the open pull requests changed during each confirming list, the listing owes another census after five minutes.
A base push that such a listing served, or that an older worker recorded while the listing ran, stays owed for another census after five minutes.
Each listing logs its start, end, and number of pull requests read.
An empty listing reports `UNKNOWN` and leaves the coverage timestamp unchanged, but the merge window counts the repository as read, as after a listing that names every open pull request.
If the repository owes no census or the census request failed, the empty listing makes known open pull requests due for a by-number read if their evidence predates the listing.
A gap remains due until a census started after the gap returns complete coverage or two censuses started after the gap return empty.
Apart from the listing at start and initial coverage, every census starts at least five minutes after the start of the last census attempt, whatever owes it: an event, a push, a gap or the periodic recovery.
Once a process has listed a repository, its censuses of that repository start only on a five-minute schedule, the one a census that lists every five minutes keeps: after a listing by this process, five minutes after that listing's start, or at its end if it ran longer, and then every five minutes; after a listing by another process, at the clock's five-minute boundaries, where the processes' leased five-minute periods start.
A census owed between two of those times starts at the next one, so a push owes the next one after it, and an event that arrives after one of them waits for the next.
A failed listing of this process retries at the next of its own times.
The first empty census for a gap schedules the second after five minutes.
An empty listing also keeps an owed base-push census due if Dispatch still knows of open pull requests.
When neither case applies, the next regular recovery is hourly, or five minutes after this process's last census without the repair.
At start, Dispatch lists every readiness repository once, and tries again after a failed listing with waits that double from one second up to five minutes, until every repository holds coverage or has listed empty; after a try that ran, it tries again sooner when a repository whose last listing was complete owes its next census.
A census pass, and the listing at start, lists each repository on its own, at the same time as the others, so a slow listing holds no other repository's listing.
While a listing that started at the pass's start has not ended, a repository whose listing has ended, or that owed nothing then, lists again once it owes a census; the pass ends when its last such listing ends, and cuts short each later listing, which leaves its repository owed as before.
The completion stamp of a listing may outlast the listing's own time limit, but not the end of its pass.
A listing wakes the repair in the same transaction that stores a read the repair owes, so a listing cut short loses no wake.
A listing at start that names every open pull request serves the pushes recorded before it, so the census worker does not list again for them; a push that arrives while it lists stays owed.
Each listing that names every open pull request renews the repository's coverage, also where GitHub's answer left a pull request out.
For such a pull request, that listing removes the positive evidence and the draft flag from an observation older than the listing (its review, conflict result and check sets), and wakes the repair, so the pull request stays unread until a read answers it.
Where the open pull requests change during each of up to three confirming lists, the listing does this for every open pull request whose observation is older than the listing.
A read after an invalidation that still leaves the pull request uncovered asks for another read later each time: one minute after the first such read, doubling up to an hour.
The repair reads such a pull request again at that time, unless a new event or a landing reason above makes it due sooner: the five-minute reads of incomplete evidence, after an empty listing, and of a pull request that waits for a required review do not apply to it.
A read the repair owes after an invalidation or a ruleset wake, or at a retry time, that GitHub leaves unanswered is tried again one minute after the repair's reads of that repository end; a by-number answer that Dispatch confirms through REST keeps the five-minute wait above.
A repository whose repair read fails, as on a server error, is read again one minute later, or sooner when a wake, another repository's due read, or another of its pull requests' deadlines after the failed read, such as a conflict retry, runs the repair; the failed pass's selection time and those deadlines are both read on the database clock.
A repair pass that spends its four-minute budget with work left, or with a failed read, continues two seconds later, so without other wakes at most one such continuation follows each four minutes of reads: 14 in the hour from the worker's start, and at most 15 in any hour; a wake can start a pass sooner.
A ruleset wake makes the facts of the repository's pull requests due, and the repair reads none of them until 10 seconds after the wake, since GitHub's rules endpoint can answer the old rules for a while.

### The `merge-window` check run

Dispatch reports `success` when it clears a pull request and `failure` when it finds a reason to hold it.
If unread facts prevent judgment, Dispatch reports `action_required`.
This includes an unqueued head in a repository whose GitHub observations have fallen behind by more than 15 minutes.
For a repository not read yet (no complete read of GitHub, or no complete read of its readiness facts), the 15 minutes count from the first pass that found it so (`merge_window_passes.not_read_since`), and a pass that finds it read clears that time: a release that adds a condition to a complete read gives a repository that the window has watched for weeks its 15 minutes from its first pass.
A confirmed hold or queue wait at a shared head can still determine a `failure` when another pull request's facts are unread.
A confirmed queue entry or merge group keeps its `success` while Dispatch recovers a repository read.
GitHub blocks a merge on `action_required` when that check is required.
To see all settlements posted at a commit, request `/repos/OWNER/REPO/commits/HEAD/check-runs?check_name=merge-window&filter=all` in GitHub's REST API.
With `check_name=merge-window` alone, GitHub returns the latest result.
Dispatch adds this instruction to a check's summary when it posts a run or updates its output for another reason.
The worker uses half the check-write allowance to relabel a confirmed failure as `action_required` when the prior title carries no queue-wait instructions.
Earlier workers can still publish their original conclusions until they exit during an upgrade.

Readiness uses GitHub's `reviewDecision` at the current head: `APPROVED` passes, `REVIEW_REQUIRED` and `CHANGES_REQUESTED` do not, and an explicit null passes only where the effective rule requires no general approval.
A required `Dispatch verification` counts only from Dispatch's own App (`DISPATCH_APP_ID`, or else the App its key authenticates as), beside any App the effective rule pins; a run from another App or a commit status of that name does not pass it.
A required `merge-window` is no condition of readiness where it comes from Dispatch's own App, which the window posts it with, also while the merge bot is on: a run of that App is skipped, and where the rule pins the check to that App alone the check is skipped.
So a held pull request's own failed `merge-window` run does not make it unready, and a peer's missing fact keeps its `merge-window:held` label for the 15 minutes below, counted from the first pass that waits for that fact or from the time a read the peer owes became owed, whichever is sooner, so the label gives way in the same pass as the check; a pull request last read as a draft whose state is unread now, a member, a queued entry or neither, is such a peer.
GitHub answers which rules apply to the branch, so Dispatch interprets no ruleset's branch pattern itself, and a ruleset in `evaluate` or `disabled` enforcement applies no rule.
To have priority outside the queue, a pull request must be ready and belong to no issue in Backlog.

A place in GitHub's merge queue makes no pull request a holder.
The window counts a queued entry as ready, so a queued entry on the default branch holds a pull request outside its stack that would conflict with it only where the entry's rank is higher, as any ready pull request does.
A queued entry of lower or equal rank holds nobody, though the queue may land it first; GitHub then takes a conflicting pull request out of the queue for the conflict.
A draft holds nobody, also where its queue place is confirmed, and a conflict with a queued draft of higher rank is information only, but a queued entry last read as a draft whose state is unread now (its last read of GitHub's state failed, or a read it owes is past `mergewindow.GitHubReadBound`) may be no draft, so a pull request that it would hold by its higher rank is Not judged, also where its queue place is not read either.
A member of a group that the merge bot tests or merges holds what it conflicts with at any rank unless it is a draft, so a member last read as a draft whose state is unread now, in the same two ways, may be no draft, and a pull request that it conflicts with is Not judged, at any rank; a member last read as no draft still holds while its state is unread.
A pull request that shares its head with a queued entry keeps that head's `success` also where its own line says it is held: its commit lands with the queued entry, so its line adds that the shared check cannot hold it while the entry is queued.

GitHub's merge queue takes a stack bottom layer first and queues a layer with the layers below it, so a queue cap must not free a layer before the layers below it.
So an unread fact that decides whether the cap frees a layer also decides the verdict of each layer above it, and the replay of unread facts tries it for those layers too, also where the layer's head waits in turn for a layer of another stack: a layer above is not judged where that fact decides whether it waits, or which layer it waits for.
The replay tries the facts of each pull request at a head that may take a place before this one, those of the layers below them, and the unread rank of a queued layer that lends such a head its rank.
It tries no fact of a draft whose state is read, since such a draft holds nothing and takes no place.
While places are short, the cap ranks a head where no pull request has priority after the heads with one that can enter: its success would let it in as soon as it turns ready, ahead of a ready one that waits.
One check frees every pull request at its head, so a head needs a place for each one that the check would free, unless no place is taken yet.
A pull request whose trunk is another branch takes no place, since it does not enter the default branch's merge queue.
A passing verdict for another pull request at the same head does not show that a pull request's own stack is current, or that its queue place was read under strict head checks.
A pull request missing either can keep its own verdict.
While that verdict fails the head's check, the cap usually gives the head no place, since the cap cannot free a head that its own check holds.
A queue cap alone does not make a pull request wait whose queue move waits for a read and that the queue record does not name: a failure would stand on a pull request that GitHub may already have queued.
When the last queue read names a pull request whose move still awaits a read, the cap counts it as settled for the stack above it only if its head has a confirmed `success` and no unresolved check write.
GitHub answers the queue in pages, so a queue that moves between two of them can be read torn: an order that disagrees with GitHub's positions counts as unread.

While each fact that a head's verdict lacks has been missing for less than 15 minutes (`mergewindow.GitHubReadBound`), a pass writes nothing to that head's `merge-window` check run: a posted run stays, except a confirmed give-way (below), and a head with none gets none.
A posted `Not judged` means a fact it names stayed unread for 15 minutes, except where it replaced a give-way.
The time counts for each fact, not for each head: a head whose facts go missing one after another can keep its check run for longer than 15 minutes.
It stands in the repository's pass row (`merge_window_passes.missing_facts`), because replicas take the passes in turn, and a pass that cannot read the merge bot's facts, or the repository, leaves the times of the other facts as they are.
Times whose last judgement is more than 30 minutes old are dropped, as after a time with the window off.
A pass that cannot read those times counts each fact from then, a pass that cannot write them counts each new fact from then, and both have the repository judged again within a minute.
A hold is posted at once, also while another fact of the verdict is missing, where Dispatch can tell that no missing fact of the pull request, its stack or its head would lift it.
That is so where the hold is the same for each value that the missing facts could have, which a pass tries for up to four facts and up to 64 readings of them, or where the pull request is alone at its head and every fact of it, of its lower layers and of the layers above it is read.
A missing fact of the holder can still end such a hold, as it can end one whose verdict names no missing fact.
Any other hold waits with the missing facts.
A posted nonpassing result stays in that time too, with its old title, so it can name a fact that was read since or a holder that merged.
A give-way (`Could not judge: GitHub not read since ...`) that the window's journal holds confirmed does not stay: a head waits for facts only in a pass that does not give way, so the give-way no longer says why the window does not judge the head, and the pass writes the head's verdict over it within the check-write budget, as `action_required` while the head waits, so that a failure (a wait for the queue cap or for a layer beside the missing fact) still waits for the facts; that write is a patch of the title and summary, which creates no run and uses at most half of each limit (below).
A give-way the journal holds unconfirmed stays, since a later write at that head, such as a success whose answer was lost, may already stand on GitHub.
A queue stay does not keep a confirmed give-way either: where the head's verdict is a pass outside the queue, the pass writes `Not judged: #N waits for its place in the merge queue` over it, as it does over a success from before the give-way title changed (`Could not judge, holds nothing: `), and else the head's verdict.
The wait is the same where a ruleset requires the window's check (`merge-window`, or `Legion merge order`), so for up to 15 minutes GitHub could merge on a success that the wait leaves standing; the merge bot judges from the window's verdict and not from the posted run, so it takes and merges no pull request on a check kept so.
The label, the decision journal and what the merge bot takes keep their own rules, so the label can differ from the check run in that time.
The `waits_for` field of a `dispatch: merge window: computed the check-run plan` line names the facts a head waits for.
A `Not judged` title starts with the pull request that the check covers, the first one Not judged with an unread fact where several pull requests share the head, then names one fact it waits for, a fact of its own before a fact of another pull request, as in `Not judged: #3 waits for its required checks` or `Not judged: #3 waits for whether #1 holds it; the checks of #1 at abcdef0`.
The line of each pull request in the summary names every fact, unless the summary is longer than its bound of 60,000 bytes (`mergewindow.MaxSummaryBytes`): it is then cut there, so its last lines can be cut short or left out.
The title shows a changed file's path in double quotes, escaped as Go quotes a string, as in `Not judged: #3 waits for the owners of "docs/" in it`, so a `#` or ` in ` in the path does not read as a pull request; a title longer than GitHub's 255 bytes is cut on whole runes and shows `…`, after the closing quote where a path is cut (`"docs/ticket"… in #30`), and a cut path stops before its first `#`.

GitHub blocks a pull request that conflicts with the default branch until the conflict is resolved.
When the window confirms that conflict but still lacks facts about a peer, it can describe the base conflict in the check title.
The worker's answer that a landing conflicts with the default branch counts for each pull request with that landing, whichever pull request's question carried it, so while that answer is missing the replay of unread facts tries it for each of them.
The check reports `action_required` for the unread judgment, which the queue cap and the replay of unread facts also treat as unread.
On a public repository, issue-link advice must read the same for a pull request of a private project's issue whose rank is read as for one with no issue, because the check is public.

A conflict with a pull request of higher rank that holds nothing, such as one that is not ready, a draft, one the merge bot does not take at its head while its required checks run, or one that no read can make a holder, such as a fork that the merge bot does not take, is information only, and does not hold.
The conflict verdict does not wait for unread facts of a higher-ranked pull request that no read can make a holder.
Such a pull request is one that the merge bot refuses on its own facts, whose head the bot excluded, or that the bot answered it does not take, or a stack layer above one of those, since the bot takes the layers of a stack from the lowest one up.
The merge queue still lands such a pull request, and so does a group that the bot tests or merges: where the queue holds it or may hold it, or it is in such a group, the verdict still waits.
The window can still ask about a conflict with such a pull request for the check's information section.
While the bot's answer for a lower layer is unread, or the bot was not asked about that layer because a read of its readiness or of its queue place is out, a layer above it may still hold, so a verdict that such a layer decides waits for that fact, also where the bot has not answered for that upper layer yet; the replay of unread facts tries the bot's answer for the lower layer beside the upper layer's.
A lower layer that the merge queue holds, or that is in a group that the bot tests or merges, lands whatever the bot answers, so it adds no such wait, also where the bot's last answer for it refused it.
A lower layer that the bot leaves out but whose queue place is unread may still land through the queue, so the layers above it wait on that queue place, and the replay tries it in the queue and outside it; where the queue has that layer at an older commit, the replay cannot try that place, so the line keeps naming it, with the layer above as the pull request it may make hold this one.
Where only the queue can land a lower layer, as where GitHub's facts as read refuse it outside the queue whatever answer GitHub still owes, the replay tries only its queue place for it, and no answer of the bot.
A layer stacked on the pull request that the window judges lends it no rank where no read can let that layer land, alone or through a layer above it, so its unread facts do not keep a confirmed hold from publishing.
A landing with no recorded commit gives no information question.
A pull request in the merge queue, or one that is no draft in a group that the merge bot tests, shows no such conflict, since its line says that it is queued or in its group.
In a stack, the information is of the landing run that the window judges; where the window does not judge the run, as where the layers show different stacks, the check shows none.
The check's summary gives this information after the pull request's line, not in it: the line, and the pull requests that it names, are what the merge bot keeps as the evidence of a group, so information alone never makes a new group.
The summary names at most 5 such conflicts for a pull request, each with at most 3 of the files git names and a count of the others, and then counts the other conflicts.
Where the lines of every pull request at the head fit in its 60,000 bytes, it gives each line, and after each line that pull request's information as far as room is left: in full, else in brief, with the numbers alone, else not at all.
A run kept while a queue place is not read again gives its reason first, and then the same within the room that its reason leaves.
Dispatch asks the conflict worker about these conflicts after the questions that a verdict needs, in a wave of at most 4 requests of 64 questions that it waits for at most 30 seconds.
No answer to one changes a verdict, the questions a verdict asks, the ask budget, or whether the pass got the answers its verdicts need.
A change of information that the summary shows changes the summary, which the pass posts as any change of the summary, so a post that fails leaves the pass to be tried again.
Dispatch keeps each answer, also an answer that a landing is not up to date, while both pull requests of its question are in the window, and the check shows it also after the base changes.
A wave before the verdicts asks only the questions that have no answer.
Each wave starts where the last one stopped, so the information of a window of many pull requests fills in over several passes, also while the base moves, and a question whose request failed is asked again when the waves come round to it.
After the pass posts its checks, a second wave asks again, at the new base, the questions answered at an earlier base, from where the last such wave stopped.
Where one of those answers changes what the check shows, or questions are left to ask again, the pass stores the time of the next pass, as for a missing answer.
The walk of the window's pull requests for a wave may take half of the time to the end of its 30 seconds, less the worker's 5-second margin, or to a sooner end of the pass; it reads the clock at each pull request, and a walk cut short sends what it found, and the next wave goes on from the pull request where it stopped.
While a question lacks an answer, where a walk was cut short or a wave could not start in time, or where the pass has no token for the worker, the pass stores the time of the next pass: 5 seconds later at first, doubling to 1 minute while answers stay missing.
The `information_questions` and `information_answered` fields of the `dispatch: merge window pass` line count those questions sent and answered, and `information_refreshing` and `information_refreshed` count the same for the wave after the post.

Where a pull request is not judged because the window could not tell whether another pull request holds it, the line says so, and so does the title where the fact it shows is the one that decides it and no confirmed holder holds the pull request: the title reads `Not judged: #<it> waits for whether #<other> holds it; <the fact not read>`, and the line reads `is not judged: the window cannot tell whether #<other> holds it`.
Where a confirmed holder holds it too, the title is `Held by #<holder>`, and only the line names the possible holder: `The window cannot tell whether #<other> holds it too.`
The window names another pull request so only where some outcome of the unread fact makes that pull request hold this one.
Where the replay of the unread facts runs and its outcomes do not all give the same verdict, the name comes from the replay: for each fact the verdict lists, a pull request that holds this one in one outcome and not in the outcome that differs only in that fact, or one that an outcome names as a possible holder where the outcome that differs only in that fact neither holds this one by it nor names it.
So a holder that only the replay finds is named too, such as the lower layer of a stack that its upper layer would lend a rank to if the merge bot took that upper layer, where the unread fact is the upper layer's.
A fact that the replay cannot try, such as the state of a queued entry with no recorded head or last read as a draft, the state of a member of a group in flight last read as a draft where no queue cap applies, or a queue place recorded for an older head, keeps its name in the line, with the pull request it may make hold this one, also where the facts are more than the replay tries and it tries no outcome.
The replay tries no outcome in which the merge bot takes a pull request that it refuses on its own facts (a fork, or an issue key that names no issue), since the bot never takes it: such a pull request neither holds this one nor lends a rank to a layer below it, whatever its other unread facts read.
Where the merge queue holds that pull request, or its queue place is unread, the queue may land it whatever the bot does, so it may hold this one by its rank, or lend a rank.
Where its queue place is unread at its current head, the replay tries both outcomes of that queue place, and still none in which the bot takes it, whether or not its checks are read, its issue is in Backlog or a queue cap applies; it does not try a queue place recorded for an older head.
In an outcome where the queue holds it, it is ready, and it holds what it conflicts with where its rank is higher.
Under a queue cap, where the merge bot may take a layer whose stack is unread once that stack is read, and its answer can change an outcome, the replay tries both answers of the bot, since the bot answers only for a pull request whose trunk is read and has not answered for that layer yet.
Its answer can change an outcome where the layer is ready, where a fact other than its queue place may make it ready (its state, for one, where an earlier read found a draft but its state at its head is unread), or where its required check still runs, so that it may hold lower work while the check runs.
The replay tries no answer of the bot for such a layer where it is a draft as read at its head, in flight, in the queue, or refused by a fact the window read.
Where only its queue place can make a pull request ready, only the queue can land it, so the replay tries no answer of the bot for it, whether or not its trunk is read.
So too where its queue place is unread and an outcome that reads it outside the queue excludes it whatever its other unread facts read: GitHub's facts as read refuse it outside the queue.
Where the bot's answer cannot be tried instead, because only the queue can land that layer or it is already in flight, the replay tries the layer's unread queue place, as it does that of a layer whose trunk is read.
An outcome that puts such a layer in the queue takes a place of the default branch's queue only where its stack in that outcome puts it on the default branch, since the queue read covers that queue alone.
For a layer whose stack is unread, the replay tries the stack that a layer below it is read in, where that stack is on the default branch, the read stacks on the default branch of the pull requests it reads, and one other stack; in each but the first the layer lands in no run, but a pull request read in that stack is a layer of one stack with it, so a pull request at its head, for one, does not ask about that pull request.
For a layer with no layer below it read in a stack, it tries the read stacks on the default branch of the pull requests it reads, and stacks that no pull request is read in.
An outcome of the stack of a pull request whose place in the queue is read keeps that pull request on the default branch, since the queue it is read in is the default branch's: its stack decides the runs it lends a rank to, but its head takes its places in the queue in each outcome, as it does as read.
A head takes its rank, its stack and its place from all the pull requests at it, so the replay tries the unread facts of every pull request at a head together: at this one's head and at the head of one that may take a place under the queue cap, judged or not.
Of a pull request at such a head that the window does not judge and whose own read facts keep its rank from counting, such as a request for changes, it tries no delivery rank and no rank that a layer lends it, since the head takes no rank from that pull request, except where its stack is unread, since an outcome of its stack reads its readiness again; a pull request in the backlog still gives the head its lenders' ranks where its own facts let them count.
Of a draft at such a head whose state is read, it tries only an unread stack, and no pull request at a head of this one's run ranks above the run because of such a draft's rank.
Where an unread stack decides the readiness of a layer, and that readiness, read with its stack on the default branch and GitHub's best answers, waits only on its unread queue place, the replay tries that queue place, since in the queue the layer may lend its rank.
It tries no readiness fact of a pull request whose base is neither the default branch nor the head branch of an open pull request, since the window reads no head for that base, so no read makes that pull request ready and the fact stays unread, except where its state is unread or a read of its GitHub facts is owed, since that read may show a draft.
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
A judged pull request whose queue place is unread and that the recorded queue does not name is on its way into the queue: it takes a place first in every outcome, so the replay judges it without its own queue place, in the outcomes where that place reads outside the queue, with a wait for the cap read as free; under strict head checks its own queue place stays a fact that the replay tries.
In the replay of another head, such a pull request reads on its way in or in the queue, not outside the queue, since it takes a place first in both; only in the queue does its head take a place for each pull request at it.
That holds only where no layer of that head's run may be at the head of such a pull request, as read or in a reading of an unread stack of either.
Outside the queue that pull request takes its place only at its rank, and a layer above it waits for it in the order of the cap, so there the replay tries its queue place outside the queue and in it, also where a pull request at the head it replays waits for the cap.
Where a pull request that the merge queue holds, as read, holds every pull request at a head by rank, the replay of that head tries no fact that decides only the places under the queue cap, since that hold stands whatever they read.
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
There an unread fact of that pull request decides whether it holds the subject: its checks, reviews, stack, queue place or rank, the rank of a pull request that lends it one; for a pull request that only the queue can land, because the merge bot does not take it (it refuses it, excluded its head or answered that it does not take it), because a request for changes or a rule the window cannot enforce refuses it at its head, or because a required check failed at its head, its unread queue place decides it; for a pull request in flight in a group that the merge bot tests or merges, which holds what it conflicts with whatever its own facts read, a failed required check included, the unread conflict answer decides it, and after the answer the line lists one unread readiness fact (its checks or reviews, for example) or stack of that pull request, where it has one; its unread rank adds none, since its group lands it at any rank.
There it is asked about and named only where it is in flight, or where its rank can still be above this one's.
While this one's own issue is unread, the window neither asks about a pull request with no Dispatch issue nor waits for its facts, since at best the two ranks tie, and a tie holds nothing; it still does where a layer above that pull request lends it a rank or may lend it one, because that layer has a Dispatch issue or its rank is unread, a layer that the merge queue holds among them, also where that layer's stack is unread, since it lends its rank once its stack reads onto the default branch.
It is named only where it could land on the default branch and hold something: a draft as read at its head that the queue does not hold (but for a member of a group in flight whose state is unread now), a pull request whose trunk is another branch, one that can land only through a layer at this pull request's own head, one that a request for changes at its head refuses, and one the merge bot refuses on its own facts (a fork, or an issue key that names no issue) are never named.
A draft whose state at its head is unread (its last read of GitHub's state failed, or a read it owes is past `mergewindow.GitHubReadBound`) is named where an outcome of that state makes it hold this one, since the failed read of that state includes the draft flag.
But a request for changes and a refusal of the merge bot do not rule out a pull request in the queue, in flight, or whose queue place is unread, since it may land whatever they say, so such a pull request is named.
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
One of the snapshot's moves the input when its read works, and the pull request's own `ci`, which the bot reads at GitHub, is asked for again at the next pass that judges the repository.
It then asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow`'s `window.evaluate`), and posts changed verdicts.
GitHub drops its conflict result (`mergeable`) for many pull requests at each push to the default branch, and computes it again only once it is asked, so the next read can answer `UNKNOWN`.
Until it answers again, a pull request holds another one, or keeps it Not judged, only where some answer would let it: the window judges the facts that GitHub did give with the best answer to the one it owes.
So a pull request whose required check failed or has no run at its head holds nothing meanwhile, and where the merge bot is on, neither does one that its own CI, its design gate or its issue's results keep out.
One whose required check still runs holds nothing meanwhile either, except within its repository's running-holder limit, where it may still become a holder.
One that nothing else keeps out may be ready, so the other pull request is Not judged until GitHub answers.
The same applies while GitHub's review decision is unread.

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
A refused attempt holds back the writes, not the judgement: a pass that left conflict questions unanswered is tried again at its own retry, at most a minute later, also where a limit refused one of its writes and frees later.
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
