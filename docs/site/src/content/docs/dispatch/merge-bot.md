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
  It writes no queue entry or `merge-bot` check and starts no CI through workflow dispatch.
- **Land** also posts the `merge-bot` check. It starts CI when the final merge-group tree needs its
  own test rather than reusing an established staging result.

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
  N is a whole number from 1 through 2147483647, both included. A blank setting is valid only when
  every repository is off. The bot takes at most N compatible ready heads in delivery-rank order.
- `DISPATCH_MERGE_BOT_RETRY_RECORD` is off unless explicitly set to `on`.
  Off reads no flaky-test confirmation and admits no flaky-test retry. The row describes its activation
  prerequisite and the refusal for an invalid value.

The generated rows specify complete accepted syntax, omissions and startup refusals. They come
from [mergeWindowSettings](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/cmd/dispatch/settings_merge_window.go),
[ParseModes and ParseGroupSizes](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/modes.go)
and the retry gate in [FlakyRecordFor](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotgithub/flaky_record.go).

GitHub's queue capacity and recorded outcomes do not change N. A label, numeric level or fix of
`main` does not jump the shared delivery-rank order. Among equally ranked heads, the earliest
readiness comes first, then the pull-request number. Infra component inputs are documented in
the [Envoy infrastructure guide](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/infra/README.md).

## Readiness and issue acceptance

A candidate needs an affirmative mergeability answer for its current head and base branch, not
merely the window's readiness from being in the queue. Required CI checks need strict success.
Neutral and skipped runs do not count. Readiness excludes the window's `merge-window` check and
the bot's `merge-bot` check.

Issue acceptance is separate from the `before_merge` checks. The bot reads the newest plan and
the step records that `dispatch steps` prints. Each planned `acceptance:owner` step needs its newest
matching run in that plan generation to pass at the current head. A pass without its full end
commit proves no head.

A pass at an earlier head counts only through the window's existing approval-carry method.
The conflict worker must establish a clean base-merge suffix. That judgement uses the pull
request's own base branch, including a lower branch in a stack. An own change inherits no
acceptance. A default plan is a plan too. No linked issue, no plan, or no `acceptance:owner` step
means no acceptance requirement.

A missing required pass produces `issue_acceptance_not_passed`, separately from
`issue_results_not_passed` for `before_merge`. A failed plan, step, carry or check read leaves the
facts unread and the head out. These fixed reasons contain no private step, test or issue detail.

The same [Ready](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/ready.go)
facts reach [Build](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/group.go)
in stage-mode proposals. [SelectStagingCandidates](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_selection.go)
admits current ready members or re-read beyond-size heads, not a head excluded by acceptance.

## Mergeability freshness

GitHub's `CONFLICTING` answer records the head and base branch and clears the affirmative answer.
`MERGEABLE` records the affirmative pair and clears the conflicting pair. `UNKNOWN`, null or an
absent answer clears the affirmative pair but retains a known conflict. A push or retarget cannot
reuse an answer from another head and base-branch pair.

When any configured repository is in print mode, boot reads the database clock before starting
its loops. A failed clock read stops boot. That process accepts an affirmative pair only when its
dedicated `mergeable_read_at` is at or after the cutoff. The timestamp comes from the query's
database-clock start and is written under the event fence. An unrelated `updated_at` write or an
old process's `UNKNOWN` write cannot establish freshness.

Each print process publishes its exact cutoff in `server_process_mergeable_barriers`.
Its `server_processes` heartbeat and live window determine liveness. Every evaluator retains its
own cutoff. Reconcile holders repair against the greater of their own cutoff and the newest live
print cutoff, including when that holder's repositories are off.

Before unbounded list and review work, each reconcile pass reads at most 20 stale current-head
candidates, oldest dedicated read time first. C stable stale candidates receive a fresh read within
`ceil(C / 20)` successful lease passes on the five-minute cadence. A pass has a four-minute deadline.
The two-second wake gap can finish pending batches sooner. This bound assumes GitHub and database
availability and no event that fences out the read. Failed, fenced or omitted aliases stay
unstamped for another pass.

Without a print repository, boot reads no barrier clock and no targeted stale read runs. Ordinary
mergeability reads still write the dedicated timestamp in every mode. The window's conflict
policy is independent of the print-mode freshness cutoff.

## Exact groups and staging refs

The store admits one in-flight staging per repository. Its inputs are an explicit base and an
ordered sequence of pull-request numbers and immutable heads. It never substitutes an unrelated
ready head into that sequence. The builder fetches those commits into a bare repository, merges
them in order and records the resulting commit, tree and built member heads.

