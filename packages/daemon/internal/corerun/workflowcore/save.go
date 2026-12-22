package workflowcore

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/core"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// Save writes, in tx, what the step changed of issue subject's State: each row it wrote onto the
// role's phases row of that place; each task it moved, stopped, finished or held onto the task's
// plan row, with its counts of returns, its passed and joined heads, what its step waits for and
// the marks of the retro holds told; each attestation it kept, each mark of what the attestation
// told, each receipt of a merger's completion, and the review record of each pull request it changed
// (S3: a linked pull request's decision, the newest deciding review each consumed, the own approval);
// the issue's owed merger's completion and its movement; and, where a task moved or its wait went
// into or out of a verifying, the issue where its tasks put it with the status of the phase it
// entered (Engine.PutTaskStanding), else, where the merger's completion was taken, the issue
// through the engine's one writer of an issue (WriteIssue).
//
// A run is no write of Save's, nor is its end: the start that raises an entry writes its run (the
// owe_task carrier), and the end of the run a task left is written by the start that follows it
// (the engine's start ends its issue's over runs first), else by the core's settle of the fact
// (end_step with Result stopped, endOverRun), each with the end the end_step carrier names. Nor is a
// start: the tasks a move past a task's last step made ready start at the apply's settle
// (queueReady, runReady). The wait on open children is the await_children carrier's to write, with
// the task the held start would have given. Applied, Owed and LastEffect are what the runner keeps:
// the spent key, the kept owed effects and the last minted id.
func (c Core) Save(ctx context.Context, tx pgx.Tx, subject string, was, next workflow.State) error {
	issue, err := c.store.Issue(ctx, tx, subject)
	if err != nil {
		return err
	}
	if issue == nil {
		return fmt.Errorf("save the workflow state of %s: the record holds no such issue", subject)
	}
	stored, err := c.store.Plan(ctx, tx, subject, issue.Generation)
	if err != nil {
		return err
	}
	lines := linesOf(stored)
	if err := c.saveRows(ctx, tx, issue.Key, lines, was.Rows, next.Rows, next.PullRequest); err != nil {
		return err
	}
	standing, taskFinished, err := c.saveTasks(ctx, tx, *issue, lines, was.Tasks, next)
	if err != nil {
		return err
	}
	if err := c.saveEvidence(ctx, tx, *issue, was.Evidence, next.Evidence); err != nil {
		return err
	}
	for _, mark := range next.Told {
		if slices.Contains(was.Told, mark) {
			continue
		}
		if _, err := c.store.MarkProcessed(ctx, tx, mark.Kind, mark.Key); err != nil {
			return err
		}
	}
	// Each point of a lost worker the step kept is a mark of its own (lostWorkerKey), which the next
	// Load reads back (lostWorkers).
	for _, point := range next.LostWorkers {
		if slices.Contains(was.LostWorkers, point) {
			continue
		}
		if _, err := c.store.MarkProcessed(ctx, tx, lostWorkerKind, lostWorkerKey(*issue, point)); err != nil {
			return err
		}
	}
	for _, receipt := range next.Receipts {
		if slices.Contains(was.Receipts, receipt) {
			continue
		}
		if err := record.MarkMergerCompletion(ctx, c.store, tx, issue.Key, claim.Token(receipt.Claim), receipt.Commit, uint64(receipt.Generation),
			receipt.Entry); err != nil {
			return err
		}
	}
	// The core writes each pull request's review record (INFRA-3570 S3, LEGION's Q5): the decision a
	// linked pull request holds of its own, the newest deciding review each consumed, and the
	// approval of the task's own. A pull request whose review record is as it was is left alone.
	prs := append([]workflow.PullRequest{next.PullRequest}, next.Linked...)
	before := append([]workflow.PullRequest{was.PullRequest}, was.Linked...)
	for _, pr := range prs {
		if pr.State == "" || pr.Number == 0 {
			continue
		}
		if i := slices.IndexFunc(before, func(b workflow.PullRequest) bool {
			return b.Repo == pr.Repo && b.Number == pr.Number
		}); i >= 0 && reviewRecordOf(before[i]) == reviewRecordOf(pr) && reflect.DeepEqual(before[i].Decision, pr.Decision) {
			continue
		}
		if err := c.flow.PutPullRequestReview(ctx, tx, pr.Repo, int(pr.Number), record.ReviewOrder{SubmittedAt: clockOrZero(pr.SeenAt), ID: pr.SeenID},
			decisionTo(pr.Decision), approvalTo(pr)); err != nil {
			return err
		}
	}
	completed := was.MergerOwed && !next.MergerOwed
	if completed {
		issue.MergerCompletionOwed = false
	}
	if next.MovedAt > was.MovedAt {
		if err := c.store.MarkIssueMoved(ctx, tx, issue.Key, clockOf(next.MovedAt)); err != nil {
			return err
		}
	}
	if standing != "" {
		return c.flow.PutTaskStanding(ctx, tx, *issue, standing, taskFinished)
	}
	if !completed {
		return nil
	}
	return c.flow.WriteIssue(ctx, tx, *issue)
}

