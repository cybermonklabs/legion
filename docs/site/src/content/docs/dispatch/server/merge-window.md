---
title: Merge window
---
## Merge window

Set `DISPATCH_MERGE_WINDOW_APPROVAL_CHECK` and `DISPATCH_MERGE_WINDOW_APPROVAL_APP_ID` before any repository's rules require the approval check they name.

Four prerequisites come before a repository is named in `DISPATCH_MERGE_WINDOW_REPOS`, the last only where its rules require a code owner's review:

- GitHub sends `merge_group` only to an App that holds Merge queues read and subscribes to the event.
  Until the deployed App has that grant and subscription, merge groups come only from the reconcile's queue read.

- Before enabling a repository, verify that the deployed App can read `mergeQueue`, `stack` and the writers' reviews.
  Use the deployed App's own installation token for these checks, not a `gh` credential.
  Measure a complete read of the repository, which its first pass makes, with that token before any ruleset requires `merge-window`.
  The pass's `dispatch: merge window reconcile pass` line gives its queries, points and wall time.

- Grant the App Checks write for that repository, so the evaluator can post the `merge-window` check run.

- Where the default branch's rules require a code owner's review, the App reads the CODEOWNERS file and each pull request's changed files with Contents and Pull requests read.
  It reads no team's members, which needs an organization permission: for a file a team owns, the pull request's `reviewDecision`, which GitHub computes with team code owners included, answers.

Two different push deliveries in the same second can mark the same base branch because GitHub's timestamp and destination cannot distinguish a replay from a return to the same tip.
A complete changed-file list is read again once it is six hours old, even while its head and base branch name hold: an ordinary merge to the base can change GitHub's list at the same head.

GitHub counts no approval from an account that cannot write to the repository, but a public repository accepts reviews from any account.

A stack's chain of base branches steps onto no fork's pull request, since a fork's head branch can share a layer's name.

GitHub's events keep the window's state ([`window_apply.go`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_apply.go)), and the window's repair pass (`WindowReconcile.Repair`) stamps `read_at` with the pass's start only where the delivery durable is bound and holds no window event the window has not applied: its acknowledgement floor has reached the stream's last sequence read at that start, or the stream holds nothing for it, undelivered or unacknowledged.
The floor moves only on a message the durable's filters take, and the stream carries the agent, Dispatch, Slack and CI subjects they leave out, so one message of another lane after the last window event leaves a caught-up durable below that sequence.
After a push to the base, GitHub can answer a pull request's `mergeable` with `UNKNOWN` while it computes the merges, so a complete read that leaves an open pull request with no answer owes another complete read at the next pass, up to three more at that base (`windowUnknownReads`): one measurement on agent-infra read 87 of 100 open pull requests `UNKNOWN` 12 seconds after a push to main, and none 78 seconds after it.

A fall of the delivery durable's `NumPending` between two first deliveries by more than the one delivery takes records a gap of the window's events (`intakeDelivery.checkMissed`): only a delivery lowers that count by one and only a stored message raises it, so a larger fall means messages left the stream before their delivery, by a purge, an expiry or a loss.
A purge while no intake runs, or one that as many new messages mask between two deliveries, shows no fall; the slow reconcile, which reads each repository whole once an hour, bounds it.
A failed HTTP delivery never reaches the stream; Dispatch's webhook redelivery sweep has GitHub send it again, and the window applies it then.
A lost event that leaves no other evidence, a dismissal or request for changes, a draft flip, a retarget or stack change, a close, or an `opened` of a pull request no other event names, is caught by a gap where one is recorded, and otherwise by the slow reconcile, so no lost event leaves a pull request's state wrong longer than an hour.

The open pull request list the reconcile reads is GitHub's own record of open pull requests and their reviews, unlike the search index, which can trail an approval and omit an approved pull request.

The approval check's read filters check suites by the App alone: GitHub's suite filter by name (`CheckSuiteFilter.checkName`) selects a suite by its own name, not by a run's, and on 2026-12-07 it answered no suite at a head of cybermonklabs/legion where the runs' filter by that name (`CheckRunFilter.checkName`) found three runs.

