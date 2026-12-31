---
title: Merge window
---
## Merge window

Set `DISPATCH_MERGE_WINDOW_APPROVAL_CHECK` and `DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID` before any repository's rules require the approval check they name, but not before `DISPATCH_MERGE_WINDOW_REPOS` names a repository: Dispatch refuses to start with them set and no repository named.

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
Where a repository has more than `windowListWhole` open pull requests, add up its `dispatch: merge window list part` lines with the same `round`, up to the one with `last` true.
A `merge window: answered conflict questions` line of the conflict worker belongs to the `dispatch: merge window pass` line whose `ask_by` equals its `deadline`.
In the pass line's `requests` field, an empty `installation` means that the client did not know it, and `answer` 0 that no HTTP response came.
The Envoy App's manifest (`scripts/github-apps/envoy.json`) subscribes to no `repository_ruleset` event, so each repair pass must read the default branch's rules, or the window judges a newly required check by the old ones.

GitHub's push time has whole seconds, so a force push, or a push that creates or deletes the branch, still invalidates the branch's saved file lists when it has the same time as the last recorded push: it can be a return to an earlier tip.
A read that finds the default branch at a tip whose push event Dispatch has not applied asks GitHub whether that tip contains the stored one, since a merge a few seconds old looks the same there as a force push whose event was lost.
The branch's saved file lists stay where it does, and are dropped where it does not or where GitHub proves that it no longer holds the stored commit.
Where GitHub cannot say, as for a new tip its comparison does not know yet, the read fails and keeps the stored tip, so the next pass asks again.
After invalidation, Dispatch can restore a complete list from the open pull request scan when the returned head matches the held head.
The conflict worker checks its cached Git history for an ancestor base and the same unique merge base with the pull request head.
When the worker cannot prove the history, the list stays on the capped REST path.
The `dispatch: merge window file-list recovery` line counts lists restored from the scan, lists still pending for REST and reasons the scan could not restore them.
A complete changed-file list can be read again once it is `windowFileMaxAge` old, even at an unchanged head and base branch name, because an ordinary base merge can change GitHub's list.
The names of changed files come from GraphQL, 20 pull requests in a query, in the targeted slot; after an approval they come in the query that reads the approval.
A list goes by REST instead in the cases that `files_by_rest` counts by reason in the pass and the refresh lines:

|Reason|The list goes by REST because|
|---|---|
|`renamed`|It holds a renamed or copied file, and GraphQL names no old path, which can have an owner too.|
|`counts`|The names, or the facts of two pages, do not agree with GitHub's count of the changed files.|
|`moved`|GraphQL answered another head or base branch than Dispatch holds.|
|`refused`|GraphQL left out the pull request or a part of its files.|
|`cursor`|A page's cursor is not the one that Dispatch built to ask for all pages at once, as when GitHub changes the form of its cursors.|
|`query_failed`, `limit`|The query failed, or the installation's hourly GraphQL limit is spent.|
|`base_moved`|A migration or a push with no `forced` flag dropped the list, and the allowance for such lists counts REST requests.|

A steady count of `cursor` means that every list of more than 100 files costs REST requests again.
Keep `windowFileNamesTimeout` and `windowFileReadTimeout` together below `windowFileReadsLeast`, so a failed query and the first listing after it end at their own bounds and leave time for the next pull request.
`windowFileNamesTimeout` counts from the send of the query: a wait for the installation's GraphQL slot comes before it.
The longest pass (`windowPassMost`) then takes 295 of the 300 seconds before the next is due: 240 for the repositories, 10 to choose the lists and 45 for the lists.
Single writes after a deadline have 1 second each and come out of the 5 seconds that are left, so do not raise one of these bounds without lowering another.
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
GitHub can answer `mergeable` with `UNKNOWN` while it computes the merges after such a push, so a complete read after a push to the default branch that leaves a pull request with no stored answer at its head owes more, up to `windowUnknownReads` at that base.
Only a pull request that the complete read itself wrote counts as unanswered (`mergeable_read_at`): the read can pass over one with no approval, and counting that one would add reads that answer nothing.
GitHub mostly has no answer in the first seconds of a pull request, and the first question makes it compute one.
So where a refresh has at most `windowFirstMergeableReads` pull requests of a repository to ask about, and GitHub answered none of them before, it asks by one REST read for each.
Otherwise one GraphQL query asks about all of them.
When a REST read fails, the same refresh asks by that query about each pull request that has no answer yet.
A secondary rate limit holds the query too, so the question then waits for a later refresh.
Where many are unanswered, a complete read takes fewer queries than owed direct reads, because the open list answers 100 pull requests in a query and a direct read answers 20.
If another bounded pass could finish after the last observation expires, the reconciler reads the repository completely before trying another bounded pass, unless the CODEOWNERS file is already owed and can be retried by a partial pass.
One measurement found 87 of 100 open pull requests `UNKNOWN` 12 seconds after a push to the base, and none 78 seconds after it.