// saveRows writes each row of next that is not in was as it stands onto its phases row: the
// role's row of the task and place, as the store keys it, a new one where the role has none
// there. It writes the fields the core holds and leaves the rest of the row, its counts among them,
// as they stand. A row's failed tasks and rating are no column's: the evidence keeps the one and
// the rate_retro carrier writes the other. The row of an owner's acceptance is no phases row: its
// completion is the owner's sign-off (the core's sign_off event), which the store keeps as the
// place's sign-off (record.Store.MarkSignedOff, keeping the first moment of a generation), as the
// load presents it (signOffRows). A completion the step cleared, as the entry into the acceptance
// clears a sign-off of an earlier visit (the core's enter), deletes the place's sign-off
// (record.Store.TakeSignOff), so no later load presents it as the sign-off of this visit. A decision
// the core carries forward, marks or clears keeps the pull request the prior decision names
// (record.ReviewDecision.PullRequest): the prior is the decision of the same review, the same
// Review and Entry, and reads the same. A review with another id is another decision, whatever its
// words, so a deciding decision the core newly writes (INFRA-3570 S3: the core alone decides the
// round, as the engine's review handler did before) names ownPull, the task's own pull request it
// was decided on. The words still count beside the identity: a review GitHub gave no id (Review 0)
// can decide (reviewFresh) and has no identity to tell it from another.
func (c Core) saveRows(ctx context.Context, tx pgx.Tx, issue string, lines []line, was, next []workflow.Row, ownPull workflow.PullRequest) error {
	var phases []record.PhaseRow
	for _, row := range next {
		before, held := rowIn(was, row.Task, row.Place, row.Role)
		if held && reflect.DeepEqual(before, row) {
			continue
		}
		l, ok := lineOf(lines, row.Task)
		if !ok {
			return fmt.Errorf("save the row of %s at place %d of task %s of %s: the plan holds no such task", row.Role, row.Place, row.Task, issue)
		}
		if row.Place >= 1 && row.Place <= int64(len(l.phases)) && l.phases[row.Place-1] == phase.Accepting {
			switch {
			case row.Completed != 0:
				if err := c.store.MarkSignedOff(ctx, tx, l.task.ID, l.taskPlace(row.Place), clockOf(row.Completed)); err != nil {
					return err
				}
			case held && before.Completed != 0:
				if _, err := c.store.TakeSignOff(ctx, tx, l.task.ID, l.taskPlace(row.Place)); err != nil {
					return err
				}
			}
			continue
		}
		if phases == nil {
			var err error
			if phases, err = c.store.Phases(ctx, tx, issue); err != nil {
				return err
			}
		}
		written := recordRowOf(phases, issue, l, row.Place, claim.Role(row.Role))
		written.Claim, written.HandoffCommit, written.Verdict, written.Summary = claim.Token(row.Claim), row.Commit, row.Verdict, row.Summary
		written.HandoffRecord, written.HandoffVersion, written.CompletedAt = row.Record, int(row.Version), clockOf(row.Completed)
		written.HandoffReport, written.HandoffSession = row.Report, row.Session
		decision := decisionTo(row.Decision)
		switch prior := written.Decision; {
		case decision == nil:
		case prior != nil && prior.Review == decision.Review && prior.Entry == decision.Entry && prior.State == decision.State &&
			prior.Head == decision.Head && prior.Body == decision.Body && prior.Person == decision.Person:
			decision.PullRequest = prior.PullRequest
		case ownPull.State != "" && (row.Decision.State == workflow.DecisionApproved || row.Decision.State == workflow.DecisionChangesRequested):
			decision.PullRequest = &record.StepPullRequest{Repo: ownPull.Repo, Number: int(ownPull.Number)}
		}
		written.Decision, written.ReviewedHead, written.Reviews = decision, row.ReviewedHead, reviewsTo(row.Reviews)
		if err := c.store.PutPhase(ctx, tx, written); err != nil {
			return err
		}
	}
	return nil
}

