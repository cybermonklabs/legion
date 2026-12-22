// Package workflowcore is the workflow core's adapter to the runner (internal/corerun): Load
// builds the State of one issue (internal/core/workflow) from the daemon's tables, Save writes the
// difference a step makes back to them, and Carry gives each effect to its durable queue in the
// apply's own transaction. It reaches the engine (internal/workflow) through an interface of its
// own (Engine), so every start, send, step record, issue write and read of the tree it makes is the
// engine's. The completion route applies a report through Runner and answers AnswerOf of the
// result; the engine's pull request handlers apply the core's pull_request event through
// NewEvents; the engine's ready triggers and a ready task's first start apply the core's ready and
// ready_first_start events through Events.Ready and Events.ReadyFirstStart, under keys no apply
// spends (Core.Spent); and the confirmed delivery of an owed task is applied as
// workflow.NewDelivered under DeliveredKey. An apply inside a fact of the engine a handler opened
// leaves that fact's settle to it; any other apply opens and settles a fact of its own.
//
// EntryApplied runs at the move's after-start boundary, under the enclosing fact's occurrence key.
// It loads the entered task's own applicable pull request and separate retained-ask row through
// EntryFacts, and writes only the ordered merge_forward carrier operations, in the same transaction.
// It opens no new obligations and does not run the plan's admission checks again.
//
// # What each State field is read from and written to
//
//   - Issue, Tree, Generation, MovedAt, ChildrenWait, ChildrenWaitedAt, OutOfWorkflow: the issues
//     row. Save writes MovedAt (MarkIssueMoved) and, where a task moved or its wait went into or out
//     of a verifying, the issue where its tasks put it with the status of the phase entered
//     (Engine.PutTaskStanding), else, where the issue's mark of a merger's completion owed changed,
//     the issue through Engine.WriteIssue. The wait on children is the await_children carrier's.
//   - MergerOwed: each task's plan row (record.PlanTask.MergerOwedEntry); a run with no plan rows,
//     the issue's mark (record.Issue.MergerCompletionOwed) on its one task. Save writes each debt
//     that changed (record.Store.SetMergerOwed), which keeps the issue's mark of any debt.
//   - SignOffs and the synthetic acceptance completions share one read (record.SignOffsOf).
//     The apply keeps the original database timestamp for an exact ClearSignOff, not the core's
//     millisecond projection. Save writes surviving new marks and never recreates a consumed mark.
//   - Task.RetroOpened: the exact task's retro at the issue's generation, from one read of the
//     run's task retros per load (record.RetrosOfRun), made only where a line walks the retro
//     beside its merge; an ended retro still counts as opened.
//   - Owner (record.ReadOwnerWalk; none where the walk ends at a key that makes no claim token),
//     OwnArchitect (record.OwnerClaim), Lingers (record.TreeLingers),
//     Attests (the stored plan), CloseHeld
//     (Engine.CloseHeld: a link holds the close of a merge already made, or the boot is awaited).
//   - Receipts: for a report, the newest receipt of its claim and commit (record.ReadMergerCompletion),
//     with the task it names; Save marks each new one (record.MarkMergerCompletion).
//   - Evidence: task_attestations (PutAttestation per new row). Told: the attestation's marks of the
//     issue's generation (record.ProcessedUnder; MarkProcessed per new mark).
//   - PullRequest, Linked, Implementer: for a report or a pull request event, the task's pull request
//     as the engine's completion reads it, every review and merge-state field of it, its check line
//     (Engine.HeadChecks), working copy (Engine.WorkingCopyArg) and review_on_github
//     (Engine.CommentReviews); the open linked pull requests
//     (Engine.LinkedPullRequests), whose changed decisions Save writes (Engine.PutLinkedDecision);
//     the task's implementer (Engine.TaskWorker).
//   - OpenChildren (Engine.ChildrenOpen), Beneath (record.WorkBeneath), Resting
//     (record.RestingRoots).
//   - Tasks: plan_tasks and plan_steps of the issue's generation. A task's line is its steps, then
//     the retro and the merge for the task that merges, each with its role, the claim its start runs
//     under, its type, whether it implements, attests (record.AttestingStep) or is the owner's; its
//     place, its state (held for its children, awaiting them), counts, needs, heads, joins, wait and
//     own pull request, and the retro holds told for its retro's latest run. WaitingForNeeds and
//     RecordLeft are the row's waiting and left states; FirstStepAvailability, for a waiting task,
//     is Engine.FirstStepLost; OnIssueBranch is whether the row's branch (record.PlanTask.BranchOf)
//     is the issue's own; MergeMoved is whether the line keeps a merge that the plan in force no
//     longer gives the task (record.StoredPlan.MergesTask). Save writes a move, a stop or a hold for
//     children, the counts, the heads, the wait (a join at the core's attempt), and the retro marks.
//     The tasks a move past a task's last step made ready are the core's to select in the same step
//     (start_ready). An issue with no plan rows is its one task "" on today's line at the phase the
//     issue stands in, which has no task row to write.
//   - Runs: the run that raised each role's latest entry at each place (record.Store.EntryRuns), and
//     for a report its claim's run as the engine's completion reads it, whatever its entry
//     (record.Store.RunOfClaim); a run whose place a later plan left off its task's line reads at
//     place 0. Phase (record.Run.Phase), Reviewed (Engine.ProvenReview), ReviewType and BeforeWait
//     are read from the run. A run is written by the start that raises its entry, never by Save.
//   - Entries: each worker role's highest entry over its runs of every generation and its phases
//     rows (record.RoleEntryRun, record.PhaseRowsEntry), which the next raise goes on from.
//   - Rows: phases rows of a task's places, every handoff field, the whole review decision, the
//     reviewed head and the reviews. A row's failed tasks and rating have no column: the evidence
//     keeps the one, the rate_retro carrier writes the other.
//   - Applied: none is loaded; the runner answers a spent key before the step. Owed: each open
//     step obligation of the issue in the project's obligation table (core_obligation_tables, the
//     one store of an obligation), in episode order, its claim read from the owe_task or owe_entry
//     effect kept as the owed task's detail (owedOn). LastEffect: core_subjects.minted.
//
// # How each effect is carried
//
//   - owe_task: queued until its move's end_step. Where the step moved the task into the owed place,
//     Save leaves the move to Engine.EnterStep, which writes the move without naming the run's end
//     again. A start at the same place goes through Engine.StartStep. Either composes the task from
//     where the work stands, the report the step follows and the move's reason or a failed input's
//     (Engine.AttestationReport), naming the owe effect's id; the apply fails where the run the
//     start opened is not at the entry owed. A move no carrier enters is written as any move.
//   - take_merge: queued like an owed start; the engine's own move into the merge place
//     (Engine.EnterStep), which writes the merge step whole, starts no merger and takes the merge,
//     run as the core's take (Engine.TakesForCore): the step that took the merge selected the
//     tasks it made ready, so the engine's take asks no selection again.
//   - sign_off_credit and retro_beside_merge: queued by task and place and claimed by the entry
//     writer after end_step, or by a deferred move without a worker. A busy start keeps the credit
//     on its saved start. A retro not claimed by a move is written at the end of the apply's queue;
//     unclaimed credit is an error. Engine-written moves use Events.SelectMergeEntry for the same
//     selection and exact mark removal, in the same transaction.
//   - owe_entry: Engine.SendOwedEntryOfStep. end_step: Engine.NameStepEnd, then the queued starts.
//     report_step: Engine.ReportEndedStep. rate_retro: Engine.RateRetro. judge_close:
//     Engine.JudgeClose. read_merge_state: Engine.ReadMergeStateOnCommit. await_children:
//     Engine.AwaitChildren, which tells no notice of its own.
//   - stop, notice, post, role_message, tell: the engine's queue of each row (Engine.Enqueue), behind
//     any start the apply queued; a notice carries the role and phase the core names, else its
//     place's.
//   - late_review, read_attestations, join: the reviewer's report to the input's worker; the ancestry
//     read unless queued already; the join's task_branch row and the start it holds.
//   - refuse: answered in the result (AnswerOf). open, close and moot: kept for the composed step.
//   - start_ready: no early carrier, so the apply's queued starts and moves are written first:
//     Engine.WriteReadyStart of the one operation, on the issue and its plan read again for each, so
//     each operation reads what the one before it wrote. A prepare's branch is followed by the
//     core's ready_first_start in the same transaction (Events.ReadyFirstStart).
package workflowcore
