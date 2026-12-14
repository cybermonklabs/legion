# The workflow core's Lean copy

[The Lean copy](Step.lean) is an exact copy of [the Go workflow core](../../../workflow/step.go): the pure step that applies a phase worker's report, and the events around it, to its issue.
It takes the issue's `State` and one `Event` (a report, the delivery of an owed task, a work point the composed step reached, a pull request event, or a restart of the runner) and returns the next `State` and the `Effect`s, in the order Go emits them.
Go runs in production; the test binary of `internal/core/workflow/leancopy`, which imports the core and little else, links the copy and compares the two after each event (`TestStepAgreesWithLean`).
Its owner issue is INFRA-6532; its entry is [`entries/step-workflow.json`](../../entries/step-workflow.json).

## Modules

One Lean module per Go file, each a copy of that file's functions under their lowerCamel names, branch for branch:

| Go | Lean |
| --- | --- |
| `types.go` | [Types.lean](Types.lean) |
| `words*.go`, and Go's `strconv.Quote` and `time.Format` | [Words.lean](Words.lean), [GoText.lean](GoText.lean) |
| `step.go` | [Stepping.lean](Stepping.lean) (the `stepping` helpers), [Step.lean](Step.lean) |
| `attest.go` (attestation of inputs, the merge-forward fence) | [Attest.lean](Attest.lean) |
| `review.go` (review rounds, linked pull requests, stuck, the round cap) | [Review.lean](Review.lean) |
| `techread.go` (the technical review read) | [Techread.lean](Techread.lean) |
| `merger.go` (the merger's completion and its receipt) | [Merger.lean](Merger.lean) |
| `held.go` (the held implementation's resume) | [Held.lean](Held.lean) |
| `tree.go` (children holds, the owner's retro) | [Tree.lean](Tree.lean) |

[Codec.lean](Codec.lean) and Go's `leancopy/codec.go` encode every one of the 40 structures, every field in Go's order, so the comparison compares the whole state and every effect.
[Link.lean](Link.lean) exports the load, the step, the round trip and the two planted comparison faults of [Faults/Compare.lean](Faults/Compare.lean).
Every definition is structural, so `decide` evaluates a concrete step.

## Theorems

- [Proofs.lean](Proofs.lean): `valid_report_advances`, the report rules of v51 R34 and R7 (a valid passing report advances, a failed one returns or stops, a retry, a stale attempt, another author and an invalid report change nothing), and the v-live-n3 cases. [Faults/L15.lean](Faults/L15.lean) puts back the two-call hand-off's stale-entry fence and refutes it.
- [C5.lean](C5.lean): the workflow core's part of contract C5. Each owed task and each stop is followed by one `Open`; a `Close` comes only at the task's delivery or the report of its run; a `Moot` only at `Core.TaskStopped` or `Core.EntrySuperseded`; a work point changes nothing; and a report refused without spending its key, sent again, opens nothing. One fault module under `Faults/` refutes each.
- [ProofsBase.lean](ProofsBase.lean): the case predicates both use, in the order the step tests its rules, and one lemma per refusal.

The workflow core has no `Limits`: its step reads none, so no theorem takes one.

## The daemon's mechanics, and the element that holds each

| Mechanic | Element of the copy | What the step does with it |
| --- | --- | --- |
| Timers | none of its own: `State.movedAt` and `Row.completed` keep the runner time of the event that applied a report, from `Event.at` | The step reads no clock and stores no deadline. Each wait it begins is an `open` effect (`Core.Open`, `until` 0) whose work limit is a `Bound` (`DeliverBound` for an owed task, `NoticeBound` for a stop's notice); the composed step computes its deadline and work point, and a work point it reaches comes back as an event that changes nothing here. |
| Retries | `State.applied`, by report key, with the body it was applied with | A report whose key is applied with the same body has no effect; with another body it is refused `HANDOFF_RETRY_CHANGED`. A refusal the rules mark unspent leaves the key out, so the same report is judged again, and C5 proves it opens nothing the second time; one marked spent adds it. The runner's retry of an event and of an effect is the runner's (R8). |
| Queues | `State.owed`, by the effect that owed each task (its obligation's episode); `Task.line` and `Task.at`, the steps a task runs in order and where it stands | A task is owed (`owe_task`, `owe_entry`, each followed by its `open`) and stays in `owed` until its delivery (`close`, outcome `delivered`), the report of its run (`close`, `advanced`), or its withdrawal (`moot`, by `Core.TaskStopped` or `Core.EntrySuperseded`). |
| Caches | none: `runs`, `rows`, `applied` and the attestations are the rows the step reads, not copies of another store; `Run.entry` numbers each start of a role's step, so a report names the entry it serves | A report behind its role's entry is taken only when it answers for the entry that stands; otherwise the entry's own task is owed to it again. |
| Restarts | `Event` of kind `restart` | Changes nothing and emits nothing: no field lives only in memory, and the runner carries the effects it committed. |
