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
- **Stage** also builds and pushes staging refs, where `ci.yaml`'s push trigger runs each staged
  tree, observes that run and records results. It creates no queue entry or `merge-bot` check. When
  switched from land, it first removes the previous in-flight landing's entries through journalled
  dequeues and discards that staging.
- **Land** also posts the `merge-bot` check and enters a passed group's tested heads into GitHub's
  merge queue. When the final tree needs its own test, it pushes that tree to its own branch, where
  the same push trigger runs it.

The implemented mode surfaces are [Bot](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/bot.go)
and [newMergeBot](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/merge_bot.go).

## Configuration

The [configuration reference](/legion/dispatch/reference/configuration/) is generated from
`envoy-dispatch settings`. The settings take effect at startup:

- `DISPATCH_MERGE_BOT_MODES` accepts comma-separated `owner/name=off|print|stage|drain|land`
  entries. Names are trimmed, lowercased, unique and present in `DISPATCH_MERGE_WINDOW_REPOS`.
  An omitted repository is off. A blank setting leaves every repository off. `drain` finishes what
  `land` started and begins nothing new: an in-flight staging runs on to its verdict and, where it
  started under `land`, its landing, under land's rules; each persisted tree check, CI dispatch
  intent and queue intent finishes; and while a landing is in flight, a merge group GitHub forms
  gets its tree check, since the landing's members merge only on that group's `merge-bot` run.
  Drain records no group, starts no staging, and starts no tree check while no landing is in
  flight. Each staging records the mode it started under, and drain lands only one started under
  `land`: a staging started under `stage` that passes in drain ends with its passing verdict and
  lands nothing, as stage would have, recorded as ended in `drain`. A staging from before the start
  mode was recorded has no start mode, and drain does not land it either, since it may have
  started under `stage`; it ends as a stage-started one does. A repository is drained when the
  three in-flight reads below show nothing unfinished.
- `DISPATCH_MERGE_BOT_GROUP_SIZES` accepts `owner/name=N` for each enabled repository.
  N is a whole number from 1 through 2147483647, both included; stage, drain and land require N
  at most 64, matching the staging worker. An oversized stage, drain or land setting refuses
  startup without echoing its value. A blank setting is valid only when every repository is off.
  The bot takes at most N compatible ready heads in delivery-rank order.
- `DISPATCH_MERGE_BOT_RETRY_RECORD` is off unless explicitly set to `on`.
  Off reads no flaky-test confirmation and admits no flaky-test retry. The row describes its activation
  prerequisite and the refusal for an invalid value.
