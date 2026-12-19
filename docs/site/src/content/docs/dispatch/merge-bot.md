---
title: Merge bot
description: How the merge bot chooses ready heads, tests exact groups, recovers staging work, and reports the evidence it uses.
sidebar:
  order: 8
---

The merge bot records groups of ready pull-request heads and tests their exact combined tree.
Its GitHub reads run outside the merge-window evaluator's passes. Each repository has one mode:

- **Off** performs no merge-bot work.
- **Print** records changed proposals, queue outcomes and failed-run causes. It creates no branch,
  starts no CI run and enqueues or merges no pull request.
- **Stage** also builds and pushes staging refs, observes their workflow runs and records results.
  In dispatch CI mode, it dispatches `ci.yaml` on each staging ref. It writes no queue entry or
  `merge-bot` check.
- **Land** also posts the `merge-bot` check, and starts CI when the final tree needs its own
  test: in staging CI mode through `ci.yaml`'s intent dispatch, in dispatch CI mode through the
  same `merge-bot-staging` dispatch that stage mode uses.

Production remains off or print until the owner's cutover approval. The implemented mode surfaces
are [Bot](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/bot.go)
and [newMergeBot](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/merge_bot.go).

## Configuration

The [configuration reference](/legion/dispatch/reference/configuration/) is generated from
`envoy-dispatch settings`. The settings take effect at startup:

- `DISPATCH_MERGE_BOT_MODES` accepts comma-separated `owner/name=off|print|stage|land` entries.
  Names are trimmed, lowercased, unique and present in `DISPATCH_MERGE_WINDOW_REPOS`.
  An omitted repository is off. A blank setting leaves every repository off.
- `DISPATCH_MERGE_BOT_GROUP_SIZES` accepts `owner/name=N` for each enabled repository.
  N is a whole number from 1 through 2147483647, both included; stage and land require N at most
  64, matching the staging worker. An oversized stage or land setting refuses startup without
  echoing its value. A blank setting is valid only when every repository is off. The bot takes
  at most N compatible ready heads in delivery-rank order.
- `DISPATCH_MERGE_BOT_CI` selects `staging` (the default) or `dispatch`. Dispatch uses the
  dispatched run's `ci-ok (dispatch)` result, on the staging ref and on a final merge group whose
  tree differs from the tested tree, and does not retry failed tests by input key.
- `DISPATCH_MERGE_BOT_RETRY_RECORD` is off unless explicitly set to `on`.
  Off reads no flaky-test confirmation and admits no flaky-test retry. The row describes its activation
  prerequisite and the refusal for an invalid value.

The generated rows specify complete accepted syntax, omissions and startup refusals. They come
from the [registered setting declarations](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings_merge_window.go),
[ParseModes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/modes.go),
[ParseGroupSizes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/size.go)
and the retry gate in [FlakyRecordFor](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotgithub/flaky_record.go).

GitHub's queue capacity and recorded outcomes do not change N. A label, numeric level or fix of
`main` does not jump the shared delivery-rank order. Among equally ranked heads, the earliest
readiness comes first, then the pull-request number. Infra component inputs are documented in
the [Envoy infrastructure guide](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md).

## Readiness and issue acceptance

A candidate needs an affirmative mergeability answer for its current head and base branch, not
merely the window's readiness from being in the queue. For `cybermonklabs/legion`, the bot
requires `REQUIRED_CHECKS` in `.github/scripts/workflow_paths.py` alongside the ruleset's checks.
Its current head needs strict success for `ci-ok` and `pr-title`, and also `private-names`
when its base is the default branch. A stacked layer stages without `private-names`.
Slice 3's queue writer will require that check at every exact head before queue entry; this stage
enforces no queue-entry gate. Neutral and skipped runs do not count.
Readiness excludes the window's `merge-window` check and the bot's `merge-bot` check.

Issue acceptance is a separate fact from the `before_merge` checks. The bot reads the newest
plan and the step records that `dispatch steps` prints. If the plan contains `acceptance:owner`,
each such step's newest matching run in that plan's generation must have passed and recorded
its full accepted commit. That commit must be the current head or satisfy the Git proof below.

