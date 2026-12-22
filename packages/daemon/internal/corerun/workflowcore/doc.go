// Package workflowcore is the workflow core's adapter to the runner (internal/corerun): Load
// builds the State of one issue (internal/core/workflow) from the daemon's tables, Save writes the
// difference a step makes back to them, and Carry gives each effect to its durable queue in the
// apply's own transaction. It reaches the engine (internal/workflow) through an interface of its
// own (Engine), so every start, send, step record, issue write and read of the tree it makes is the
// engine's. The completion route applies a report through Runner and answers AnswerOf of the
// result; the engine's pull request handlers apply the core's pull_request event through
// NewEvents; and the confirmed delivery of an owed task is applied as workflow.NewDelivered under
// DeliveredKey. An apply inside a fact of the engine a handler opened leaves that fact's settle to
// it; any other apply opens and settles a fact of its own.
//
// The engine's merge causes (S5) reach the core through Events.Merge, which answers what the core
// decided (record.MergeDecision), read from the apply's effects and judged nowhere else: a take of
// the task (take_merge) or a hold of its issue-final take (tell_close_holds), each with the pull
// request it names (MergeDecision.Merge), which the engine reads under the configured renames as the
// take does (Engine.TakeMerge); the early notice of an own merge (pr-merged); and, for a
// merge_final, which names no task, the issue-final decision of an issue none of whose tasks stands
// at its merge: enter_verifying (Verified) or merge_waiting (Held). The engine asks that decision
// where no task awaits its merge: at a link's change, at the boot, and after a version of the plan.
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
//     place, its state (held for its children, awaiting them), counts, needs, heads, joins, wait,
//     own pull request (record.PlanPullRequests.Ranked), whether its work was once on main by a fact
//     that has fallen (WasOnMain, plan_tasks.was_on_main), and the retro holds told for its retro's
//     latest run. One read of the issue's pull request rows and of what its tasks' runs name serves
//     every task (record.ReadPlanPullRequests). Save writes a move, a stop or a hold for children,
//     the counts, the heads, the wait (a join at the core's attempt), a rise of WasOnMain
//     (record.Store.MarkWasOnMain, which no write clears), and the retro marks. A move
//     past a task's last step starts, at the apply's settle, each task
//     of the plan that waits and whose needs it made done (Engine.StartReady), as the engine's move
//     past a task's last step does. An issue with no plan rows is its one task "" on today's line at
//     the phase the issue stands in, which has no task row to write. Each task also reads what the
//     core's take of its merge reads (S5): DepartingPull, the pull request the latest ordinary run of
//     its present place at the generation selected (record.PlanPullRequests.Run, the rule every
//     reader of a task's run reads; its recorded absence where that run names none; not known where
//     the place has no run, or, before the task's merge, no open run, as the engine's merger start
//     ranks the task's branch then; for a run with no plan rows, the issue's merge pull request at
//     its merge); TakenMerge, its witness on the generation that its work is on main (the
//     workflow-taken-merge mark, record.TakenMergeSource): the merge it took, or the earlier merge of
//     its own pull request to main, which Save marks in the apply whose step keeps it; and
//     MergeNoticePhase, its standing phase as the record holds it (record.StandingOfTask).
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
//     a move Save leaves to this carrier, the engine's own move enters it (Engine.EnterStep: arrive
//     and startMove, so the status, the merge forward, the sign-off mark, the retro beside the
//     merge and the news are the engine's), else the engine's
//     start of the step where the task stands (Engine.StartStep). Either composes the task from
//     where the work stands, the report the step follows and the move's reason or a failed input's
//     (Engine.AttestationReport), naming the owe effect's id; the apply fails where the run the
//     start opened is not at the entry owed. A move no carrier enters is written as any move.
//   - take_merge: queued like an owed start; it claims the movement Save left to the take (the task
//     done or verifying at its merge: moved there, released there, or standing there already) and
//     hands the engine's one take door the place, the selected pull request and whether the task
//     stands verifying, the issue's last take (Engine.TakeMerge). The door enters the merge place
//     with the merge step written whole and no merger, or makes the release, or takes where the task
//     stands; it writes the outcome the core chose and chooses none. A take that claims no movement
//     fails the apply.
//   - enter_verifying: Engine.EnterVerifyingAtNoTake over Step.Task, the task whose taken merge the
//     issue's verifying stands over: the issue enters verifying with no take, no merge step, no
//     merger and no production check; the door writes that move and chooses none. merge_waiting is
//     neither carried nor kept: Events.Merge answers it as held, and it writes and tells nothing.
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
package workflowcore