// recordRowOf is the record row the core's row of role at place of l is, as record.RoleRowAt finds
// it among phases: the step's own row where one stands, else the role's row of no step, which
// stands for it until the step's entry moves it there; a new row of the step only where neither
// stands.
func recordRowOf(phases []record.PhaseRow, issue string, l line, at int64, role claim.Role) record.PhaseRow {
	task, place := l.rowKey(at)
	own, noStep := -1, -1
	for i, stands := range phases {
		switch {
		case stands.Role != role:
		case stands.StepTask == task && stands.StepPlace == place:
			own = i
		case stands.StepTask == "" && stands.StepPlace == 0 && noStep < 0:
			noStep = i
		}
	}
	switch {
	case own >= 0:
		return phases[own]
	case noStep >= 0:
		return phases[noStep]
	}
	return record.PhaseRow{Issue: issue, Role: role, StepTask: task, StepPlace: place}
}

// saveTasks writes each task of next that the step changed onto its plan row, and answers the task
// whose move, or whose wait into or out of a verifying, puts the issue where it stands, "" for
// none: its place and state, a hold for its
// children before its retro with the marks of the holds told for the
// retro's latest run, its counts of returns, its passed and joined heads, and what its step waits
// for, a join at the attempt the core raised. A move, a stop and a hold for the task's children
// written here end the wait of the step the task stood at (record.MoveTask, StopTask), so a step
// that waits for nothing after one of them has no wait left to write, and the record refuses that
// write on a task the move left held or stopped. Leave runnable entries to the start carrier.
// Leave verifying to the merge carrier even when the task already stands at its merge; otherwise
// the carrier would find no merge to take. The release of a task held for its children before its
// retro (the settle's releaseHeldRetro: held for them, then running or verifying at the same
// place) writes the task free of its hold here, and leaves the rest of the release, the issue's
// status and write among it, to the carrier of its start (deferRelease, Engine.ReleaseHeldStep). A
// move past the task's last step is kept for the apply's settle, which starts each task it made
// ready (queueReady). A move into the wait on open children is the await_children carrier's to
// stand the issue in, so it puts the issue nowhere here. The task of a run with no plan rows has no
// row, and the step moves it nowhere.
// The finish signal marks a new pass of the last step. Attesting a task that already passed
// writes a new task state but supplies no finish signal.
func (c Core) saveTasks(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line, was []workflow.Task, next workflow.State) (string, bool, error) {
	standing, awaiting, finished := "", false, false
	returnDeferred := false
	for _, task := range next.Tasks {
		before, _ := taskIn(was, task.ID)
		l, ok := lineOf(lines, task.ID)
		if !ok || !l.planned {
			continue
		}
		// The stale steps that run again in place at the merge, why they are owed, and the pull
		// request the merge stands on are the core's alone (S3): written whenever the step changed
		// them, before any move, so a move into the merge keeps the binding it was given
		// (record.Store.MoveTask).
		if !slices.Equal(task.Reruns, before.Reruns) || task.RerunWhy != before.RerunWhy {
			if err := c.store.SetTaskReruns(ctx, tx, issue.Key, issue.Generation, task.ID, task.Reruns, task.RerunWhy); err != nil {
				return "", false, err
			}
		}
		if task.MergePull != before.MergePull {
			if err := c.store.SetMergePull(ctx, tx, issue.Key, issue.Generation, task.ID, int(task.MergePull)); err != nil {
				return "", false, err
			}
		}
		// Each rise of the task's count of returns is one return, counted once (Engine.RecordPass: the
		// pass and its phase pair, and the deployment's hooks that count it), a return to the place it
		// stood at among them, whose pair is `<phase>-<phase>`.
		if task.Pass > before.Pass && before.At >= 1 && task.At >= 1 {
			if err := c.flow.RecordPass(ctx, tx, issue, task.ID, l.phases[before.At-1], l.phases[task.At-1],
				task.State == workflow.TaskAwaitingChildren); err != nil {
				return "", false, err
			}
		}
		// A task the step starts gets its branch first, as the engine's start of a ready task gives
		// it (record.Store.AssignTaskBranch through startTaskCopy: once, the issue's own branch for
		// the first task of the generation, else a give of its slug), so its join, its pull request
		// and its runs name its own branch.
		if task.State == workflow.TaskRunning && l.task.Branch == "" && (task.At != before.At || task.Wait != before.Wait || task.State != before.State) {
			if _, err := c.store.AssignTaskBranch(ctx, tx, l.task.ID); err != nil {
				return "", false, err
			}
		}
		// A task waiting for its needs (record.TaskWaiting) reads as running; the step that starts it
		// at its place, waiting for its join or not, writes it running there first.
		starts := l.task.State == record.TaskWaiting && task.State == workflow.TaskRunning && (task.Wait != before.Wait || task.At != before.At)
		waitEnded := false
		if task.At != before.At || task.State != before.State || starts {
			var err error
			switch {
			case task.State == workflow.TaskHeldForChildren:
				if err = c.store.MoveTask(ctx, tx, l.task.ID, l.taskPlace(task.At), record.TaskRunning); err == nil {
					err = c.store.HoldTask(ctx, tx, l.task.ID, record.HoldForChildren)
				}
				waitEnded = true
			case before.State == workflow.TaskHeldForChildren && task.At == before.At &&
				(task.State == workflow.TaskRunning || task.State == workflow.TaskVerifying):
				if err = c.store.ReleaseTask(ctx, tx, l.task.ID); err == nil {
					deferRelease(ctx, issue.Key, l, task.At, task.State)
				}
			case task.State == workflow.TaskVerifying && deferMove(ctx, issue.Key, l, before.At, task.At, task.State):
			case task.State == workflow.TaskRunning && task.At != before.At &&
				(task.Wait == "" || task.Wait == workflow.WaitAgent) &&
				deferMove(ctx, issue.Key, l, before.At, task.At, task.State):
				returnDeferred = returnDeferred || passedSteps(before.State)
			default:
				err = c.store.MoveTask(ctx, tx, l.task.ID, l.taskPlace(task.At), recordState(task.State))
				waitEnded = true
			}
			if err != nil {
				return "", false, err
			}
			switch {
			case task.State == workflow.TaskAwaitingChildren:
				awaiting = true
			case standing == "" && !deferredMove(ctx, task.ID):
				standing = task.ID
			}
			// A move past the task's last step starts, at the apply's settle, each task of the plan
			// that move made ready, as the engine's move past a task's last step starts them after it.
			if passedSteps(task.State) && !passedSteps(before.State) {
				finished = true
				role := ""
				if before.At >= 1 && before.At <= int64(len(before.Line)) {
					role = before.Line[before.At-1].Role
				}
				if err := queueReady(ctx, issue.Key, task.ID, claim.Role(role)); err != nil {
					return "", false, err
				}
			}
		}
		if err := c.saveRetroHeld(ctx, tx, issue, l, before, task); err != nil {
			return "", false, err
		}
		if task.Pass != before.Pass {
			counts, err := c.store.ReturnCounts(ctx, tx, issue.Key, issue.Generation, task.ID)
			if err != nil {
				return "", false, err
			}
			counts.Pass = int(task.Pass)
			if err := c.store.PutReturnCounts(ctx, tx, issue.Key, issue.Generation, task.ID, counts); err != nil {
				return "", false, err
			}
		}
		if task.PassedHead != before.PassedHead && task.PassedHead != "" {
			if err := c.store.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task.ID, task.PassedHead); err != nil {
				return "", false, err
			}
		}
		if task.JoinedHead != before.JoinedHead || !slices.Equal(task.JoinedInputs, before.JoinedInputs) {
			if err := c.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, task.ID, task.JoinedHead, headsOf(task.JoinedInputs)); err != nil {
				return "", false, err
			}
		}
		if task.Wait != before.Wait && (task.Wait != "" || !waitEnded) {
			if err := c.saveWait(ctx, tx, issue, task, clockOf(next.MovedAt)); err != nil {
				return "", false, err
			}
		}
		// A wait for a verifying moves no task, but the issue's standing reads it: a running task
		// held for the verifying stands as a passed one while the issue's own state is verifying
		// (workflow's derivedStanding, heldForVerifying). So a wait into or out of it, the hold
		// (waitVerifying) or its release (releaseVerifying), puts the issue where its tasks put it
		// now, as a move does; a task whose move a carrier enters leaves the write to that carrier.
		if standing == "" && task.Wait != before.Wait &&
			(task.Wait == workflow.WaitVerifying || before.Wait == workflow.WaitVerifying) && !deferredMove(ctx, task.ID) {
			standing = task.ID
		}
	}
	if awaiting {
		return "", false, nil
	}
	// A deferred return still looks finished in the store until its carrier moves it.
	return standing, finished && !returnDeferred, nil
}