For repositories whose merge bot is enabled, body-claim freshness uses GitHub's `lastEditedAt`, because reviews and comments can advance `updatedAt` without changing the body.
A missed body-edit event still needs repair even when the head has not moved.

A truncated webhook body does not establish that its omitted text names no Dispatch issue.
For a head in the pull request's own repository, a truncated event without the current parser's inputs from the whole body leaves the existing attribution standing until a complete read can decide.

GitHub can name a deleted fork's head repository as null.
That is an answered absence of attribution and of a merge-bot claim, not an unread repository that needs another request.

A failed read of commit messages cannot establish that the pull request names no issue, so incomplete attribution keeps the existing issue.
A permanent refusal can end ordinary reconciliation retries without making the attribution complete.
It does not settle an already-owed issue-link read.

An App has one check suite at a commit unless it creates more, and the runs' filter answers one run in a suite, so the read asks for two suites and two runs in each (`windowApprovalCheckPage`).

GitHub can return a review with no author after its account is deleted ([a reported null author for a deleted account](https://github.com/anthropics/claude-code-action/pull/1490)), so the window has no reviewer to credit and leaves the review out.

GitHub budgets each installation's primary GraphQL points and REST calls apart, and the [shared ledger](/legion/dispatch/server/processes/#running-more-than-one-process) holds reads under that installation's limit before they are sent (`github_rate_limits`).
GitHub documents a secondary limit of 2,000 GraphQL points a minute and prices a query without a mutation at one point of it ([GitHub's secondary rate limits](https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api#secondary-rate-limits)).
On 2026-12-07 GitHub's dry run (`rateLimit(dryRun: true)`) priced a list page of cybermonklabs/legion at 1 primary point, without the approval check's selection.
The same day it priced the approval check's selection alone on a list page of 100 of that repository's open pull requests: 4 points with two suites and two runs in each, which the read asks (`windowApprovalCheckPage`), 4 with two suites and one run, 3 with one of each and 7 with five of each, against 1 point for the page without the selection.
An installation has 5,000 primary points an hour (more as the organization grows, up to 12,500, or 10,000 on Enterprise Cloud).

### GitHub readiness observations

GitHub's review aggregate, effective rules and check rollup can lag a delivered change, so the readiness reader keeps the affected facts unread until a read reflects that change.

To roll back the readiness reader, redeploy the previous image.
Keep the tables and their migration record.
For a database rollback in a maintenance window, stop all processes that use the reader before running the [readiness down migration](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/store/migrations/20261223121654_window_github_readiness.down.sql).
It discards the observations and deletes the migration record in the same transaction so a later release can create the storage again.

### The `merge-window` check run

When approval is by review, the window counts it as GitHub counts it under rules that neither dismiss an approval on a push nor require an approval of the last push: an approving review GitHub has not dismissed counts at every later head, after an ordinary commit, a merge of the base or of another branch, a merge of three or more parents, and a rebase or force push alike.
A review GitHub dismissed counts for nothing.
In review approval mode, a writer's request for changes stands at every head until that writer approves or GitHub dismisses it.
When the base's rules require the configured approval check, that check supplies approval instead.

A pull request that is not in the merge queue waits while its merge would add a conflict to an entry that a queue read found in the queue at its head and that lands on the default branch, whatever that entry's rank, until that entry leaves the queue, and the check names that entry as the holder: the queue lands the entry first, so the pull request could not merge before it, and GitHub would only take it out of the queue later for the conflict.

A layer of a stack enters the queue only after every layer below it, and GitHub queues a layer with the layers below it, so under a queue cap a layer is freed only where each layer below it in its landing run is queued or freed in the same pass: a lower layer takes its place before any layer above it, and a stack whose bottom is not ready while its top is takes places only after every ready pull request.

A passing verdict for another pull request at the same head cannot establish that a pull request's own stack is current or that its queue place was read under strict head checks.
A pull request missing either keeps its own verdict and is not offered to the merge bot.
Under a queue cap, a head whose check still fails for that reason takes no place: the cap cannot free a head that its own check holds.
At any other shared head, a pull request that may already be in the queue still takes a place, even when another pull request fails that head's check.

A run that the window judges `Not judged` can still be published as a conflict with the default branch.
Only a base-settled run qualifies: the worker has confirmed that its landing conflicts with the default branch and answered every conflict question of that run, and none of the run's own facts remains unread.
Those facts include its delivery rank, readiness and stack, and its queue place at that head under strict head checks.
GitHub blocks that landing until the default branch is merged in, whatever missing facts about other pull requests later say.
The published conflict counts as a success, but changes no internal verdict: unread-fact replay, other pull requests at the head, queue-cap allocation and merge-bot admission keep their existing judgments.
At a head with no queued pull request, another failing verdict still fails the shared check.

An evaluator must run and reach its database and GitHub to replace an existing failure with a success.
While all Dispatch processes are down, the existing check stays.
The Legion merger merges on a `merge-window` success (`packages/daemon/internal/prompts/roles/merger.md`, step 1).

GitHub's check-run API takes no idempotency key, so each create sends `external_id` `<head>:<attempt>`, where `<attempt>` is the id of the attempt's row in `merge_window_post_attempts`.
A create of a success holds its head from before it is sent until 75 seconds after its reservation (`mergewindow.createHeld`: the minute its send may last, the ten seconds GitHub works on a request at most, and five of room for clocks), the longest it can still become a run, so a pass that a rolling update or a lost lease cuts off during the create leaves the hold behind.
A create or a patch is sent only until a minute after its attempt's reservation (`mergewindow.postSendBy`): the client sends nothing of it later, and GitHub ends its work on a request within ten seconds, as it documents.
Create and patch attempts share limits of 60 per rolling minute and 480 per rolling hour across every repository and replica on one App installation, below GitHub's [secondary limits](https://docs.github.com/en/rest/using-the-rest-api/rate-limits-for-the-rest-api#about-secondary-rate-limits) of 80 content-generating requests a minute and 500 an hour.

A hold that revokes a pass, a failure at a head whose posted run passes or is not confirmed, or at a head with a write not yet settled, such as a success create whose answer was lost, posts just before the first freeing run of its own repository, so GitHub never shows passing both a pull request just freed and one that the same change now holds: held by it, waiting for the queue cap's place it takes, or Not judged on a question about it.
Among the freeing runs, as among the holds, merge-group acknowledgements post before ordinary pull-request heads: their entries are already in the queue, their verdict holds the queue, and their check has no delivery rank.

Queue-position ordering selects the first eligible slot among groups; it does not guarantee a post before destruction or timeout when the create and patch limits stay exhausted.

The production App needs Checks write and, for merge-group deliveries, Merge queues read and the `merge_group` event.
The deployment and GitHub ruleset stay unchanged until those changes are approved for the App and installations that will run the window.
GitHub holds each merge-group commit to every required check for 180 minutes (the ruleset's `check_response_timeout_minutes`), so once the check is required a Dispatch down that long fails every merge group; a merge group's success needs no read and no worker.
Until a ruleset requires `merge-window`, GitHub shows the check on approved pull requests but does not block a merge on its result.
In this shadow mode, a Legion merger still waits before adding a pull request to the merge queue if the window holds it.

### The named check publisher

During a rolling deployment, an older build counts only `merge_window_post_attempts` toward the installation's create and patch limits.

Each run the publisher creates has the check's own name, so the caller gives each named check a name distinct from `merge-window` and from the App's other checks; the publisher does not refuse `merge-window`.

### The one removal of a queue's tail

When a queue cap first applies to a repository, the entries behind every merge group GitHub is building leave the queue once, from the tail, and wait outside it by rank; after that removal, a queued entry lands.
`envoy-dispatch merge-window-tail <owner/name>` prints the plan for a configured repository at that effective cap, from one read-only transaction over the database `DATABASE_URL` names.
It writes nothing and dequeues nothing: a role runs it once per repository after the cap first applies, and dequeues its listed entries tail first with a Legion App that may dequeue.
GitHub starts building entries while the removal runs, so before each dequeue the role reads that entry again, and dequeues it only while it is still `QUEUED` and behind every entry that is not; otherwise it stops and runs `merge-window-tail` again for a new plan.

### The decision journal

An issue's design gates change with no Dispatch event, on purpose: an event would feed the daemon's intake with facts it caused.

