// Package workflowcore is the workflow core's adapter to the runner (internal/corerun): Load
// builds the State of one issue (internal/core/workflow) from the daemon's tables, Save writes the
// difference a step makes back to them, and Carry gives each effect to its durable queue in the
// apply's own transaction. The completion route applies a report through Runner and answers
// AnswerOf of the result; the confirmed delivery of an owed task is applied as
// workflow.NewDelivered under DeliveredKey, and the boot applies workflow.NewRestart.
//
// # What each State field is read from and written to
//
//   - Issue, Tree, Generation, MergerOwed, MovedAt: the issues row (record.Issue). Save writes
//     MovedAt through record.Store.MarkIssueMoved, and a cleared MergerOwed as the merger's receipt
//     (record.MarkMergerCompletion) and the issue's MergerCompletionOwed through the engine's one
//     writer of an issue (Engine.WriteIssue), which also writes where the issue stands after a task
//     moves, and then has the engine judge the issue's close again (Engine.JudgeClose).
//   - Owner: the architect claim that owns the issue (record.ReadOwnerWalk).
//   - Lingers: record.TreeLingers. Attests: the plan's TaskAttestations.
//   - PullRequest: the pull request of the task a report names, as the engine's completion reads
//     it: the one the latest run of the task's place names, else the task's own.
//   - Tasks: plan_tasks and plan_steps of the issue's generation (record.Store.Plan). A task's line
//     is its steps, each as the phase its role runs as, with the role that works the place, the
//     claim its start runs under (record.StepRunClaim) and whether it implements; then the retro
//     and the merge for the task that merges. The core numbers places from 1 along that line, so a
//     step keeps its plan place and the retro and the merge, at plan place 0, follow the last step.
//     Save writes a moved or finished task with record.Store.MoveTask, a stopped one with StopTask,
//     each after ending the open run of the place it left (EndRun), and its Pass with
//     PutReturnCounts. A run with no plan rows is the one task "" on today's steps, which has no
//     row to write.
//   - Runs: step_starts of the generation, the run that raised each role's latest entry at each
//     place (record.Store.EntryRuns); Given is a run whose entry holds its task. A new run is
//     written by the owe_task carrier, the start that raises its entry.
//   - Rows: phases, the role's row of a task's place (step_task, step_place: the retro on the
//     implementer's row and the merge on the merger's at place 0), its handoff report and session
//     among the fields read; a row holding none of the fields the core reads is no row. Save writes
//     the fields the core holds, onto the row as it stands.
//   - Applied: none is loaded. The runner keeps each spent key with its result (core_events) and
//     answers a key spent before without a step, so the key of an event Load reads for is never
//     one the issue applied.
//   - Owed: the owe_task and owe_entry effects the runner keeps (core_effects) until the delivery
//     that names them, or the close or moot of their wait (corerun.Effect.Ends), settles them.
//   - LastEffect: the last effect id the runner keeps for the issue (core_subjects.minted).
//
// # How each effect is carried
//
//   - owe_task: the engine's start of the owed step (Engine.StartStep) composes the task from where
//     the work stands and the phases row of the report the step follows, raises the entry, opens the
//     run and queues the start; the apply fails where the run it opened is not at the entry owed.
//   - owe_entry: Engine.SendOwedEntryOfStep sends the claim of the run the effect names the task of
//     that run's entry.
//   - stop and notice: a notice row to the issue's owning architect.
//   - refuse: answered in the result (AnswerOf), carried nowhere.
//   - open, close and moot: kept for the composed step (internal/core/daemon), which holds the
//     obligation table.
package workflowcore