// passedSteps says a task in state passed its own steps: done, or passed and waiting for its
// attestation (record.TaskState.StepsPassed). The done task that merges reads as verifying while
// its issue's close waits, and the move into verifying starts nothing.
func passedSteps(state workflow.TaskState) bool {
	return state == workflow.TaskPassed || state == workflow.TaskDone
}

// saveWait writes what task's step waits for: a join at the attempt the core raised, which the
// record raises itself (record.Store.WaitForJoin), so the apply fails where the two differ; else
// the wait, since at for a step that waits.
func (c Core) saveWait(ctx context.Context, tx pgx.Tx, issue record.Issue, task workflow.Task, at time.Time) error {
	if task.Wait == workflow.WaitJoin {
		attempt, err := c.store.WaitForJoin(ctx, tx, issue.Key, issue.Generation, task.ID, at)
		if err != nil {
			return err
		}
		if int64(attempt) != task.JoinAttempt {
			return fmt.Errorf("write the join of task %s of %s: the core waits for attempt %d, and the record raised attempt %d",
				task.ID, issue.Key, task.JoinAttempt, attempt)
		}
		return nil
	}
	var since *time.Time
	if task.Wait != "" {
		since = &at
	}
	return c.store.SetStepWait(ctx, tx, issue.Key, issue.Generation, task.ID, record.StepWait(task.Wait), since)
}

