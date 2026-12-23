package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

func (s *Postgres) AssignTaskBranch(ctx context.Context, tx pgx.Tx, task TaskID) (string, error) {
	describe := fmt.Sprintf("give task %s of %s at generation %d its branch", task.id, task.issue, task.generation)
	if task.zero() {
		return "", fmt.Errorf("%s: %w", describe, errNoTask)
	}
	rows, err := tx.Query(ctx, `select task, branch, state from plan_tasks where issue = $1 and generation = $2
		order by task for update`, task.issue, int64(task.generation))
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	type taskRow struct {
		task, branch string
		state        TaskState
	}
	tasks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRow, error) {
		var r taskRow
		return r, row.Scan(&r.task, &r.branch, &r.state)
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	given := map[string]bool{}
	held := false
	for _, r := range tasks {
		switch {
		case r.task == task.id && r.branch != "":
			return r.branch, nil
		case r.task == task.id:
			held = true
		case r.state != TaskWaiting || r.branch != "":
			given[PlanTask{Branch: r.branch}.BranchOf(task.issue)] = true
		}
	}
	if !held {
		return "", fmt.Errorf("%s: the plan holds no such task", describe)
	}
	names, err := tx.Query(ctx, `select branch, one_task, generation = $2 from plan_branches where issue = $1 and (generation = $2
		or (branch <> $3 and generation < (select newest_next_change from issues where key = $1 and newest_next_change <= $2)))`,
		task.issue, int64(task.generation), claim.IssueBranch(task.issue))
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	type nameRow struct {
		branch  string
		oneTask bool
		current bool
	}
	named, err := pgx.CollectRows(names, func(row pgx.CollectableRow) (nameRow, error) {
		var r nameRow
		return r, row.Scan(&r.branch, &r.oneTask, &r.current)
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	var gave []nameRow
	for _, r := range named {
		if r.current {
			gave = append(gave, r)
		} else {
			given[r.branch] = true
		}
	}
	alone := len(tasks) == 1
	if !alone || slices.ContainsFunc(gave, func(r nameRow) bool { return !r.oneTask }) {
		for _, r := range gave {
			given[r.branch] = true
		}
	}
	branch, slug := claim.IssueBranch(task.issue), plan.TaskSlug(task.id)
	for give := 1; given[branch]; give++ {
		branch = claim.TaskBranchOfGive(task.issue, slug, give)
	}
	if _, err := tx.Exec(ctx, `insert into plan_branches (issue, generation, branch, one_task) values ($1, $2, $3, $4)
		on conflict (issue, generation, branch) do nothing`, task.issue, int64(task.generation), branch, alone); err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	if _, err := tx.Exec(ctx, `update plan_tasks set branch = $4 where issue = $1 and generation = $2 and task = $3`,
		task.issue, int64(task.generation), task.id, branch); err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return branch, nil
}

func (s *Postgres) SetJoinResult(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, needs []string, unmerged bool) error {
	describe := fmt.Sprintf("write the end of the join of task %s of %s at generation %d", task, issue, generation)
	if needs == nil {
		needs = []string{}
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set join_conflicts = $4, join_unmerged = $5 where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, needs, unmerged)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) HoldTask(ctx context.Context, tx pgx.Tx, task TaskID, reason HoldReason) error {
	describe := fmt.Sprintf("hold task %s of %s at generation %d for %q", task.id, task.issue, task.generation, reason)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	switch reason {
	case "", HoldEscalated, HoldForChildren:
	case HoldTaskStopped:
		return fmt.Errorf("%s: a stop is StopTask's, which records why", describe)
	default:
		return fmt.Errorf("%s: a task is held for no such reason", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set state = 'held', hold_reason = $4
		where issue = $1 and generation = $2 and task = $3 and state in ('running', 'held')`, task.issue, int64(task.generation), task.id, string(reason))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running or held", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) ReleaseTask(ctx context.Context, tx pgx.Tx, task TaskID) error {
	describe := fmt.Sprintf("release task %s of %s at generation %d", task.id, task.issue, task.generation)
	if task.zero() {
		return fmt.Errorf("%s: %w", describe, errNoTask)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set state = case when running_kind = '' then 'waiting' else 'running' end,
		hold_reason = '', hold_origin_unknown = false
		where issue = $1 and generation = $2 and task = $3 and state = 'held'`, task.issue, int64(task.generation), task.id)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is held", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) SetReviewRoundStart(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, at time.Time, held HeldReviewApproval) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set review_round_started_at = $4,
		review_round_held = case when $6::text <> '' then jsonb_build_object('author', $5::text, 'head', $6::text) end
		where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task, at.UTC(), strings.ToLower(held.Author), held.Head)
	if err != nil {
		return fmt.Errorf("record the start of the review round for task %s of %s: %w", task, issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

func (s *Postgres) WaitForJoin(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, at time.Time) (int, error) {
	describe := fmt.Sprintf("write that the step of task %s of %s at generation %d waits for its join", task, issue, generation)
	var attempt int
	err := tx.QueryRow(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5, join_attempt = join_attempt + 1,
		review_round_started_at = coalesce(review_round_started_at,
			case when step_wait in ('join', 'agent') then step_wait_since end, $5::timestamptz)
		where issue = $1 and generation = $2 and task = $3 and state = 'running' returning join_attempt`,
		issue, int64(generation), task, string(StepWaitJoin), at).Scan(&attempt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	if err != nil {
		return 0, fmt.Errorf("%s: %w", describe, err)
	}
	noteRecordWrite(ctx)
	return attempt, nil
}

func (s *Postgres) SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait StepWait, at *time.Time) error {
	describe := fmt.Sprintf("write what the step of task %s of %s at generation %d waits for, %q", task, issue, generation, wait)
	switch {
	case wait != StepWaitNone && wait != StepWaitAgent && wait != StepWaitAttestation && wait != StepWaitVerifying:
		return fmt.Errorf("%s: a step waits for no such thing", describe)
	case (wait == StepWaitNone) != (at == nil):
		return fmt.Errorf("%s: a wait names the moment it began, and no wait names one", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5,
		review_round_started_at = coalesce(review_round_started_at,
			case when step_wait in ('join', 'agent') then step_wait_since end,
			case when $4 = 'agent' then $5::timestamptz end),
		agent_wait_effect = case when $6 then 0 else agent_wait_effect end
		where issue = $1 and generation = $2 and task = $3
		and (state = 'running' or state = 'passed' and $4 in ('', $7)
			or state = 'held' and step_wait = $7 and $4 = $8)`,
		issue, int64(generation), task, string(wait), at, wait == StepWaitNone, string(StepWaitVerifying), string(StepWaitAttestation))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) KeepWaitedStart(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, start WaitedStart) error {
	describe := fmt.Sprintf("keep the start of the step of task %s of %s at generation %d for after its wait", task, issue, generation)
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait_from = $4, start_report = $5, start_reason = $6, start_task = $7, start_moved_back = $8,
		start_readmission = $9, start_pull_known = $10, start_pull_repo = $11, start_pull_number = $12, start_first = $13, agent_wait_effect = $18,
		start_fresh = $19
		where issue = $1 and generation = $2 and task = $3 and state = $14 and step_wait in ($15, $16, $17)`,
		issue, int64(generation), task, string(start.StepWaitFrom), start.StartReport, start.StartReason, start.StartTask, start.StartMovedBack,
		readmissionColumn(start.Readmission), start.StartPull.Known, start.StartPull.Repo, start.StartPull.Number, start.StartFirst,
		string(TaskRunning), string(StepWaitJoin), string(StepWaitAgent), string(StepWaitAttestation), start.AgentWaitEffect, start.StartFresh)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running with a step that waits for its join or its agent", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) KeepStartAtNoAct(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, reason string, r *Readmission) error {
	describe := fmt.Sprintf("keep the next start of task %s of %s at generation %d at no act", task, issue, generation)
	tag, err := tx.Exec(ctx, `update plan_tasks set start_reason = $4, start_readmission = $5
		where issue = $1 and generation = $2 and task = $3 and state = 'waiting' and running_kind = ''`,
		issue, int64(generation), task, reason, readmissionColumn(r))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that waits at no act", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) ReportJoinedStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error {
	describe := fmt.Sprintf("take the report of step %d of task %s of %s at generation %d", place, task, issue, generation)
	if place < 1 || returnTo < 0 {
		return fmt.Errorf("%s: step %d returning to %d names no step of a task", describe, place, returnTo)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set
		join_reported = case when $4 = any(join_reported) then join_reported else array_append(join_reported, $4) end,
		join_return_to = case when $5 > 0 and (join_return_to = 0 or $5 < join_return_to) then $5 else join_return_to end
		where issue = $1 and generation = $2 and task = $3 and state = 'running'`, issue, int64(generation), task, place, returnTo)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) RetractJoinedReport(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, place, returnTo int) error {
	describe := fmt.Sprintf("take back the report of step %d of task %s of %s at generation %d", place, task, issue, generation)
	if place < 1 || returnTo < 0 {
		return fmt.Errorf("%s: step %d returning to %d names no step of a task", describe, place, returnTo)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set
		join_reported = array_remove(join_reported, $4), join_return_to = $5
		where issue = $1 and generation = $2 and task = $3 and state = 'running'`, issue, int64(generation), task, place, returnTo)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	noteRecordWrite(ctx)
	return nil
}