Where GitHub lists more than `windowListWhole` open pull requests of a repository, a complete read takes several passes, and all of them together are a round.
Each pass reads one part of the list, at most `windowListPages` pages and `windowListPoints` points, and stores the place behind it in `merge_window_reconcile_attempts`.
A push to the base, the hourly read and an old `read_at` do not start a running round again: the next pass goes on from the place, and a push during the round makes another round due after it.
Only a gap in the events, or a cursor that GitHub refuses, starts the list again.
After a refused cursor the next complete read stays owed as after a push, because a pass of the round may have stored a base whose push no event told.
`complete_read_at` is the start of the last round that ended, because a change right after its page was read counts only in the next round.
So a change that no event tells can wait for almost two rounds: with 171 pages of 7.1 seconds each and `merge_state` in half of the bulk slot, one round took 2 hours and 48 minutes in a test with a simulated GitHub, which allows it 10 minutes and one more for each page.

Before its part, a pass reads the approvals and the approval check asks that wait, and then up to `windowRoundRepairs` owed repairs.
Each query ends its own repairs before the next one goes out, so a pass that is cut off does not read them again.
Open pull requests that no read has stored yet come last and do not hold `read_at`, because the list reads them for less.
In a round one query reads up to `windowRepairsPerQuery` repairs, 50, because each query waits for one of `merge_state` while that takes half of the bulk slot.
Such a query costs 1 point, and 3 points where the approval check is required; one of `windowPullsPerQuery`, 20, costs 1 point in both.
It is sent once: where it fails whole, the same pass asks for its repairs again `windowPullsPerQuery` at a time, and so do the next passes until one has no such failure.
It starts none of these queries in the last `windowBeforePart` of the repository's time in the pass, so that the part reads at least one page.
The last `windowAfterParts` of a pass are for the steps after the parts.
The repositories share the time of a pass by what each has to read: the queries for the approvals and for at most `windowRoundRepairs` repairs that wait, and `windowTurnPages` more for its part.
`windowTurnPages` is 4, the pages that a part reads where two repositories share `windowListTime` and `merge_state` takes half of the bulk slot.
So after a burst of repairs the other repositories read fewer pages of their lists, but at least one in each pass.
In a round `read_at` moves in each pass that read every repair which was owed when the pass chose them, whose part had no error, that holds the CODEOWNERS file, and whose events are applied.
A repair that becomes owed later in the pass does not hold `read_at`, because the next pass reads it.
A review that comes during a pass counts at most 20 minutes later at ten times today's load, also where a process stop cuts off one of the passes and 180 repairs become owed at once: before one pass, before each of three passes in a row, or in two repositories at the same time.
When `read_at` is older than 15 minutes, the window says `GitHub not read since` that time until the repository's next read is stored.
A gap does not hold it either, so the window keeps judging with what it has while the round after the gap runs.
After its part, a pass makes the CI view of each approved pull request again, because the CI intake settles its message before it writes the view.
A request for changes beside the approval does not leave the pull request out, because its dismissal brings no read.
A round is too slow for the conflicts of approved pull requests, so each pass asks for them last, with at most `windowApprovedMergeableQueries` queries.
Those without an answer come first, then those whose answer is older than the last push to the base; these keep their answer meanwhile, so that a push does not make a ready pull request wait.
After a process start every open pull request owes that question, so in a repository with a long list one query asks for the next ones too, until `windowFillsFailed` such queries have failed.

Until the first round of a repository that Dispatch did not follow before has ended, the window says that GitHub is not read yet.
The list does not name the issue of a pull request, so REST reads each head once, at most `windowFirstRoundHeads` in a pass, and that first round takes longer than the later ones.
A pull request whose REST read failed is left to the repairs, so that it cannot hold the round.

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
After a merge bot is switched on, no open pull request has a stored claim.
So where more than `windowClaimsByREST` open pull requests have neither a claim nor an owed link read, a complete read asks for each text in its list query, and stores the claims with no REST read.
A pull request still gets a REST read where its stored head row is behind the list, where its last event is later than the list's answer, and where its text was edited after that event.
A page of texts over `windowClaimPageLimit` is asked for once more without them, and each claim of that page takes a REST read.
GitHub's answer to a read can name a deleted fork's head repository as null, which is an answer, not an unread repository that needs another request.
A permanent commit-list refusal can stop ordinary retries but does not complete an already-owed issue-link read.
A pass reads up to `windowHeadReads` of each repository's attributions already owed before it repairs heads, so it does not read a failed repair a second time.
An issue link's change and the read it owes commit together, so neither a late head nor a process that stops after the commit loses the read.
That owed-read statement must not lock a head row: an issue write holds the issue's owner, and a head write locks its row before its owners, so each could wait for the other.
A link read ends only the generation it selected, so a concurrent link change keeps its own read owed.
Before the pass parks a pull request's pending link read, it takes the advisory lock that a head write takes (`refs.PullRequestHeadsLock`), so it cannot park a read that the head write has just made due.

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
An incomplete observation is read again after 1, 2, 4, 8 and then each 15 minutes (`pull_request_window_facts.readiness_retry_at`), since GitHub computes its answer in its own time.
An observation in which GitHub does not say whether the pull request conflicts is incomplete.
An event of its pull request ends that wait, and so does a new base for a member of a staging that lands.
The repair reads what these waits end, and what no event announced, at most once a minute.
It reads a pull request at its next wake after an event of it, after a launch, a report or a plan that makes a task or a merger wait for it, and, for a member of a staging that lands, after a new base.
It takes the members of a landing staging first, then the pull request whose event has waited longest (`event_at` in `pull_request_window_facts.github_readiness_fence`), and incomplete observations last.