// saveRetroHeld marks, for the latest run of task's retro, its entry into the hold for its
// children, a hold entered by a move back out of merging, and each hold of the retro newly told
// (retro-held-entered, retro-held-moved-back, retro-held-told), as the engine's tellRetroHeld marks
// them. The move back is marked where the task's RetroHeldMovedBack rises, so a later fact loads it
// (retroHeldMovedBack) and its tells of a new hold for the run name that move.
func (c Core) saveRetroHeld(ctx context.Context, tx pgx.Tx, issue record.Issue, l line, before, task workflow.Task) error {
	entered := task.State == workflow.TaskHeldForChildren && before.State != workflow.TaskHeldForChildren
	movedBack := task.RetroHeldMovedBack && !before.RetroHeldMovedBack
	var told []string
	for _, code := range task.RetroHeldTold {
		if !slices.Contains(before.RetroHeldTold, code) {
			told = append(told, code)
		}
	}
	if !entered && !movedBack && len(told) == 0 {
		return nil
	}
	run, err := c.retroRun(ctx, tx, issue, l)
	if err != nil || run == "" {
		return err
	}
	if entered {
		if _, err := c.store.MarkProcessed(ctx, tx, "retro-held-entered", run); err != nil {
			return err
		}
	}
	if movedBack {
		if _, err := c.store.MarkProcessed(ctx, tx, "retro-held-moved-back", run); err != nil {
			return err
		}
	}
	for _, code := range told {
		if _, err := c.store.MarkProcessed(ctx, tx, "retro-held-told", run+":"+code); err != nil {
			return err
		}
	}
	return nil
}

