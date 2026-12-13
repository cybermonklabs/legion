---
title: Merge bot
description: What print mode records, how it chooses ready pull requests, and how its reports compare proposals with GitHub's merge queue.
sidebar:
  order: 8
---

The merge bot's **print mode** records the groups of pull requests it would build and compares
those proposals with GitHub's actual merge-group runs. It writes records to Dispatch's database
and nothing to GitHub: it creates no branch, starts no CI run, and enqueues or merges no pull
request. Its GitHub reads run outside the merge-window evaluator's passes.

## Configuration

The [configuration reference](/legion/dispatch/reference/configuration/) is generated from
`envoy-dispatch settings`. The two merge-bot settings take comma-separated entries:

- `DISPATCH_MERGE_BOT_MODES`: `owner/name=off` or `owner/name=print`, for example
  `acme/widgets=print`. Each repository must be in `DISPATCH_MERGE_WINDOW_REPOS`. Names are trimmed,
  lowercased and unique. A repository with no entry is off; a blank setting leaves them all off.
- `DISPATCH_MERGE_BOT_GROUP_SIZES`: `owner/name=N`, for example `acme/widgets=4`. The same name
  checks apply. N is a whole number from **1 through 2147483647**, both included. Every repository
  in print mode needs N. The setting may be blank when no repository is in print mode.

An invalid entry refuses startup and identifies the setting and entry. These settings are read
at boot. Deploy the binary with every repository off before activating print mode separately.

The bot takes at most N compatible ready heads in shared delivery-rank order. A label, numeric
level or fix of `main` does not jump that order. GitHub's queue capacity and the bot's recorded
outcomes do not change N. Among heads with the same rank, the earliest readiness comes first,
then the pull-request number.

## Readiness and issue acceptance

A candidate needs an affirmative mergeability answer for its current head and base branch, not
merely the window's readiness from being in the queue. Its required CI checks need strict
success; neutral and skipped runs do not count. The window's `merge-window` check and the bot's
`merge-bot` check are excluded from readiness requirements.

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

Acceptance that does not pass leaves the head out with `issue_acceptance_not_passed`, separately
from `issue_results_not_passed` for the `before_merge` checks. A failed plan, step, carry or check
read leaves the facts unread and the head out.

## Mergeability freshness

GitHub's `CONFLICTING` answer records the head and base branch and clears the affirmative answer.
`MERGEABLE` records the affirmative pair and clears the conflicting pair. `UNKNOWN`, null or an
absent answer clears the affirmative pair but retains a known conflict. A push or retarget
cannot reuse an answer from another head and base-branch pair.

When any configured repository is in print mode, boot reads the database clock before starting
its loops. A failed clock read stops boot. That process accepts an affirmative pair only when
its dedicated `mergeable_read_at` is at or after this cutoff. The timestamp comes from the
query's database-clock start and is written with the answer under the event fence. An unrelated
write that advances `updated_at`, or an old process's `UNKNOWN` write, cannot establish freshness.

Each print process publishes its exact cutoff in `server_process_mergeable_barriers`, with
liveness taken from its `server_processes` heartbeat and live window. Each evaluator keeps its
own cutoff. Every reconcile holder repairs against the greater of its own cutoff and the newest
live print cutoff, including when that holder's own repositories are off.

Before the unbounded list and review work, each reconcile pass or refresh reads at most 20 stale
current-head candidates, oldest dedicated read time first. For C stable stale candidates after
the newest live cutoff, every live evaluator gets a fresh read within `ceil(C / 20)` successful
lease passes on the five-minute cadence. Each pass has a four-minute deadline; pending batches
can finish sooner through the two-second wake gap. This bound assumes GitHub and database
availability and no event that fences out the read. A failed or fenced read stays unknown, and
an alias missing from a successful batch is left unstamped for the next pass.

When no process has a print repository, boot reads no barrier clock and no targeted stale read
runs. The window uses its ordinary `MERGEABLE` answer. Ordinary mergeability reads still write
the dedicated timestamp in every mode; the window's conflict policy is independent of the
print-mode freshness cutoff.

## Stored records

- `merge_bot_groups` holds changed proposals: the pass, base, ordered members, ranks and omissions.
- `merge_bot_judgements` holds each repository's accepted judgement sequence. Recording a group
  locks this row while deciding whether the proposal changed.
- `merge_bot_outcomes` holds how pull-request heads that left the queue ended.
- `merge_bot_outcome_claims` holds database-clock rate claims for outcome reads, not held leases.
- `merge_bot_run_causes` keeps each failed merge-group run attempt's cause apart from head outcomes.
- `merge_bot_queue_reads` records membership by merge group in the queue read's transaction,
  without notifying an evaluator. A read deletes its repository's records older than 30 days.

The window's `pull_request_window_facts` holds each mergeability pair and its dedicated read time.
The feature's migrations describe their own tables and columns in their SQL headers.

## Reports

`GET /api/v2/merge-bot/groups?repo=acme/widgets&day=2026-12-01` reads a day's recorded groups,
oldest first. Each group includes its fixed N and omitted pull requests' reasons.

`GET /api/v2/merge-bot/shadow?repo=acme/widgets&day=2026-12-01` compares the recorded proposals with
GitHub's actual merge-group runs and queue membership. A failed run's cause comes from its
run-cause record, not a member's outcome. A proposal inherits a run's verdict only when its base
commit and ordered member numbers and heads match. Unknown membership, missing entry evidence
or an untested proposal does not imply agreement. The report separates the conditions that stop
a completed day from standing from diagnostics about groups not tested or causes not known.

Both reports require a credential that may read every project in the deployment.
A member listed on every private project keeps the complete reports.
A caller left off any project gets `404 NOT_FOUND` before any report input or GitHub read.
The message explains that the reports require a credential that may read every project and is
the same for every requested repository.
This refusal tells that caller that a project it cannot read exists.
After admission, the repository must also pass the GitHub proxy's repository visibility rule;
a hidden repository and a missing one get the same refusal.
All-public deployments keep the reports as before.

`dispatch merge-bot-shadow`, its generated tool and `dispatch api --path` use their caller's
credential; none widens its project access to obtain a report.
They lose the report when that credential cannot read every project.

Both routes are read-only with respect to GitHub. The generated
[HTTP API reference](/legion/dispatch/reference/api/) gives their parameters, answers and refusal
codes.