The bot persists each intended push before sending it. It obtains an installation-scoped token
only for the send and pushes `automation/merge-bot/<staging-id>/<push-number>`. Tokens are not stored.
A resumed process first checks the intended ref, run and workflow-dispatch journal. It does not
blindly repeat a push after losing the response. Ended staging refs are eligible for removal
after seven days.

The conflict worker's `/v1/staging` and `/v1/staging-refs/delete` methods perform those ref
operations. Its deployment admits Dispatch's pods, not public callers. The selection and recovery
paths are [startStaging and advanceStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go),
[NewHandler](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergewindow/conflicts/worker.go)
and [StagingRefsToDelete](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging.go).

Every required `@work` target must pass for the built tree. The decision comes from attempt 1 and
the failed-job matrix slice's same-run `job-meta.json` evidence. A successful rerun does not replace
that evidence. Repository and head checks also require `ready_dispatch_suite`; the bot does not
post a result for itself as readiness evidence.

A split creates ordered earlier and later halves. A half waits for the terminal result of its
earlier siblings. It reuses only still-valid member heads and never adds a lower-priority head to
a half. A changed, closed, held or draft member does not become an extra admission. A half blocked
only by a cooldown remains pending until that cooldown expires.

See [splitStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go)
and [RetireStagingHalf](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_half_facts.go).

## Failure, retry and cause-finding

A failed required job is not automatically blamed on a member. [FindCause](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/cause.go)
compares normalized errors and immutable file evidence from that exact failed job. It reports:

- `one` when the combined evidence identifies exactly one pull request;
- `many` when several member heads remain possible;
- `none` when no member touched the implicated evidence;
- `unknown` when evidence is absent, unreadable or insufficient to decide.

The bot derives skipped required targets from the failed job's matrix slice. It reads only that
job's artifact and pins patch or search evidence to built heads. It posts blame only for `one`.
Several possible members cause a split. Missing evidence does not count as success and produces
no member attribution. [judgeStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_judge.go)
combines these results for the group.

A retry changes no tested input. Every failed required job needs the same exact-failure flaky
confirmation. Matching only a test name or another run is insufficient. `main` must have recorded
the failure before the failed CI run started. Unknown or unreadable confirmation admits no retry.
An admitted retry preserves the staging commit, tree and member sequence.

Before deciding a completed run's result or retry, [stagingConclusionReady](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_readiness.go)
reads fresh facts for every built number/head. It rebuilds ordinary readiness, including acceptance
and `before_merge`, using each pull request's own current base. Missing, changed or unready heads
split a multi-unit staging rather than continuing on stale group membership. An unchanged
single-unit head is held without failure blame. Read failures leave the staging available for a
later read.

## Cancelled-group and setup recovery

Cancellation is infrastructure evidence, not a failing test. Required-work cancellations are
counted across pushes of the same staging. A different run does not reset that history. The bot
retries the same member group until the required-work cancellation count reaches three, then
ends that staging as `cancelled_three_times`.

A failed setup-step job is also an infrastructure result when the run has not reached required
work. The bot retries the same group and does not create an unknown singleton or discard a half
for that failure. [stagingRecoverySignal](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging_recovery.go)
distinguishes unfinished setup, cancelled work, setup failure and completed work.

Normal run handling goes first. Before ending apparently stalled work, the bot reads the bound
run's status and jobs. A reported completion is persisted and judged before a recovery result.
A stopped run that has no recoverable progress or binding after its grace ends as `stalled`.

Every terminal write compares the evaluated phase under the staging lock: built SHA, tree,
latest push and run, sent stamp and completion stamp. If another process advances that phase,
the stale decision does not overwrite it. A lost conditional build write requests a fresh phase
read rather than falling through into an old stall decision.

See [advanceStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/staging.go)
and [stagingProgressMatches](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_progress.go).

## Holds and cooldowns

An unexplained required-test failure records `unknown` and removes nobody. Three unchanged
unknown single-unit attempts create an exact-head hold. Held or draft members and members with
changed heads are not put back into a pending half. Retirement or admission uses the current
facts in that half's transaction, not a global one-day scan.

`stalled` and `cancelled_three_times` use a separate infrastructure cooldown. Repeated endings of
the same ordered number/head sequence use 30-minute, 2-hour, 8-hour and 24-hour delays, capped at
24 hours. A passed staging of those heads or a new head resets the sequence. Unknown failures keep
their separate three-try hold.

A single-unit cooldown can leave just that unit out of an ordinary proposal. A whole-group
cooldown defers the matching pending group without consuming its half ordinal. Once the deadline
passes, the same half can be selected again. These outcomes produce no member-failure blame.
Stored retry deadlines appear in the issue notice and the staging report.

