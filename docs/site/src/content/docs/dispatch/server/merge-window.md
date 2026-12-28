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
Its queries, points and time are totals over every repository of the pass; the `dispatch: merge window repository read` line gives the `wall` time of that repository's read, without its reads of changed files.
A `merge window: answered conflict questions` line of the conflict worker belongs to the `dispatch: merge window pass` line whose `ask_by` equals its `deadline`.
In the pass line's `requests` field, an empty `installation` means that the client did not know it, and `answer` 0 that no HTTP response came.
The Envoy App's manifest (`scripts/github-apps/envoy.json`) subscribes to no `repository_ruleset` event, so each repair pass must read the default branch's rules, or the window judges a newly required check by the old ones.

GitHub's push time has whole seconds, so a force push, or a push that creates or deletes the branch, still invalidates the branch's saved file lists when it has the same time as the last recorded push: it can be a return to an earlier tip.
A complete changed-file list can be read again once it is `windowFileMaxAge` old, even at an unchanged head and base branch name, because an ordinary base merge can change GitHub's list.
Keep `windowFileReadTimeout` below `windowFileReadsLeast`, so the first listing ends at its own bound and leaves time for the next pull request.
Keep `windowPushCommitsWhole` at or below GitHub's [push-payload commit limit](https://docs.github.com/en/webhooks/webhook-events-and-payloads#push): a payload at that limit can omit the commit that changed CODEOWNERS.