The sweep and the repair read, by number, only the open pull requests that a decision waits for, since nothing else reads an observation:

- those of a review that runs;
- those of a review that reported a pass, while the task, merger or retro that takes it has not reported, and while a plan of another issue needs it;
- that of a merger that runs;
- the members of a staging that lands.

The sweep drops the observation of every other open pull request, so one that comes back is unknown until its next read.
Each sweep takes the pull requests asked longest ago first and sends at most 26 queries (`windowReadinessSweepQueries`), further pages included, so a large set takes several sweeps.

GitHub's answer whether a pull request conflicts counts for its head and its base branch until a newer answer comes, and `UNKNOWN` is no answer.
An ordinary push to the base does not end it, since a base that gets a push every few seconds would leave no answer standing.
A new head, another base branch, and a forced push or a deletion of the base do end it.
After such a change GitHub can still give the former answer, so one that does not show which merge it is for counts once a read a minute later repeats it.
A merger that returns its work because of a conflict needs a conflict that exists at its report: Dispatch's git worker tries the merge onto the recorded tip of the base, and only without its answer does GitHub's stored `CONFLICTING` at that tip decide.
No merge, delivery or close rests on the stored answer.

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
That is so where the hold is the same for each value that the missing facts could have, which a pass tries for up to four facts, or where the pull request is alone at its head and every fact of it, of its lower layers and of the layers above it is read.
A missing fact of the holder can still end such a hold, as it can end one whose verdict names no missing fact.
Any other hold waits with the missing facts.
A posted nonpassing result stays in that time too, with its old title, so it can name a fact that was read since or a holder that merged.
Where a ruleset requires the window's check nothing waits, because GitHub could merge on the success that a wait leaves standing; the window reads no branch protection rule, so require the check by a ruleset.
The label, the decision journal and what the merge bot takes keep their own rules, so the label can differ from the check run in that time.
The `waits_for` field of a `dispatch: merge window: computed the check-run plan` line names the facts a head waits for.

GitHub blocks a pull request that conflicts with the default branch until the conflict is resolved.
When the window confirms that conflict but still lacks facts about a peer, it can describe the base conflict in the check title.
The check reports `action_required` for the unread judgment, which the queue cap and the replay of unread facts also treat as unread.
On a public repository, issue-link advice must read the same for a pull request of a private project's issue whose rank is read as for one with no issue, because the check is public.

Where a pull request is not judged because the window could not tell whether another pull request holds it, both the title and the line say so: the title reads `Not judged: whether #<other> holds it; <the fact not read>`, and the line reads `is not judged: the window cannot tell whether #<other> holds it`.
The words are written where the judgement recorded which pull request the fact belongs to; where it did not, because the replay of the unread facts is what found the holder, the title and the line keep the words they had and name no pull request.
The title names the first fact it shows, and the line names each pull request the verdict recorded as a possible holder, once for each such pull request, whatever the number of its facts the line lists.
The other pull request is one a conflict question of this verdict asked about, whose own unread fact decides whether it holds the subject: its checks, reviews, stack, queue place or rank, or the rank of a pull request that lends it one.
It is named only where it could land on the default branch and hold something: a draft the queue does not hold, or a pull request whose trunk is another branch, is never named, while a pull request whose queue place is unread is, since it may be in the queue.
Where one unread fact decides two holders, both the title and the line name the first the verdict recorded, which is true of that one and is not a complete list.
A verdict whose unread facts decide something else, the subject's own stack or a place under the queue cap for instance, keeps the words it had, and a fact another pull request at the same head brought carries the relation that pull request recorded for it, in the title the head shows; each member's own line says only what its own judgement recorded.

A fact of the bot's that the pass cannot read, an issue's results or design gate whose read failed among them, makes each verdict it could change not judged.
After a failed read of an issue's results or design gate the pass is due again by itself, since no input of the window moves when that read works again: 5 seconds after the pass ends at first, and at most a minute, or at the end of a mint hold that is later for a replica with no cached check token.
Where the bot's facts as a whole cannot be read, the pass does not complete, and it is due again after the same waits.
No other unread fact sets a retry of its own, though the retry of another issue's read reads it again too.
One of the snapshot's moves the input when its read works, and the pull request's own `ci`, which the bot reads at GitHub, is asked for again at the next pass that judges the repository.
It then asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow.Evaluate`), and posts changed verdicts.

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