For an earlier accepted commit, the conflict worker's `ForwardMergeOnly` answer must prove that
it is an ancestor of the current head. Every added commit not contained in the judged base
history must be a two-parent merge with a parent in that history; re-merging those parents must
be conflict-free and reproduce the recorded tree. The proof uses the pull request's own base
branch, including a lower layer's branch in a stack. An own change does not inherit acceptance.
This is a clean-base-merge Git proof, not the window's approval-check-mode or independent-review
coverage decision. The window's approval rule remains a separate readiness condition.

A default plan is a plan too. An issue with no plan or no `acceptance:owner` step, or a pull
request with no Dispatch issue, has no acceptance requirement.

A missing required pass produces `issue_acceptance_not_passed`, separately from
`issue_results_not_passed` for `before_merge`. A failed plan, step, carry or check read leaves the
facts unread and the head out. These fixed reasons contain no private step, test or issue detail.

The same [Ready](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/ready.go)
facts reach [Build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/group.go)
in stage-mode proposals. [SelectStagingCandidates](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_selection.go)
admits current ready members or re-read beyond-size heads, not a head excluded by acceptance.

### Where the bot's CI evidence comes from

The bot reads a pull request's issue results only after Ready passed at the head its checks were
read at. For each `before_merge` check that CI proves (`ci_check`), that read answers from the
window's snapshot of the same pull request, the lists Ready has just judged, and asks GitHub for no
check run:

- a run the snapshot holds failed, a cancelled run among them, or still running fails the check;
- a run that concluded success passes it;
- a neutral or skipped run, or no run of that name, fails it, as a run that proves nothing does.

Three cases fail closed, since the snapshot cannot stand in for GitHub's check runs there: a commit
status named like the check, because the snapshot merges a status with the check runs of its name;
a head commit that also heads a pull request of the issue in another repository, of which the
snapshot holds no view; and a snapshot read at another head. Each leaves the pull request out with
`issue_results_not_passed`, unless the ordinary read below decides the check.

Where a check of the issue names branches, the bot also makes the ordinary read, which names no
commit and reads check runs from GitHub as the results routes do. Where that read holds the asked
pull request as a subject of a check CI proves, the answer it read from GitHub decides that check,
not the snapshot. The routes, `?at=` included, read check runs from GitHub.

Each step that read results for the window's judgements logs
`dispatch: merge bot: read the issues' results` with `reads`, `failed`, `ci_reads`, `ci_heads` and
`issues`. It counts those reads, one for each pull request with an issue that Ready passed in a
judgement, and not the read at a staging conclusion. `ci_heads` is the number of heads the counted
reads selected for checks CI proves: a read that listed check runs listed each of them once.

### The bot's budget of GitHub calls