<<<<<<< 751a8d44d2c92120fe3b6b5c56a91d61b63e6a4c
When you add draft or stack fields of a pull request, roll the listener before Dispatch, or Dispatch can judge a new head by a missing or an old value.
Do not roll the listener back alone to a build that omits the push's `forced` flag: where the envelope carries no GitHub body, a changed branch tip without that flag invalidates its saved file lists even for an ordinary push.
A Dispatch build that ignores those invalidations can judge by a stale file list, and no command refreshes the lists.
So before you return to one, switch the window off:
=======
`pull_request_heads` records a pull request's current head and branches.
Other tables hold the window's observations.
`pull_request_reviews` holds each reviewer's latest opinion, by submission time then review ID, and whether a writers-only read of GitHub returned it (`write_access`).
`pull_request_window_facts` holds draft, fork, stack, queue, closed-head and head/base mergeability observations.
With an approval check configured, it also stores the reconcile's last read of that check (migration `20261207014407`):
the head the read was at, the check's name, and GitHub's newest run of it by the configured App there, its id, App, conclusion and completion time, or none.
Beside that read it keeps the greatest run id of the check that a read has answered (`approval_check_answered`), which only the reconcile's write of a read writes, the greatest run id that the CI intake's view of the head asked a read for (`approval_check_asked`), which no read writes, and when the last ask was recorded, until a read of the open pull request that began after the ask, or the refresh that took the ask, ends it.
`pull_request_window_checks` holds the window's view of a head's checks (below) by pull request and head.
`merge_window_repositories` holds the default branch, its head, its required check names, the App each rule pins a required check to and whether a merge_queue rule applies (`required_check_apps` and `merge_queue`, migration `20261218084107`), and the pull_request rules' review requirements (migration `20261219115016`).
It records the highest required approval count and whether any rule requires a code owner's review, approval of the last push, all threads resolved or, through a `required_reviewers` entry, at least one approval.
It also holds the time of the last complete read and whether it found the repository private (`private`, migration `20261222135801`; null where no read of this release recorded it, which the check reads as public).
`merge_window_merge_groups` holds each merge group until it is destroyed and the webhook replay period has passed.
A queue read supplies only fallback group metadata;
a later GitHub event replaces that fallback, and neither another event nor another queue read replaces already recorded GitHub metadata (`delivery.recordWindowMergeGroup`).
[`TestedBases`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/tested_bases.go) accepts the event's base, not the queue fallback.
A queue read marks a group destroyed if no entry heads it and its record is more than an hour old.
This has the same effect as GitHub's destroyed event.
A headless entry prevents this prune unless it is `QUEUED` or `UNMERGEABLE` with a read pull request.
Other headless states, including unknown states, and headless incomplete entries still keep groups open.
A present head is always recorded and protected.
The newest `merge_bot_queue_reads` row with non-null `entries` holds each repository's merge queue as the last read of it found it, front first:
each entry's pull request and head, its place and its state as GitHub numbers and names them, its head commit where GitHub builds it a merge group, and whether a client put it in against a held verdict, the check the window posted at that head a failure when a read first found the entry there.
Database compatibility writes keep `merge_window_queues` synchronized for an earlier build; removing it requires a later release's equality and deployed-build proof.
`merge_window_code_owners` holds, for a repository whose rules require a code owner's review, the complete read's last read of its CODEOWNERS file at the default branch's head, the first of `.github/CODEOWNERS`, `CODEOWNERS` and `docs/CODEOWNERS` that holds one, or why the read failed;
a failed read keeps a good read at the same head.
The CODEOWNERS query uses the same bounded retries as the other GitHub fact reads.
`pull_request_window_files` holds, for each open pull request the window reads in such a repository, its changed files at the head and base they were read at, a renamed file's earlier path too, or why the read failed.
A pass reads these lists for every repository it read, a complete read or a repair, after the repository reads and mergeability repair.
It chooses pull requests within 10 seconds, in the order it read the repositories.
A repository not chosen in time waits for the next pass and is named in a warning (`readPassFiles`).
The pass then reads until the later of its four-minute deadline and 35 seconds after choosing ends.
At its longest, 4 minutes 45 seconds (`windowPassMost`), the pass still leaves 15 seconds before the next is due.
It chooses at most 100 pull requests per repository, taking ordinary missing lists before catch-up lists.
Within either group it chooses pull requests whose readiness waits for code owners (`mergewindow.Ready` answers `code_owners`), then the rest.
Within each part, it takes lists that never failed at their head and base in number order, then the least recently failed (`merge_window_file_failures`).
The refresh that confirms a pull request's approval reads them too.
Both process ordinary work across the repositories they read before spending the time left on upgrade catch-up.
In each group, a pass reads every repository's readiness-blocking lists, in repository read order, before reading any of the remaining lists.
After missing and catch-up lists, the pass uses its remaining file-read time to reread up to ten complete lists across the repositories it read, oldest first.
A list becomes eligible at six hours old, even if its head and base branch name have not changed: an ordinary merge to the base can change GitHub's list at the same head.
A backlog can delay the reread past six hours.
The window keeps using the last complete list until a complete reread replaces it, unless the head, base, or recorded counts invalidate it first.
A failed reread, including a truncated response, defers another attempt for one hour.
A rate limit or the end of the file phase does not start that wait.
Each wakes the evaluator when it records any list.
The window reads a list again if the pull request's head or base branch name changes, if its last pull_request body gives other counts of its change (`changed_files`, `additions`, `deletions`) than the list was read at, if GitHub reports a force push to that base branch, or if that branch is deleted or created.
`merge_window_base_force_pushes` records these base branch events.
A recorded event makes listings that started before it unread, even if those listings finish after it.
Dispatch deduplicates deliveries by their GitHub delivery ID.
Two different deliveries in the same second can mark the same base because GitHub's timestamp and destination cannot distinguish a replay from a return to the same tip.
The next pass or an approval refresh reads the missing list with the normal bounds.
If Dispatch cannot record the invalidation, the push event's whole write fails with it and the event is handed back; past the head write's cap it is parked, and the park keeps the pushed branch owed (`merge_window_base_moves_owed`).
The next repair pass writes that branch's invalidation, marked uncertain, and ends the debt in the same transaction; no replay of the push is needed.
A base move the queue read finds with no push applied gets the same invalidation of the default branch, unless a push event applied the move while the queue was read.
Deploy the listener first.
Then replace Dispatch without overlapping the previous and new merge-window writers, keeping the listener and its delivery queue running.
The previous Dispatch build can acknowledge a push without marking it or finish a file read without checking the mark, so both its intake and file reads must stop before the new build migrates.
An old listener's push that reports a changed tip without the force flag marks its saved lists unread and sends their rereads through the shared catch-up allowance, even after the upgrade finishes.
Do not roll the listener back below this version while the new Dispatch serves the merge window: ordinary pushes would keep marking lists unread.
Before returning to a Dispatch build that ignores invalidations, suspend merge-window decisions and restore cache freshness before resuming them.
The migration treats saved lists as unread on every previously cached base:
neither the default-branch name nor the current branch rules prove that a branch could not move during the lifetime of those lists.
The scheduler and approval refresh share an allowance of 360 catch-up REST request attempts per hour across all repositories and Dispatch processes using the database, including file pages, retries and confirmation reads.
An exhausted allowance opens again one hour after its last admitted request.
A partially read list stays unread and starts over when it can be read again.
The allowance does not apply to normal file reads for new heads or retargets.
Dispatch records a list only if GitHub still reports the expected head and base branch name after listing.
For lists below GitHub's 3,000-entry cap, as for lists at the cap, Dispatch checks that the number of distinct file names matches GitHub's changed-file count.
A mismatch fails the read and leaves the list to be read again, except when the list reaches the cap and GitHub reports more than 3,000 files.
A pass forgets the files and failed file reads of a pull request that is no longer open.
Each page of the list is read within 16 MiB, the bound of the other large GitHub listings.
A page of 100 files past that bound is read again from the first page as pages of 10.
If a page of 10 still exceeds the bound, Dispatch records a missing list as unread and keeps an aged complete list.
One pull request's file read, its pages and the read that confirms its head and base, takes at most 30 seconds, less than the file reads' least time, so the first read of every pass meets its own bound before their end;
a read that bound cuts short records no list, and the reads go on to the next pull request.
A read that fails on its own, its bound among the reasons, records its failure, which puts that pull request behind those in its part whose read never failed there;
a read cut off by the end of file reads, a rate limit, or the catch-up allowance keeps its place.
The end of the file reads stops them where they stand and is no failure of the pass, so a backlog of file lists never keeps a repository's read from completing;
a rate limit ends that repository's file reads and is a failure of the pass unless it occurs during the optional rereads.
The pass log counts completed repository reads (`complete`), whole lists recorded (`files_read`), lists recorded unread because GitHub counts more files than the 3,000 it lists or a page passes the bound (`files_capped`), failed file reads (`files_failed`), and chosen lists left unread (`files_left`), including those held by the catch-up allowance.
It gives the time spent choosing lists (`files_choosing`) and the longest read that recorded a list (`files_longest`).
Changes to reviews, window facts, checks, repository facts, and merge groups notify the evaluator on `dispatch_merge_window`.
Base invalidation wakes it when the branch has an open pull request or saved files.
A complete read writes `merge_window_code_owners` before its repository update wakes the evaluator; a file read wakes it after storing the list.
A queue read that changes which pull requests are queued notifies through the rows it writes in the others, but a write of the queue record alone, as a refresh's queue read makes, wakes no evaluator:
its effect waits for the next timed pass, at most `PassInterval` later, while a complete read wakes the evaluator through its write of `merge_window_repositories`.
An older pull request event does not replace head, draft, fork or stack observations.
A queue move, and a push to a pull request queued or waiting for a queue read, requests a new queue read without asserting membership;
a queue read writes only the rows whose queue place it changes.
A standing approval counts only once a writers-only read of GitHub returns it (`latestOpinionatedReviews(writersOnly: true)`).
GitHub counts no approval from an account that cannot write to the repository, but a public repository accepts reviews from any account.
A review event proves no write access: its approval is kept without write access, counts for nothing, and wakes a refresh, which reads the pull request's reviews writers-only.
A writer's approval therefore counts a refresh after its event:
about two seconds, and up to four minutes and 45 seconds while a repair pass or a complete read and its file reads hold the lease.
While the pull request's reviews are marked unread, as a read that failed leaves them, no refresh reads them, and the approval counts only at a later pass's read of the pull request that no event fences off:
a complete read whose list read of it is fenced off reads it again directly, which narrows that wait and does not end it.
The first snapshot of the repository that an evaluator pass reads after the approval counts is the first to hold it.
A pass reads every repository's snapshot before it judges any ([The `merge-window` check run](#the-merge-window-check-run)), so a pass whose read of the repository came before the approval counted uses that earlier snapshot for any verdict it posts, and the write that counted the approval wakes the next pass.
The verdict can therefore follow the approval by one more evaluator pass, and by more where that pass does not judge the repository or its post waits for the check-write limits, a retry or a token mint (same section).
>>>>>>> dcd66947dc63d07e8d9160b54effda00c6102b0c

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
The window keys its own `mergeable` answers by head and base branch name, not by the base commit, so after a push to the base each of them is GitHub's at the old base.
GitHub can answer `mergeable` with `UNKNOWN` while it computes the merges after such a push, so a complete read after a push to the default branch that leaves a pull request with no stored answer at its head owes more, up to `windowUnknownReads` at that base.
Only a pull request that the complete read itself wrote counts as unanswered (`mergeable_read_at`): the read can pass over one with no approval, and counting that one would add reads that answer nothing.
Where many are unanswered, a complete read takes fewer queries than owed direct reads, because the open list answers 100 pull requests in a query and a direct read answers 20.
One measurement found 87 of 100 open pull requests `UNKNOWN` 12 seconds after a push to the base, and none 78 seconds after it.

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
To roll back the reader, redeploy the previous image and keep its tables and migration record.
For a database rollback, deploy the previous image first, since a step-off start, `migrate` or a migrating subcommand of this build applies the migration again.
Then stop every process of this build, and run the [readiness down migration](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261223121654_window_github_readiness.down.sql) with [the command for every down file](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/README.md#migration-guardrails).
The file removes its migration record in the same transaction as the storage, so a later release can recreate it.

### The `merge-window` check run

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
GitHub answers the queue in pages, so a queue that moves between two of them can be read torn: an order that disagrees with GitHub's positions counts as unread.

GitHub blocks a pull request that conflicts with the default branch until the conflict is resolved, whatever the window has not read about other pull requests.
So a pull request that nothing holds, with a confirmed base conflict, every conflict question of its run answered and every fact of its own landing read, is published as that conflict, which does not fail the check, rather than as `Not judged`, unless the merge bot's facts are unread or the ready pull request of the highest rank at its head passes.
Only the published verdict changes: the queue cap and the replay of unread facts still count the pull request as not judged.
On a public repository, issue-link advice must read the same for a pull request of a private project's issue whose rank is read as for one with no issue, because the check is public.

The merge bot's view keeps an answer only while the CI records that it rests on keep their version (`mergebot.TakeCache`, `cistore.RecordRevisions`).
A spelling leaves the version once it is the bucket's MaxAge old, even before the server removes it, and the settler's read of the head leaves it out of its fold from the same moment.
In the event serving mode an answer that rests on CI is not kept: no version guards it there, so each pass that judges the repository reads it again.
For a snapshot read in the legacy serving mode, the view keeps an answer only if the watch's local generation stays unchanged across its results read; unrelated writes after that read do not invalidate it.

A fact of the bot's that the pass cannot read, an issue's results or design gate whose read failed among them, makes each verdict it could change not judged.
After a failed read of an issue's results or design gate the pass is due again by itself, since no input of the window moves when that read works again: 5 seconds after the pass ends at first, and at most a minute, or at the end of a mint hold that is later for a replica with no cached check token.
No other unread fact sets such a retry.
One of the snapshot's moves the input when its read works, and the pull request's own `ci`, which the bot reads at GitHub, is asked for again at the next pass that judges the repository.
It then asks the conflict questions its verdicts need (64 to a request, four requests at once), judges each head (`mergewindow.Evaluate`), and posts changed verdicts.

A changed pass clears the shared completed input before it posts, and only a complete pass writes it again, so neither a partial pass nor another replica skips a stale verdict.
An evaluator must run and reach its database and GitHub to replace an existing failure with a success.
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

A failure that revokes a recorded pass is ordered before its repository's first success, to keep GitHub from showing as passing both a pull request just freed and one that the same change holds.
A failed post of that failure can leave the old success standing until a later pass.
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
