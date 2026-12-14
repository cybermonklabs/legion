# The workflow core's Lean copy

[The Lean copy](Step.lean) is an exact copy of [the Go workflow core](../../../workflow/step.go): the pure step that applies a phase worker's report to its issue.
It takes the issue's `State` and one `Event` (a report, the delivery of an owed task, or a restart of the runner) and returns the next `State` and the `Effect`s, in the order Go emits them.
Go runs in production; the Go test binary of `internal/core/workflow` links the copy and compares the two after each event (`TestStepAgreesWithLean`).
Its owner issue is INFRA-6532; its entry is [`entries/step-workflow.json`](../../entries/step-workflow.json).

## Records

Every structure of [`types.go`](../../../workflow/types.go) is a structure of [Types.lean](Types.lean), with every field in Go's order: `State`, `PullRequest`, `Task`, `LineStep`, `Run`, `Row`, `Applied`, `Owed`, `Event`, `Report`, `Effect`, `Owe`, `Handoff`, `Notice`, `Refusal`, and `Core.Open`, `Core.Close`, `Core.Moot` of `internal/core`.
Every `int64` is an `Int64` with Go's wrapping arithmetic, every string type a `String`, every slice a `List` in Go's order.
The codec ([Codec.lean](Codec.lean), Go's `leancopy/codec.go`) writes every field, so the comparison compares the whole state and every effect.

## The daemon's mechanics, and the element that holds each

| Mechanic | Element of the copy | What the step does with it |
| --- | --- | --- |
| Timers | none of its own: `State.movedAt` and `Row.completed` keep the runner time of the event that applied a report, from `Event.at` | The step reads no clock and stores no deadline. Each wait it begins is an `open` effect (`Core.Open`, `until` 0) whose work limit is a `Bound` (`DeliverBound` for an owed task, `NoticeBound` for a stop's notice); the composed step computes its deadline and points. |
| Retries | `State.applied`, by report key, with the body it was applied with | A report whose key is applied with the same body has no effect (the runner answers `HANDOFF_ALREADY_RECORDED`); with another body it is refused `HANDOFF_RETRY_CHANGED`. A refusal the rules mark unspent leaves the key out, so the same report is judged again; one marked spent adds it. A failed write of the handoff record (`Report.write = "failed"`) is refused `DISPATCH_WRITE_FAILED`, unspent, for the worker to send again. The runner's retry of an event and of an effect is the runner's (R8). |
| Queues | `State.owed`, by the effect that owed each task (its obligation's episode); `Task.line` and `Task.at`, the steps a task runs in order and where it stands | A task is owed (`owe_task`, `owe_entry`, each followed by its `open`) and stays in `owed` until its delivery (`close`, outcome `delivered`), the report of its run (`close`, `advanced`), or its withdrawal (`moot`, by `task stopped` or `entry superseded`). |
| Caches | none: `runs`, `rows` and `applied` are the rows the step reads, not copies of another store; `Run.entry` numbers each start of a role's step, so a report names the entry it serves | A report behind its role's entry is taken only when it answers for the entry that stands; otherwise the entry's own task is owed to it again. |
| Restarts | `Event` of kind `restart` | Changes nothing and emits nothing: no field lives only in memory, and the runner carries the effects it committed. |
