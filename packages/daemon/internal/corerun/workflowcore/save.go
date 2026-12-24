package workflowcore

import (
	"context"
	"fmt"
	"reflect"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	"github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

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
	if err := c.saveRows(ctx, tx, issue.Key, lines, was.Rows, next.Rows); err != nil {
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
	for _, pr := range next.Linked {
		if i := slices.IndexFunc(was.Linked, func(before workflow.PullRequest) bool {
			return before.Repo == pr.Repo && before.Number == pr.Number
		}); i >= 0 && reflect.DeepEqual(was.Linked[i].Decision, pr.Decision) {
			continue
		}
		if err := c.flow.PutLinkedDecision(ctx, tx, pr.Repo, int(pr.Number), decisionTo(pr.Decision)); err != nil {
			return err
		}
	}
	for _, old := range was.Tasks {
		if now, ok := taskIn(next.Tasks, old.ID); ok && old.Wait == workflow.WaitAttestation && now.Wait != workflow.WaitAttestation {
			if err := c.flow.DropDismissedDecisions(ctx, tx, *issue, old.ID); err != nil {
				return err
			}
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

func (c Core) saveRows(ctx context.Context, tx pgx.Tx, issue string, lines []line, was, next []workflow.Row) error {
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
		decision.CarryReviewSource(written.Decision)
		written.Decision, written.ReviewedHead, written.Reviews = decision, row.ReviewedHead, reviewsTo(row.Reviews)
		if err := c.store.PutPhase(ctx, tx, written); err != nil {
			return err
		}
	}
	return nil
}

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
	case noStep >= 0 && !(l.planned && at == 0):
		return phases[noStep]
	}
	return record.PhaseRow{Issue: issue, Role: role, StepTask: task, StepPlace: place}
}

func (c Core) saveTasks(ctx context.Context, tx pgx.Tx, issue record.Issue, lines []line, was []workflow.Task, next workflow.State) (string, bool, error) {
	standing, awaiting, finished := "", false, false
	returnDeferred := false
	queue, _ := ctx.Value(startsKey{}).(*starts)
	for _, task := range next.Tasks {
		before, _ := taskIn(was, task.ID)
		l, ok := lineOf(lines, task.ID)
		if !ok || !l.planned {
			continue
		}
		if task.Pass > before.Pass && before.At >= 1 && task.At >= 1 {
			if err := c.flow.RecordPass(ctx, tx, issue, task.ID, l.phases[before.At-1], l.phases[task.At-1],
				task.State == workflow.TaskAwaitingChildren); err != nil {
				return "", false, err
			}
		}
		atRest := l.task.State == record.TaskWaiting || l.task.State == record.TaskStopped
		starts := atRest && task.State == workflow.TaskRunning && (task.Wait != before.Wait || task.At != before.At || task.State != before.State)
		startedJoin := false
		waitEnded := false
		if task.At != before.At || task.State != before.State || starts {
			var err error
			switch {
			case (task.State == workflow.TaskRunning || task.State == workflow.TaskVerifying) && task.At != before.At &&
				(task.Wait == "" || task.Wait == workflow.WaitAgent) &&
				deferMove(ctx, issue.Key, l, before.At, task.At, task.State):
				returnDeferred = returnDeferred || task.State == workflow.TaskRunning && passedSteps(before.State)
			case task.State == workflow.TaskHeldForChildren:
				if atRest {
					_, err = c.store.StartTask(ctx, tx, l.task.ID, l.taskPlace(task.At), clockOf(next.MovedAt))
				} else {
					err = c.store.MoveTask(ctx, tx, l.task.ID, l.taskPlace(task.At), record.TaskRunning)
				}
				if err == nil {
					err = c.store.HoldTask(ctx, tx, l.task.ID, record.HoldForChildren)
				}
				waitEnded = true
			case before.State == workflow.TaskHeldForChildren && task.At == before.At &&
				(task.State == workflow.TaskRunning || task.State == workflow.TaskVerifying):
				if err = c.store.ReleaseTask(ctx, tx, l.task.ID); err == nil {
					deferRelease(ctx, issue.Key, l, task.At, task.State)
				}
			case starts:
				var attempt int
				attempt, err = c.store.StartTask(ctx, tx, l.task.ID, l.taskPlace(task.At), clockOf(next.MovedAt))
				startedJoin = task.Wait == workflow.WaitJoin
				if err == nil && (startedJoin && int64(attempt) != task.JoinAttempt || !startedJoin && attempt != 0) {
					err = fmt.Errorf("start task %s of %s: core waits for %q at join attempt %d, record started join attempt %d",
						task.ID, issue.Key, task.Wait, task.JoinAttempt, attempt)
				}
				waitEnded = true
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
		passedChanged := task.PassedHead != before.PassedHead
		joinedChanged := task.JoinedHead != before.JoinedHead
		inputsChanged := !slices.Equal(task.JoinedInputs, before.JoinedInputs)
		if joinedChanged && !inputsChanged && task.JoinedHead != "" &&
			(!passedChanged || task.PassedHead == task.JoinedHead) &&
			queue != nil && slices.ContainsFunc(queue.stepEffects, func(e composed.WorkflowEffect) bool {
			return e.Part == composed.PartWorkflow && e.Issue == issue.Key && e.Workflow.Kind == workflow.EffectEndStep &&
				e.Workflow.Step.Task == task.ID && e.Workflow.Step.Place == before.At && e.Workflow.Step.Result == workflow.ResultPassed
		}) {
			if err := c.store.PassStep(ctx, tx, issue.Key, issue.Generation, task.ID, task.JoinedHead, passedChanged); err != nil {
				return "", false, err
			}
		} else {
			if passedChanged && task.PassedHead != "" {
				if err := c.store.SetPassedHead(ctx, tx, issue.Key, issue.Generation, task.ID, task.PassedHead); err != nil {
					return "", false, err
				}
			}
			if joinedChanged || inputsChanged {
				if err := c.store.SetJoinedHeads(ctx, tx, issue.Key, issue.Generation, task.ID, task.JoinedHead, headsOf(task.JoinedInputs)); err != nil {
					return "", false, err
				}
			}
		}
		if !startedJoin && task.Wait != before.Wait && (task.Wait != "" || !waitEnded) {
			if err := c.saveWait(ctx, tx, issue, task, clockOf(next.MovedAt)); err != nil {
				return "", false, err
			}
		}
		if standing == "" && task.Wait != before.Wait &&
			(task.Wait == workflow.WaitVerifying || before.Wait == workflow.WaitVerifying) && !deferredMove(ctx, task.ID) {
			standing = task.ID
		}
	}
	if awaiting {
		return "", false, nil
	}
	return standing, finished && !returnDeferred, nil
}

func passedSteps(state workflow.TaskState) bool {
	return state == workflow.TaskPassed || state == workflow.TaskDone
}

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

func decisionTo(d workflow.ReviewDecision) *record.ReviewDecision {
	if reflect.DeepEqual(d, workflow.ReviewDecision{}) {
		return nil
	}
	written := &record.ReviewDecision{State: d.State, Head: d.Head, Body: d.Body, Person: d.Person, Refused: d.Refused,
		ToldStuckHead: d.ToldHead, ToldStuckState: record.MergeState(d.ToldState)}
	if d.Deferred != (workflow.DeferredStuck{}) {
		written.DeferredStuck = &record.DeferredReviewStuck{Repo: d.Deferred.Repo, Number: int(d.Deferred.Number), Head: d.Deferred.Head,
			HandoffRecord: d.Deferred.Record, HandoffVersion: int(d.Deferred.Version)}
	}
	for _, told := range d.Told {
		written.ToldStuck = append(written.ToldStuck, record.StuckTold{State: record.MergeState(told.State), Hold: record.StuckHold(told.Hold)})
	}
	return written
}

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
