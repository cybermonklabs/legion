# The workflow core's Lean copy

[The Lean copy](Step.lean) is an exact copy of [the Go workflow core](../../../workflow/step.go): the pure step that applies a phase worker's report, and the events around it, to its issue.
It takes the issue's `State` and one `Event` (a report, the delivery of an owed task, a work point the composed step reached, a pull request event, or a restart of the runner) and returns the next `State` and the `Effect`s, in the order Go emits them.
Go runs in production; the test binary of `internal/core/workflow/leancopy`, which imports the core and little else, links the copy and compares the two after each event (`TestStepAgreesWithLean`).
Its owner issue is INFRA-6532; its entry is [`entries/step-workflow.json`](../../entries/step-workflow.json).

## Modules

One Lean module per Go file, each a copy of that file's functions under their lowerCamel names, branch for branch.
A function that moves a task calls into every group, so [Step.lean](Step.lean), which imports them all, holds each such function of `attest.go`, `review.go` and `held.go`:

| Go | Lean |
| --- | --- |
| `types.go` | [Types.lean](Types.lean) |
| `words.go`, and Go's `strconv.Quote`, `strings.SplitN` and `time.Format` | [Words.lean](Words.lean), [GoText.lean](GoText.lean) |
| `step.go` | [Stepping.lean](Stepping.lean) (the `stepping` helpers and the functions that move no task), [Step.lean](Step.lean) (`enter`, `moveOn`, `returnWork`, `report`, `Step`, `Recorded`) |
| `attest.go`, `words_attest.go` (attestation of inputs, the merge-forward fence) | [Attest.lean](Attest.lean); `returnAttested` and `settleAttestations` in [Step.lean](Step.lean) |
| `review.go`, `words_review.go` (review rounds, linked pull requests, stuck, the round cap) | [Review.lean](Review.lean); `settleRound` in [Step.lean](Step.lean) |
| `techread.go` (the technical review read) | [Techread.lean](Techread.lean) |
| `merger.go` (the merger's completion and its receipt) | [Merger.lean](Merger.lean) |
| `held.go`, `words_held.go` (the held implementation's resume) | [Held.lean](Held.lean); `pullRequestEvent` in [Step.lean](Step.lean) |
| `tree.go`, `words_tree.go` (children holds, the owner's retro) | [Tree.lean](Tree.lean); the three constants `standing` reads in [Stepping.lean](Stepping.lean) |

[Codec.lean](Codec.lean) and Go's `leancopy/codec.go` encode every one of the 40 structures, every field in Go's order, so the comparison compares the whole state and every effect.
[Link.lean](Link.lean) exports the load, the step, `recorded` (Go's `Recorded`, which the runner asks before it steps, compared after each event), the round trip and the two planted comparison faults of [Faults/Compare.lean](Faults/Compare.lean).
Every definition is structural, so `decide` evaluates a concrete step.

## Theorems

- [Proofs.lean](Proofs.lean): `valid_report_advances` states the report rules of v51 R34 and R7 for attesting and non-attesting plans, except events that emit `await_agent` (`BusyClaimEntry`). It states the move, hold, lost-step stop, return, review and settlement cases with coverage witnesses; the stuck-round outcomes state when the review-stuck notice is sent and when it is suppressed. The returned-input outcome does not yet characterize its tells, and clauses 22–23 state the return before settlement. The module also holds the v-live-n3 cases. [Faults/L15.lean](Faults/L15.lean) puts back the two-call hand-off's stale-entry fence and refutes it.
- [C5.lean](C5.lean): the workflow core's part of contract C5. Each non-resent owe, each `await_agent` and each stop is followed by one `Open` (kind `step`, `start` or `notice`); a resent owe opens nothing. A `Close` of kind `step` comes only at the task's delivery or the report of its run; a `Close` of kind `start` (`started`) comes only at an agent-available fact of the state's generation or at that start's work point. A `Moot` comes only at a report, a pull request event, an agent-available fact, a withdrawal of held starts or a held start's work point. A `step` moot names an owed task and either a stop, a matching owe, held start or join, a matching take-merge effect, or a merged-into-base pull request with a matching merging line; the last condition does not establish that the event entered that task. A `start` moot names a withdrawal word only: it does not yet require that the start was open in the input state or that the event withdrew it. The work point of a delivery or a notice changes nothing; the work point of a held start closes only that start. A report refused without spending its key opens nothing when repeated. Fault modules under `Faults/` refute the statements.
- [ProofsBase.lean](ProofsBase.lean): the case predicates both use, in the order the step tests its rules, and one lemma per refusal.
- [Witnesses/Restated.lean](Witnesses/Restated.lean): concrete runs behind restated clauses. A retro hold that still applies keeps its told record and withdraws nothing, so the reset at a hold point applies only when no hold applies. A held attesting pass ends its reporting run and leaves the task at its place, waiting for attestation. A late review whose row names a record reports its run's step. A report whose task gives its role no place completes that role's latest run. `merge_entry_clears_retro_hold`, `attesting_pass_waits` and `valid_report_advances_coverage_12` in [Proofs.lean](Proofs.lean) cover the same clauses on their own fixtures.

An entry whose agent is busy holds its start: `await_agent` keeps the start and opens a `start` obligation (`StartBound`), and the start ends `started` at the agent-available fact or the start's work point that finds the agent free, or is mooted by a withdrawal (`NewAgentWaitsWithdrawn`, a stop, a new entry of its task, or an agent-available fact that finds the wait stale). `start_point_refutes_old_work_point_contract` in C5 is the run that made "a work point changes nothing" false for held starts. The Go fixture is `internal/core/workflow/step_test.go`.

The workflow core has no `Limits`: its step reads none, so no theorem takes one.

## The input's contracts

The producer supplies an issue key without `/`. This makes the workflow notice subject injective across issue and task pairs, even if a task id contains `/`. Without that contract, `Core.workflowNoticeSubject_slash_collision` gives two different pairs with the same subject. Dispatch's issue creation checks the project key and constructs the issue key as `PROJECT-number` (`packages/envoy/internal/dispatch/api/issue_create.go:231-232,435`); the project and issue key patterns exclude `/` (`packages/contracts/src/dispatch-tools-constants.ts:130`, `packages/envoy/internal/dispatch/api/server.go:65-69`).

The step finds a task by `taskIndex`, which takes the first task with the id, as Go's does. With two tasks of one id, one task's pass of the settle moves the other, so what the settle moves holds only for a `State` whose task ids are distinct: [ProofsSettle.lean](ProofsSettle.lean)'s `settle_moves` takes `(st.s.tasks.map (·.id)).Nodup`, and `settle_moves_false_dup` proves the statement false without it.
The input contract is supported by two guarantees on the plan and its stored tasks:

- `plan.FromBlocks` (`packages/daemon/internal/plan/blocks.go:53`, documented at `:46-48`, tested at `plan_test.go:294-302`) refuses a plan that names one id on two task or role blocks, and `register_plan` stores only plans `FromBlocks` read.
- `plan_tasks`' primary key is `(issue, generation, task)` (migration `20261117034837_issue_plans.up.sql:95`), so a generation holds one row per task id, and a later version replaces rows by that key.

The runner's contract is that `State.tasks` comes from the `plan_tasks` rows of `State.generation` only; `Task` has no generation field. [`TestLoadOnlyIncludesTasksOfTheCurrentGeneration`](https://github.com/cybermonklabs/legion/blob/c693bf2499b7/packages/daemon/internal/corerun/workflowcore/generation_test.go), on `infra-3570/co-composed` at `c693bf2499b7`, guards that contract.

No line step in phase `Merging` carries `Implements`. A merging step marked as implementing admits an `entry_superseded` moot with no work carrier on the unrestricted core state. The runner's [`lineSteps`](https://github.com/cybermonklabs/legion/blob/3b62fccee733/packages/daemon/internal/corerun/workflowcore/line.go#L156-L170) sets `Implements` only on a `PlaceStep`; its synthetic merge is a `PlaceMerge` ([`taskPlace`](https://github.com/cybermonklabs/legion/blob/3b62fccee733/packages/daemon/internal/corerun/workflowcore/line.go#L98-L108)), and [`plan.RunsAs`](https://github.com/cybermonklabs/legion/blob/3b62fccee733/packages/daemon/internal/plan/plan.go#L410-L415) does not map a planned role to `Merging`. LEGION is adding a projection test for the contract.

## The daemon's mechanics, and the element that holds each

| Mechanic | Element of the copy | What the step does with it |
| --- | --- | --- |
| Timers | Two age bounds of its own, on GitHub's null `mergeable`. `review.go` states them in milliseconds, "read to read, and from the first read by the event's time": `nullMergeableFloor = 90 * 1000` (90 s) and `nullMergeableTellAfter = 30 * 60 * 1000` (30 min). [Review.lean](Review.lean) holds the same two definitions. `State.movedAt` and `Row.completed` keep the runner time of the event that applied a report, from `Event.at` | The step reads no clock and stores no deadline. `mergeOutcomeOf` holds an approved round stuck on a null `mergeable`, and tells the owner, only where `nullOutlived` holds. `nullOutlived` asks for at least one null read with the time of the first (`NullMergeableSince`), and then for either two or more null reads with at least `nullMergeableFloor` between the first and the last (`StateReadAt`), or at least `nullMergeableTellAfter` between the first and the event's time (`Event.at`). Only a report evaluates the round (`report` and `settleRound` call `reviewRound`), so the step reads these bounds when a report arrives; no point event brings them. Each wait it begins is an `open` effect (`Core.Open`, `until` 0) whose work limit is a `Bound` (`DeliverBound` for an owed task, `StartBound` for a held start, `NoticeBound` for a stop's notice); the composed step computes its deadline and work point, and a work point it reaches comes back as an event. That event changes nothing here, except at a held start's work point, which starts that start if its agent is free. |
| Retries | `State.applied`, by report key, with the body it was applied with | A report whose key is applied with the same body has no effect; with another body it is refused `HANDOFF_RETRY_CHANGED`. A refusal the rules mark unspent leaves the key out, so the same report is judged again, and C5 proves it opens nothing the second time; one marked spent adds it. The runner's retry of an event and of an effect is the runner's (R8). |
| Queues | `State.owed`, by the effect that owed each task (its obligation's episode); `State.agentWaiters`, the held starts in FIFO order (since, task, episode); `State.runningAgents` and `runningAgentsKnown`, the running steps' agents; `Task.line` and `Task.at`, the steps a task runs in order and where it stands | A task is owed by `owe_task` or `owe_entry`; a new owe is followed by its `open`, but a resent owe is not. It stays in `owed` until its delivery (`close`, outcome `delivered`), the report of its run (`close`, `advanced`), or its withdrawal (`moot`, by `Core.TaskStopped` or `Core.EntrySuperseded`). A held start (`await_agent` and its `start` open) stays in `agentWaiters` until its agent is free (`close`, `started`, then `owe_task`) or its withdrawal (`moot` of kind `start`). |
| Caches | none: `runs`, `rows`, `applied` and the attestations are the rows the step reads, not copies of another store; `Run.entry` numbers each start of a role's step, so a report names the entry it serves | A report behind its role's entry is taken only when it answers for the entry that stands; otherwise the entry's own task is owed to it again. |
| Restarts | `Event` of kind `restart` | Changes nothing and emits nothing: no field lives only in memory, and the runner carries the effects it committed. |