// saveEvidence writes each attestation of next that was does not hold as it stands
// (record.Store.PutAttestation): the core applied the store's fence on an earlier read already.
func (c Core) saveEvidence(ctx context.Context, tx pgx.Tx, issue record.Issue, was, next []workflow.Attestation) error {
	for _, a := range next {
		if slices.Contains(was, a) {
			continue
		}
		if err := c.store.PutAttestation(ctx, tx, record.Attestation{Issue: issue.Key, Generation: issue.Generation, Task: a.Task,
			Attester: a.Attester, Position: int(a.Position), Entry: a.Entry, Attempt: int(a.Attempt), SourceHead: a.SourceHead,
			ReadHead: a.ReadHead, Verdict: a.Verdict, Report: a.Report}); err != nil {
			return err
		}
	}
	return nil
}

// decisionTo is d as the record keeps a review decision, nil for the zero decision.
func decisionTo(d workflow.ReviewDecision) *record.ReviewDecision {
	if reflect.DeepEqual(d, workflow.ReviewDecision{}) {
		return nil
	}
	written := &record.ReviewDecision{State: d.State, Head: d.Head, Body: d.Body, Person: d.Person, Refused: d.Refused,
		ToldStuckHead: d.ToldHead, ToldStuckState: record.MergeState(d.ToldState), Review: d.Review, Entry: d.Entry, Base: d.Base,
		Stuck: slices.Clone(d.Stuck)}
	if d.Deferred != (workflow.DeferredStuck{}) {
		written.DeferredStuck = &record.DeferredReviewStuck{Repo: d.Deferred.Repo, Number: int(d.Deferred.Number), Head: d.Deferred.Head,
			HandoffRecord: d.Deferred.Record, HandoffVersion: int(d.Deferred.Version), Episode: d.Deferred.Episode}
	}
	for _, told := range d.Told {
		written.ToldStuck = append(written.ToldStuck, record.StuckTold{State: record.MergeState(told.State), Hold: record.StuckHold(told.Hold)})
	}
	return written
}

// reviewRecord is the part of a pull request's review record other than its decision, compared
// whole: the newest deciding review it consumed, its approval, why the approval last reset, and the
// merger's mark.
type reviewRecord struct {
	seenAt     core.Time
	seenID     int64
	approval   workflow.Approval
	resetWhy   string
	mergerTold string
}

func reviewRecordOf(pr workflow.PullRequest) reviewRecord {
	return reviewRecord{seenAt: pr.SeenAt, seenID: pr.SeenID, approval: pr.Approval, resetWhy: pr.ResetWhy, mergerTold: pr.MergerTold}
}

// approvalTo is the approval of pr, a task's own pull request, as the record keeps it (R13 v117): yes
// or no, why it last reset and the merger's mark; nil where the core holds none of the three.
func approvalTo(pr workflow.PullRequest) *record.Approval {
	if !pr.Approval.Yes && pr.ResetWhy == "" && pr.MergerTold == "" {
		return nil
	}
	return &record.Approval{Yes: pr.Approval.Yes, Head: pr.Approval.Head, ResetWhy: pr.ResetWhy, MergerTold: pr.MergerTold}
}

// clockOrZero is t as the record keeps a moment, the zero moment for 0.
func clockOrZero(t core.Time) time.Time {
	if t == 0 {
		return time.Time{}
	}
	return clockOf(t)
}

// reviewsTo is reviews as a phases row keeps them, by claim; nil for none.
func reviewsTo(reviews []workflow.ReviewRead) map[claim.Token]record.ReviewRead {
	if len(reviews) == 0 {
		return nil
	}
	written := make(map[claim.Token]record.ReviewRead, len(reviews))
	for _, review := range reviews {
		written[claim.Token(review.Claim)] = record.ReviewRead{Head: review.Head, Entry: review.Entry}
	}
	return written
}

func rowIn(rows []workflow.Row, task string, place int64, role string) (workflow.Row, bool) {
	for _, row := range rows {
		if row.Task == task && row.Place == place && row.Role == role {
			return row, true
		}
	}
	return workflow.Row{}, false
}

func taskIn(tasks []workflow.Task, id string) (workflow.Task, bool) {
	for _, task := range tasks {
		if task.ID == id {
			return task, true
		}
	}
	return workflow.Task{}, false
}