- `DISPATCH_MERGE_BOT_GATE_ABSENT` defaults to `block`. Set it to `allow` only while
  older daemons are being upgraded: absent or legacy publications are admitted and logged.
  A published closed or unknown gate still blocks. Dispatch stores a publication's `open` only
  from the issue's Legion daemon's own broker token (it holds `legion-status` and proves the
  daemon's session), and stores any other publication as absent, a shared token that names the
  daemon's session included. So under `block`, only a daemon on `dispatch_token_broker` can open
  a gate.
- `DISPATCH_MERGE_BOT_APP_CLIENT_ID`, `DISPATCH_MERGE_BOT_APP_ID` and `DISPATCH_MERGE_BOT_APP_PEM_B64`
  give the bot a GitHub App of its own; set one and all three are required. Every GitHub write the
  bot makes is then made as that App: the staging pushes, the `merge-bot` check runs, and the queue
  entries and removals. Each write mints a token of that App that names one repository and holds
  only the permission the write needs: Checks write, or Contents write. A queue write holds
  Contents write with Pull requests write, and a staging push holds Contents write. Each adds
  Workflows write for a member whose file list does not show that it changes no workflow ("Exact
  groups and staging refs", below): GitHub refuses an App's push of such a change, and its queue
  entry, without it. The push's own run is the staging's CI, so the App needs no Actions write.
  In stage and land mode the App needs every one of those writes granted on each repository the
  bot lands in, Workflows write included: without it the bot starts no staging and logs
  `dispatch: merge bot: staging needs Workflows: write`.
  The bot's reads stay on Dispatch's own App and take the bot's own check runs and queue events to
  be the bot App's. The staging worker fetches with the push token too. With none of the three set,
  the bot writes as Dispatch's own App, which then needs the same writes in stage and land mode,
  Workflows write included: the check before a staging starts reads that App's grant for Contents
  and Workflows write, and starts no staging without them. The
  `dispatch: merge window on` line names the App the bot writes as in `merge_bot_app_id`: the bot
  App's ID, or `DISPATCH_APP_ID` where none of the three is set, which logs 0 when
  `DISPATCH_APP_ID` is unset too.

  A ruleset that requires `merge-bot` from one App takes that App's check runs, and its commit
  statuses of that name, as the requirement's result, so the bot's App is the App such a ruleset
  names. The bot tells its own work by its App alone: any check run of the name with its intent,
  and any queue entry or removal, made with a token of its App counts as the bot's. So the
  requirement holds only while the bot is the one holder of its App's tokens that can write check
  runs or commit statuses. Where the bot's App is also an App Legion's roles act as, such as the
  implement App, every token those roles get of it must lack Checks write and Statuses write, and a
  role's queue entry or removal made as that App reads as the bot's.

  Set, change or unset the three settings only while each of the bot's repositories is drained or
  in `off` or `print` mode with nothing in flight. From `land`, move the repository to `drain`
  first, wait until it is drained, then switch, or move it on to `off` or `print`. The three reads
  that show what is in flight take `?repo=<owner/name>&day=<YYYY-MM-DD>` and answer for that one
  UTC day: `GET /api/v2/merge-bot/staging`, `GET /api/v2/merge-bot/tree-checks` and
  `GET /api/v2/merge-bot/journal`. Read them for each repository the bot serves, for every UTC day
  it ran there in `stage`, `drain` or `land` mode. Nothing is in flight when no staging has a null
  `ended_at`, no tree check's `state` is other than `done` and no journal entry has a null
  `confirmed_at`. A repository moved from `land` straight to `off` or `print` keeps its unfinished
  tree checks unfinished: only `land` and `drain` move them. The bot stores no App beside a tree
  check or a queue intent, and GitHub refuses an App's update of a check run another App created.
  So work in flight across a switch fails at every step, and the bot's reads take the old App's
  runs and queue events for another actor's.

  To move back to Dispatch's own App, move each repository from `land` to `drain`, wait until it is
  drained, then change each ruleset that requires `merge-bot` from the bot's App, and only then
  change the settings: the bot can no longer complete or revoke that App's runs. To give the bot
  its App again, set the three settings, and move each ruleset's `merge-bot` requirement to that
  App before the repository returns to `stage` or `land` mode.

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
merely the window's readiness from being in the queue. Its current head needs strict success for
each check main's ruleset requires, `ci-ok` first, at a stacked layer as at any other; no
repository adds a check of its own. While stage or land mode is active, the window uses the same
head-check list and requires strict success, so neutral and skipped runs do not count. Off and
print modes leave the window's policy unchanged. Both exclude the window's `merge-window` check
and the bot's `merge-bot` check.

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

In stage and land mode the issue's design gate is a readiness fact as well. The bot reads the
daemon's published verdict under `DISPATCH_MERGE_BOT_GATE_ABSENT` when it builds a group, when a
staging run ends and before each queue entry. A head whose gate does not read open stays out of
the group as `design_gate_not_open`, so the next staging leaves it out rather than testing the
same group again.

The same [Ready](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/ready.go)
facts reach [Build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/group.go)
in stage-mode proposals. [SelectStagingCandidates](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_selection.go)
admits current ready members or re-read beyond-size heads, not a head excluded by acceptance.

## Mergeability freshness

GitHub's `CONFLICTING` answer records the head and base branch and clears the affirmative answer.
`MERGEABLE` records the affirmative pair and clears the conflicting pair. `UNKNOWN`, null or an
absent answer clears the affirmative pair but retains a known conflict. A push or retarget cannot
reuse an answer from another head and base-branch pair.

When any configured repository is in print, stage, drain or land mode, boot reads the database clock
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
rows. A push whose staging has a member that adds, changes or removes a file under
`.github/workflows/`, as its pull request's file list says, uses a token that holds Workflows
write beside Contents write, since GitHub refuses an App's push of such a change without it; a
file list GitHub cut short, could not tie to the staged head, or did not answer counts as such a
change, so the bot's App needs Workflows write for those stagings too. The landing's queue entry
of each such member asks for Workflows write beside Contents and Pull requests write, by the same
check, since GitHub refuses an App's queue entry of such a pull request without it. So the staged
run tests a workflow change by running it, and the change lands, as GitHub's own merge groups
do. The ref is
`automation/merge-bot/<lowercase UUIDv7>/<positive push number>`. On a send, the
worker rebuilds the chain and refuses to push if it no longer matches the persisted staging SHA.
Its create-only push accepts a retry only when the remote ref already points at that exact SHA.
The worker does not consult the CI workflow-dispatch journal to recover a staging push.

Ended staging refs become eligible for deletion after **6 hours**, measured from `ended_at` with
database time. Every intended ref of those recorded stagings is checked for deletion, including
a push whose send acknowledgement was lost. A ref already absent counts as deleted; a failed
deletion remains pending for another pass. Deleting a ref needs no Workflows write, even when its
commit changes a workflow, so deletions keep the contents-write token.

These rules are implemented by [startStaging, stagingRequest, tryStagingTransition and finishStagings](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
the worker's [repository.stage and parseStagingRef](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/stage.go),
and [StagingRefsToDelete](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging.go).
The `/v1/staging` and `/v1/staging-refs/delete` endpoints are in-cluster worker operations, not
public API routes.

The staging's push starts its CI: `ci.yaml` runs on a push of the bot's `automation/merge-bot/`
branches, routed as a merge group and measured from the staged tree's merge base with main. The
bot lists the push runs at the staged commit and binds the lowest one on the push's own branch; a
run of another branch is not the push's run, and the bot starts and cancels no workflow run, so it
needs no Actions write. It reads attempt 1 even after a human reruns the run. The judge reads the
run as main's ruleset reads a merge group: completed jobs, `ci-ok` once at the staging head, and a
run GitHub ended in success. A run GitHub ended failed is red even without its verdict, so a failed
`private-names` job, which ends the run failed, turns the staging red, as the queue's merge group
run would; so does a timed-out job or a test that failed where the run's groups run. A push whose
run no listing shows within **10 database-time minutes** of its send takes the `start` restart
below.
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
unknown evidence, not success. The cause reader excludes the aggregate `ci-ok` job from failed
targets; other failed jobs need their own artifact and must have failed only in `Judge this leg`.

The reader finds a failed job's file only in an artifact named `bazel-failed-<check run id>` that
holds `failed-targets.json`. `ci.yaml` does not upload one yet, so today every red run's cause is
unknown: the group splits, and a one-unit group ends `unknown`. `leaves` and `lands` start only
when `ci.yaml`'s legs upload that file (#9728). Flaky-test retries need each failed target's input
keys in that file and `main`'s flaky-test record as well, and neither has a producer yet. Cancelled
and setup-only work runs again without the file, since the job listing alone shows those.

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

[recoveryOf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_recovery.go)
recognizes cancelled jobs, a failed job with no steps or no failed-step evidence, and setup-only
failures, including `ci-ok` when it fails only in setup. It reads the run's jobs
alone, so an unreadable run listing does not hold a restart.
Setup classification uses known workflow
step identities, plus that job's artifact evidence. They include the runner's own steps, which no
workflow names: `Set up job`, `Initialize containers` (where it starts the job's services and logs in
to their image registry), `Stop containers`, `Complete job`, and each `Post <step>`, the cleanup half
of a setup step. They also include the uploads of evidence earlier steps wrote, `Keep this leg's
evidence` and `Upload the go test events`, which GitHub's artifact service fails. Setup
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
matches their exact ordered numbers and heads to a staging whose recorded verdict is `passed` or
`lands`, within the current queue-stay evidence and queue-read cutoff. An exact match earns
`tested_tree` only when the merge group's root tree equals the recorded staging tree.

An applicable earlier prefix of a tested group receives a failing `merge-bot` check immediately
and starts no CI. A larger group that has ended applies only when its later members entered the
queue after it passed. The landing staging stays in flight while the bot enters its members one
at a time, so a queue read taken between two entries holds none of its later members; while it is
in flight, a merge group whose members are a strict prefix of it is its earlier part without that
evidence. A different or unproven final tree receives an in-progress check and its own CI run:
the bot pushes the merge group's head, through the staging worker, to its own branch
`automation/merge-bot/<check id>/<n>`, where `ci.yaml` runs as on a staging, routed as a merge group
and measured from the group's merge base with main. This checks the histories of every queued entry
the group can land. The bot starts and cancels no workflow run; GitHub starts the push run. Missing
group membership can wait **10 minutes** before the decision. Only the bound push run's completed
attempt-1 `ci-ok` success at the group's commit passes.

`treeCIRun` binds the lowest push run at the group's commit on the branch of the check's latest
push, and keeps that binding: a run of another branch, the merge group's own run among them, is
never bound. A push that started no run within **10 minutes** is pushed again on the next branch,
since a push of a branch that already holds the commit starts no run. Pushes are attempted at most
**3 times**; when the third starts no run either, the check ends failed as "CI could not be
started", and GitHub's queue removes the group, whose members stay ready for the bot's next
staging. The branches a check pushed are deleted once its result is known. Check posts also have
persisted claims and read-before-post recovery rather than relying on process memory. The check
run's `external_id` is a stable hash of the check's identity, not the identity itself.

[NewMergeGroups](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/tree_checks.go)
creates head intents only for `passed` or `lands` stagings in land mode. A stage-mode
ending does not mint head checks. Before advancing or reconciling a head intent,
`treeSubjectActive` requires its pull request to remain open, unmerged and at the same head.
Discarding the staging revokes its checks; a sender rechecks authority before and after posting.

The full pass shares a budget of **8 GitHub reads** across unfinished work and reconciliation.
[`budgetedTreeReads`](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/tree_read_budget.go)
spends that same budget before each read; persisted phases survive another pass.

## Entering and removing queue members

The bot keeps a passed staging in flight while the group enters and lands. Under the merge-window
lease, it rereads the tested heads, readiness and linked issue gates before the first entry and
again before each later entry. It records an enqueue intent before sending and records GitHub's
answer afterward. A changed head, a refusal, or an unexpected queue position stops the staging;
the bot records the reason and removes its confirmed entries through journalled dequeues.
Before waiting for the members' head checks, it also checks whether any member has moved, closed
or merged; if so, it stops the staging even when a head check was never posted.
If a member's unposted head check has been retired, the bot also stops the staging, even if the
pull request has since reopened or returned to its tested head.
A dequeue whose answer is lost or refused settles from GitHub's state once the entry has left the
queue: through a removal by the App the bot writes as, a merge, or one removal by anyone else after
the intent. The bot journals such a removal with the actor the timeline names (`unknown` where it
names none) and logs a warning naming the repository, staging and pull request. A manual removal
leaves the bot's dequeue unconfirmed, so the `writer` check still reports a removal the bot did not
make.

After a lost answer, a full pull-request timeline distinguishes an accepted write from one that
was not sent. Only GitHub's turning a write down unapplied (`UNPROCESSABLE`, `NOT_FOUND` or
`FORBIDDEN`, another 4xx status, or an answer naming another intent, pull request or head) is a
refusal. A rate limit, a 403 or 429 status, an untyped GraphQL error, an unreadable answer or one
that names no queue entry leaves the outcome to the timeline, as a lost answer does. An unreadable
or ambiguous timeline stops the landing.
The bot does not resend an entry shown as accepted. A recorded automatic removal retains
GitHub's reason and event time.
`GET /api/v2/merge-bot/journal?repo=owner/name&day=YYYY-MM-DD` reads the stored intents and
confirmations for a UTC day; unconfirmed intents have a null confirmation time.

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
push run. Migrations document their own tables and columns in SQL headers.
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
  pull-request identities, not private issue rank fields.

A staging's members are historical membership, not a claim that those heads remain ready now.
A current acceptance refusal appears in the group's `left_out`; it does not fabricate a historical
staging departure. A stored notice claim likewise does not prove comment delivery.

## Operator checks

`merge-bot-check --help` lists its six subcommands. Each subcommand's `--help` describes its
inputs, evidence and refusal rules. Exit statuses are 0 PASS, 1 FAIL, 2 invalid arguments and
3 UNKNOWN for unreadable or empty evidence. `--from-file` reads recorded JSON and `--record`
retains the collected evidence, including an unsuccessful check.

- `required-set` checks the exact required-check set in the repository ruleset.
- `staging` checks the bound ref/SHA, attempt-1 jobs, required work and shared-cache evidence.
- `github-groups` changes a separately named scratch repository to test merge-group behavior.
  It refuses the production repository. Never use this check as a read-only production query.
- `writer` compares queue entry/removal evidence with the journal and bypass list.
- `goal` checks group timing, cancellations and new failures on exact landed trees.
- `private-names` checks recorded groups for incorrect omissions caused by the private-name scan.

`dispatch merge-bot-shadow` and `dispatch merge-bot-staging` read one repository and UTC day.
Their `--json` option prints the complete wire record. These commands write nothing to GitHub.