The bot's own GitHub REST calls on an installation stay within **750 in any sixty minutes**, 5% of
the 15,000 an hour GitHub gives an installation, across every Dispatch process.
Every call whose context carries the bot's caller kind, `merge_bot`, spends one call of that budget
before it is sent, and the GitHub client sends no read once the budget holds no call.
A write (any method but GET and HEAD) spends one call too but is never held, since a write held part
way through a sequence (the merge after a member's `merge-bot` success, say) would leave GitHub as
no step means it: a write past an empty budget leaves it below zero, and the reads after it wait
the longer. Writes are a few calls per merged pull request, so the bound is 750 in any sixty minutes
unless the bot's writes alone pass it.
The budget is a token bucket in `github_caller_budgets`, read and written on the database's clock:
it holds at most 75 calls at once and refills at 675 an hour.
A budget that cannot be read holds a read too; a write is sent, and logged.

A step whose results read the budget held records no group, keeps its judgement and keeps the
results it read before the hold, and logs
`dispatch: merge bot: the bot's GitHub budget held a results read, or could not be read; the step records no group and keeps the judgement and the reads it made`.
The next step reads only the pull requests not yet read, so a record needs each read once however
often the budget holds it. Within one record, the read of an issue's checks that names no commit,
made where a check names branches, is made once for the issue, not once for each pull request.
A readiness read at a staging's conclusion that the budget held leaves the staging waiting, a
merge-base read the budget held spends no CI send of a tested-tree check, and a cancelled job's
annotation read the budget held leaves the run's jobs unread; the next step reads again. An
outcome read the budget held fails as any failed GitHub read does, and is read again at the next
claim.

The budget bounds the bot's calls alone.
No other caller has one: an agent's call through the GitHub proxy, a route's call, and every other
loop of Dispatch go to GitHub whatever the bot has spent, and so do the App's own calls and
GraphQL queries, which GitHub charges apart from an installation's REST calls. A cached lookup that
serves every caller waiting on it spends no budget, even where the bot started it, so the bot's
hold never reaches a caller waiting on the same lookup.
`envoy_dispatch_github_requests_total{caller="merge_bot"}` counts the calls the bot sent.

## Mergeability freshness

GitHub's `CONFLICTING` answer records the head and base branch and clears the affirmative answer.
`MERGEABLE` records the affirmative pair and clears the conflicting pair. `UNKNOWN`, null or an
absent answer clears the affirmative pair but retains a known conflict. A push or retarget cannot
reuse an answer from another head and base-branch pair.

When any configured repository is in print, stage or land mode, boot reads the database clock
before starting its loops. A failed clock read stops boot. That process accepts an affirmative pair
only when its dedicated `mergeable_read_at` is at or after the cutoff. The timestamp comes from the query's
database-clock start and is written under the event fence. An unrelated `updated_at` write or an
old process's `UNKNOWN` write cannot establish freshness.

Each process with an enabled bot publishes its exact cutoff in `server_process_mergeable_barriers`.
Its `server_processes` heartbeat and live window determine liveness. Every evaluator retains its
own cutoff. Reconcile holders repair against the greater of their own cutoff and the newest live
enabled-bot cutoff, including when that holder's repositories are off.

Before unbounded list and review work, each reconcile pass reads at most 20 stale current-head
candidates, oldest dedicated read time first. C stable stale candidates receive a fresh read within
`ceil(C / 20)` successful lease passes on the five-minute cadence. A pass has a four-minute deadline.
The two-second wake gap can finish pending batches sooner. This bound assumes GitHub and database
availability and no event that fences out the read. Failed, fenced or omitted aliases stay
unstamped for another pass.

Without an enabled bot repository, boot reads no barrier clock and no targeted stale read runs.
Ordinary mergeability reads still write the dedicated timestamp in every mode. The window's conflict
policy is independent of the bot's freshness cutoff.

## Exact groups and staging refs

The store admits one in-flight staging per repository. Its inputs are an explicit base and an
ordered sequence of pull-request numbers and immutable heads. The worker creates one squash
commit per member in that order and returns each commit, the final commit and its tree. For a
stacked member it first checks that the upper head contains its recorded lower head, then merges
using that lower head as the merge base.

The bot writes each numbered push intent before sending it. A contents-write installation token
is used for the worker's fetch/build, push and later ref deletion; it is not persisted in staging
rows. The ref is `automation/merge-bot/<lowercase UUIDv7>/<positive push number>`. On a send, the
worker rebuilds the chain and refuses to push if it no longer matches the persisted staging SHA.
Its create-only push accepts a retry only when the remote ref already points at that exact SHA.
The worker does not consult the CI workflow-dispatch journal to recover a staging push.

Ended staging refs become eligible for deletion after **6 hours**, measured from `ended_at` with
database time. Every intended ref of those recorded stagings is checked for deletion, including
a push whose send acknowledgement was lost. A ref already absent counts as deleted; a failed
deletion remains pending for another pass.

These rules are implemented by [startStaging, stagingRequest, tryStagingTransition and finishStagings](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
the worker's [repository.stage and parseStagingRef](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go),
and [StagingRefsToDelete](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging.go).
The `/v1/staging` and `/v1/staging-refs/delete` endpoints are in-cluster worker operations, not
public API routes.

In staging CI mode, run selection binds the exact SHA and numbered ref, and the bot reads
attempt 1 even after a human reruns the run. The judge requires completed jobs and both
`ci-ok (staging)` and `private-names (staging)` to succeed. In dispatch CI mode, the bot
dispatches `ci.yaml` with the staging base and `merge-bot-staging` input and judges the
returned run's `ci-ok (dispatch)` result. A dispatch with no confirmed run ID cannot pass.
In dispatch CI mode the bot mints the repository's Actions: write token, as it mints
Contents: write, before it records a staging, so a missing grant starts no staging. GitHub's
definite refusal of the dispatch (a 4xx answer, a rate limit included) started no run: the bot
releases the push's dispatch claim, records the refusal on the push and sends again at its next
step, without counting an outside cancel. At the **3rd** refusal the staging ends `stalled`, with
GitHub's answer as its cause. Any other start error keeps the claim, since a run may exist.
Before a verdict, the bot records the selected run's completion using database time and
requires fresh readiness for the exact built heads.

A split preserves stacked chains as units and chooses two ordered halves nearest the midpoint
by member count. The bot considers earlier unconsumed halves first. It uses current recorded
admission, exact heads, exclusions, unit holds and cooldowns before starting a half. A matching
half emptied by eligibility can be consumed without an empty staging or throwaway CI run. A
cooldown-blocked half stays pending, and another eligible half can proceed. Fresh head-read
failures also leave the half pending while the latest group's ready members can be considered.
A half whose heads are proven changed or closed is retired under version-fenced publication
locks.

See [splitStaging and startStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
[ReadStagingSelection and SelectStagingCandidates](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_selection.go),
[NextHalf and ConsumeStagingHalf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_halves.go),
and [RetireStagingHalf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_half_facts.go).

## Failure, retry and cause-finding

In dispatch CI mode, the bot does not attribute a test failure to individual members or
retry failed input keys; it splits the group, or holds an indivisible unit as unknown.

A failed job is not automatically blamed on a member.
[FindCause and Cause.Verdict](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/cause.go)
use each failed job's failed-target artifact and the built members' complete changed-file reads.
A target reaches a member when a changed file is a recorded input. The artifact also names
global files, optional global directories and package BUILD files. The producer adds the files
and tools executed by staging CI to each target's inputs. This is graph evidence, not
normalized-error or test-name matching.

- `leaves` names members that alone reach a failed target.
- `splits` applies when a failed target reaches several members without a uniquely attributable
  failure, or the cause is unknown. Stacked chains remain whole.
- `lands` requires known, complete evidence that no member reaches any failed target, and no
  cancellation.
- `runs_again` applies to cancellation when no member is uniquely named and no shared failure
  requires a split.

Missing, unreadable, incomplete or inconsistent job artifacts and changed-file reads produce
unknown evidence, not success. The cause reader excludes the aggregate `ci-ok (staging)` job from failed
targets; other failed jobs need their own artifact and must have failed only in `Judge this leg`.

The [retryPairs](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_judge.go)
reader admits a retry only for a known, complete `leaves` or `splits` cause. Every reached failed
target needs at least one failed input key, every key must be confirmed, and no such target may
already have been retried in that staging. The `main-record` row must match repository, target and
input key, its confirmation must be no later than the original failed attempt's start, and that
run must not be an excluded evidence run. The first run/start context is persisted and reused.
A missing or unreadable record admits no retry.

A retry preserves the staging commit, tree and members. [admitRetry](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_judge.go)
accepts its pass only when the entire run is green and every retry pair has a complete
executed-target record at the same input key. A first retry needs an actually executed
non-cache-hit spawn; a pass at another key, a first retry's cached pass or incomplete execution
evidence does not erase the original failure. Recovery pushes preserve the pairs still owed.
On a `runs_again` or `outside_cancel` restart, a `PASSED` cache hit at the pair's exact key is
accepted only with `PassedRun` from an earlier push of that same staging; without that provenance
it ends `retry_unproven`, with no pass authority, departure, blame or hold, and the group is
eligible to stage again immediately.

Before judging a concluded non-incomplete run, [stagingReadyAtConclusion](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_readiness.go)
uses the bot's latest judged window evaluation. If this process has no judged evaluation yet,
or the window's recorded input has moved past that evaluation, the verdict waits; the stall
bounds still apply. Outside-cancel recovery runs before this read and can restart the same
staging without waiting for a judgement. Once the evaluation matches the recorded input, a
failed read or a fact that is read and fails is not ready.

A moved head keeps the staging's existing run-verdict rule; tree checks reject inactive heads.
In stage mode, a member queued at its staged head, or absent because it merged, is treated the
same way and keeps the run's verdict. In land mode, a queued or missing member is not ready.
Every other still-current staged head needs an admission and ordinary `Ready`, using the
snapshot's required checks and approval policy. Linked issue acceptance and `before_merge`
results are reread using the member's own base. Still-current unreadiness ends the entire
staging `not_ready` regardless of unit count, without splitting it or assigning failure blame.

## Cancelled-group and setup recovery

In staging CI mode, [recoveryOf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_recovery.go)
recognizes cancelled jobs, a failed job with no steps or no failed-step evidence, and setup-only
failures, including `ci-ok (staging)` when it fails only in setup. Dispatch CI mode treats a
completed failed run as unknown rather than classifying its setup or failed-target evidence.
Setup classification uses known workflow
step identities, including GitHub's `Set up job`, plus that job's artifact evidence. Setup
evidence matches the check-run ID, not the display name; it does not search failure-message
words. A real failed work step prevents setup recovery from hiding the test failure.
Beside a setup failure, any other job conclusion except empty, `success`, `neutral`, `skipped`
or `cancelled` is a test failure unless that job is setup-only. In particular, setup plus
`timed_out` work does not rerun as a setup-only failure.
A `cancelled` job becomes `timed_out` only when an annotation matches GitHub's full
`The job running on runner ... has exceeded the maximum execution time of N minutes.`
message and the job's recorded completion minus start is at least N minutes.
Other messages, shorter or unknown durations, and unreadable annotations keep `cancelled`.

The staging reader checks each cancelled job's own check-run annotations. GitHub's
maximum-execution-time annotation changes that job to `timed_out`, which prevents outside-cancel
recovery even beside a cancelled sibling. A timeout observed by the jobs read remains failed work
if the later attribution read cannot read its annotations. Without an observed timeout, a missing
check-run ID or unreadable annotations leave the job cancelled and produce a fallback log.
Ordinary queue reads keep their existing classification.

Recovery pushes the same staging SHA to the next numbered ref. It records each affected job name
once for that push; counts survive new runs, attempts and process restarts. The **third**
observation for any work ends `cancelled_three_times` and records the affected work names for all
members. This does not create an own-failure exclusion, but it starts an infrastructure cooldown.
If no matching run appears more than **10 database-time minutes** after a sent push, the same
counter is advanced for the work `start`. A selected run that disappears from a successfully
read listing on its ref after that grace takes the same path, retaining its selected run id.
An unreadable listing is not evidence that the run disappeared. Production staging claims
are paced at **2 minutes**; the same-SHA recovery is designed to occur within the 15-minute bound.

The loop tries a normal transition before testing a stall deadline, so an available result is
not discarded merely because its deadline passed. [stagingStallReason](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_errors.go)
uses **30 database-time minutes** for the initial build/first-send budget from staging start,
each later push's send budget from its own intent time, and a concluded-run verdict budget from
its first persisted completion observation. Completed jobs alone do not start the last budget.

The stalled writer compares the evaluated [StagingProgress](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_progress.go):
SHA, push number, run, send time and completion time. Another process's progress prevents a
stale stall result. Other transitions compare their expected phase. A lost conditional build
write requests a fresh state read instead of ending the old snapshot stalled.

## Holds and cooldowns

When a `splits` cause leaves only one unit, that unit cannot be divided safely. It ends `unknown`
without naming a member or writing a failure exclusion, even if a known target is reached by
several members of that stacked chain. A uniquely attributed failure takes the ordinary `leaves`
path instead.

An unknown ending holds the exact ordered member numbers and heads while `main` still matches
its base. After the **third unknown ending** of those heads on any bases, the hold requires a
member head change even if `main` moves. A one-unit unknown hold applies to any candidate unit
whose stacked prefix exactly matches it, omitting that prefix and its upper layers while other
units proceed. A strict part of the held unit is not held. The whole-candidate hold reader matches
only the exact full sequence.

`stalled` and `cancelled_three_times` use a separate infrastructure cooldown, not the unknown
hold counter. Consecutive such endings of the same ordered number/head sequence use **30 minutes,
1 hour, 2 hours and 4 hours**, capped at **4 hours**. The deadline is measured from that ending's
database `ended_at`. A different latest terminal verdict resets the next level to one, and
different heads have a different key. Expired cooldowns permit another attempt; changing a
staging ID alone does not reset the level.

One-unit cooldowns can omit their unit from a larger proposal. An exact whole-group cooldown
defers that matching candidate without consuming its half ordinal. The next half read can select
it after expiry. The issue notice includes the database-derived retry deadline; the current
staging API schema does not expose that deadline.

See [StagingHold and StagingUnitHold](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/unknown_stagings.go),
[StagingCooldown and StagingUnitCooldown](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_cooldowns.go),
and [EndUnknownStaging and EndStalledStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/unknown_stagings.go).
If the latest group records a built member as held or draft, or still-current readiness fails
at the end, the staging ends `not_ready` and writes no failure exclusion. The staging loop has no
staging-run cancellation writer; it ignores that run's eventual result.
[`StaleStackError`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go)
names an upper member that lacks its lower head. That member leaves as `stale_stack` and its
unchanged head stays excluded.

[MergeBotTeller.Tell](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/api/merge_bot_tell.go)
queues the issue comment and its deduplication marker in one transaction, keyed by repository,
pull request, head and staging. A failed transaction can be retried; a committed marker prevents
a duplicate comment. A pull request without an issue has a marker with a null comment ID. An
`unknown`, `stalled` or cancellation result reports its real reason, without inventing a failing
test.


## The tested-tree check

Land mode's [treeStep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/tree_check.go)
keeps durable check and CI intents. `bindTreeCheck` binds cumulative ordered queue members to the
merge-group ref. [PassedStagingFor](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/tree_checks.go)
matches their exact ordered numbers and heads to a staging that ended `passed` or `lands`, within
the current queue-stay evidence and queue-read cutoff. An exact match earns `tested_tree` only
when the merge group's root tree equals the recorded staging tree.

An applicable earlier prefix of a tested group receives a failing `merge-bot` check immediately
and starts no CI. A different or unproven final tree receives an in-progress check and its own
CI run. In staging CI mode, that run is `ci.yaml`'s workflow dispatch with the check's intent. In
dispatch CI mode, it is the staging route's dispatch of `ci.yaml` on the merge-group ref, with
`merge-bot-staging: true`, the group's merge base with main as `migration-base`, and the check's
durable dispatch identity. This checks the histories of every queued entry the group can land.
[ci-route.sh](https://github.com/cybermonklabs/legion/blob/main/.github/scripts/ci-route.sh)
refuses a `job` or `two-builds-previous` input beside that identity, so a recovered run selects
the scope the bot intended.
GitHub answers that run's ID, which the claimed send records at once. Missing group
membership can wait **10 minutes** before the decision. For a dispatched final-tree run, only the
canonical run's completed attempt-1 `ci-ok (dispatch)` success at the group's commit passes.

`treeCIRun` binds one canonical run: its workflow dispatch must have the exact commit, durable
identity in its run name, and, in dispatch CI mode, the merge-group branch. A run with no matching
identity is never bound or cancelled. If the response was lost, the bot finds the run by identity:
it waits **2 minutes** after the send, then binds the lowest run id carrying the identity, so a
later copy listed before the bot's own run cannot win. If none is visible after **5 minutes**, it
may send again with the same identity. Where several matching runs exist, the first binding stays
canonical, and only matching unfinished extras can be cancelled. A send is attempted at most
**3 times**, and a merge-base comparison GitHub fails counts as one failed send, so a comparison
that keeps failing ends the check as "CI could not be started". Check posts also have persisted
claims and
read-before-post recovery rather than relying on process memory. The check run's `external_id` is a
stable hash of the intent, not the intent, and the tree-check report omits the intent; only the
title of the run the bot dispatched carries it.

[NewMergeGroups](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/tree_checks.go)
creates head intents only for `passed` or `lands` stagings that ended in land mode. A stage-mode
ending does not mint head checks. Before advancing or reconciling a head intent,
`treeSubjectActive` requires its pull request to remain open, unmerged and at the same head.

The full pass shares a budget of **8 GitHub reads** across unfinished work and reconciliation.
[`budgetedTreeReads`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/tree_read_budget.go)
spends that same budget before each read; persisted phases survive another pass.

## Stored records and reports

`merge_bot_groups` records changed proposals and their omissions. `merge_bot_judgements` fences
each repository's accepted judgement. `merge_bot_outcomes` describes heads that left the queue.
`merge_bot_run_causes` records failed run attempts independently of member outcomes.
`merge_bot_queue_reads` stores exact queue membership.
[recordQueueRead](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/delivery/window_queue.go)
prunes that repository's reads older than **30 days** when recording a new read. The window's
`pull_request_window_facts` stores mergeability pairs and read times.

Staging records preserve ordered members, builds, pushes, cancellations, retries and verdicts.
Departure/comment records preserve their reporting outcome. Stored endings and cooldown counts
derive infrastructure retry deadlines; the current staging API does not return those deadlines.
Tree-check records preserve the subject, member binding, write claims, visible checks and
dispatched run. Migrations document their own tables and columns in SQL headers.
The loop reads the staging it just advanced by repository and staging id, not by sorting
completed history. Ref retention walks a partial index of ended stagings with undeleted refs,
ordered by repository, ending time and id.

All four routes are read-only with respect to GitHub. Their `repo` is `owner/name`; `day` is a real
UTC date in `YYYY-MM-DD` form. The [HTTP API reference](/legion/dispatch/reference/api/) is generated
from the operation descriptions and response schemas:

- `GET /api/v2/merge-bot/groups` reads proposals on that day, oldest first, including N and fixed
  left-out reasons. Issue rank and check details require access to the linked project.
- `GET /api/v2/merge-bot/shadow` compares proposals with actual merge-group runs and queue reads.
  A run's cause comes from its run-cause record. Agreement needs the same base and ordered member
  heads. Missing membership, entry evidence or tests does not imply agreement.
- `GET /api/v2/merge-bot/staging` reads stagings started on that day, including later pushes and
  terminal updates. It returns an empty list when none started. Departure test details and issue
  comment links require visibility of the linked project; this is not a blanket redaction of
  retry target/key fields. The operator's
  `dispatch merge-bot-staging --repo acme/widgets --day 2026-12-07 --json` prints the wire answer.
- `GET /api/v2/merge-bot/tree-checks` reads check intents created on that day, including later
  phase updates. It returns an empty list when none started. Bound members contain only public
  pull-request identities, not private issue rank fields, and no row carries its dispatch intent.

A staging's members are historical membership, not a claim that those heads remain ready now.
A current acceptance refusal appears in the group's `left_out`; it does not fabricate a historical
staging departure. A stored notice claim likewise does not prove comment delivery.

## Operator checks

`merge-bot-check --help` lists its six subcommands. Each subcommand's `--help` describes its
inputs, evidence and refusal rules. Exit statuses are 0 PASS, 1 FAIL, 2 invalid arguments and
3 UNKNOWN for unreadable or empty evidence. `--from-file` reads recorded JSON and `--record`
retains the collected evidence, including an unsuccessful check.

- `required-set` checks the exact required-check set in the repository ruleset, each check pinned
  to the App that posts it, a bypass list that lets only the repository Admin role bypass, through
  a pull request, the ruleset's merge queue on `main`, that no `workflows` rule or classic branch
  protection requires a check on `main`, and that `ci.yaml` on `main`, bound to its git blob hash,
  has no `merge_group` trigger.
- `staging` checks the bound ref/SHA, attempt-1 jobs, required work and shared-cache evidence.
- `github-groups` changes a separately named scratch repository to test merge-group behavior.
  It refuses the production repository. Never use this check as a read-only production query.
- `writer` compares queue entry/removal evidence with the journal, and checks the bypass list as
  `required-set` does.
- `goal` checks group timing, cancellations and new failures on exact landed trees.
- `private-names` checks recorded groups for incorrect omissions caused by the private-name scan.

`dispatch merge-bot-shadow` and `dispatch merge-bot-staging` read one repository and UTC day.
Their `--json` option prints the complete wire record. These commands write nothing to GitHub.