See [StagingCooldown](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/staging_cooldowns.go),
[EndUnknownStaging and EndStalledStaging](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/unknown_stagings.go),
and [UntoldLeft and InsertTellTx](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/mergebotstore/tells.go).
A notice is retried if a crash interrupts its marker update. A recorded claim or ended staging
alone does not prove that anyone received the notice.

## The tested-tree check

Land mode's [TreeStep](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/tree_check.go)
keeps a durable check intent before a write or CI dispatch. It binds the queue read's cumulative,
ordered numbers and heads to the merge-group subject. A passed staging is reused only for the
same base and compatible ordered heads. For a final exact group, the final commit's tree must
also equal the tested tree before it receives success.

An earlier part of a passed group receives a failing `merge-bot` check. The last merge group lands
the tested group. A different or unproven final tree receives an in-progress check and its own CI.
The bot posts the persisted conclusion of `ci-ok (dispatch)` from that exact dispatched run.
It identifies sends and visible runs by their durable intent, with a bounded retry when the send
has no observable run. It does not treat a process restart as a new test subject.

Pull-request head intents are created only from stagings that end in land mode. Their subject
pins the expected base, tested tree and member heads. A later head or a contradictory field does
not inherit success. A stage-mode result can describe evidence, but it does not mint head checks.

The full pass shares one read budget across old intents, resumed group work and resumed head
work. Each reader spends that same budget before a GitHub read, and saved phase/run facts survive
a later pass. [budgetedTreeReads](https://github.com/cybermonklabs/legion/blob/main/packages/envoy/internal/dispatch/mergebot/tree_read_budget.go)
wraps the actual read surface without copying the bot or its claim state.

## Stored records and reports

`merge_bot_groups` records changed proposals and their omissions. `merge_bot_judgements` fences
each repository's accepted judgement. `merge_bot_outcomes` describes heads that left the queue.
`merge_bot_run_causes` records failed run attempts independently of member outcomes.
`merge_bot_queue_reads` stores exact queue membership and expires repository records after
30 days. The window's `pull_request_window_facts` stores mergeability pairs and read times.

Staging records preserve ordered members, builds, pushes, cancellations, failed-job evidence,
departures, comment links and cooldown deadlines. Tree-check records preserve the subject,
member binding, write claims, visible check and dispatched run. Migrations document their own
tables and columns in SQL headers.

All four routes are read-only with respect to GitHub. Their `repo` is `owner/name`; `day` is a real
UTC date in `YYYY-MM-DD` form. The [HTTP API reference](/legion/dispatch/reference/api/) is generated
from the operation descriptions and response schemas:

- `GET /api/v2/merge-bot/groups` reads proposals on that day, oldest first, including N and fixed
  left-out reasons. Issue rank and check details require access to the linked project.
- `GET /api/v2/merge-bot/shadow` compares proposals with actual merge-group runs and queue reads.
  A run's cause comes from its run-cause record. Agreement needs the same base and ordered member
  heads. Missing membership, entry evidence or tests does not imply agreement.
- `GET /api/v2/merge-bot/staging` reads stagings started on that day, including later pushes and
  terminal updates. It returns an empty list when none started. Private test identifiers and
  issue comment links are empty for viewers without access to the issue project. The operator's
  `dispatch merge-bot-staging --repo acme/widgets --day 2026-12-07 --json` prints this wire answer.
- `GET /api/v2/merge-bot/tree-checks` reads check intents created on that day, including later
  phase updates. It returns an empty list when none started. Private rank fields are redacted.

A staging's members are historical membership, not a claim that those heads remain ready now.
A current acceptance refusal appears in the group's `left_out`; it does not fabricate a historical
staging departure. A stored notice claim likewise does not prove comment delivery.

## Operator checks

`merge-bot-check --help` lists its five subcommands. Each subcommand's `--help` describes its
inputs, evidence and refusal rules. Exit statuses are 0 PASS, 1 FAIL, 2 invalid arguments and
3 UNKNOWN for unreadable or empty evidence. `--from-file` reads recorded JSON and `--record`
retains the collected evidence, including an unsuccessful check.

- `required-set` checks the exact required-check set in the repository ruleset.
- `staging` checks the bound ref/SHA, attempt-1 jobs, required work and shared-cache evidence.
- `github-groups` changes a separately named scratch repository to test merge-group behavior.
  It refuses the production repository. Never use this check as a read-only production query.
- `writer` compares queue entry/removal evidence with the journal and bypass list.
- `goal` checks group timing, cancellations and new failures on exact landed trees.

`dispatch merge-bot-shadow` and `dispatch merge-bot-staging` read one repository and UTC day.
Their `--json` option prints the complete wire record. These commands write nothing to GitHub.
