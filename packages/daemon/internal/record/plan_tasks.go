package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// AssignTaskBranch gives task of the plan of issue at generation its GitHub branch and answers it:
// the branch its row holds already, else the first name the generation has not given, in this
// order: the issue's own branch (claim.IssueBranch), then each give of the task's slug
// (claim.TaskBranchOfGive over plan.TaskSlug), legion/<issue>.<slug> first. GitHub keeps a branch
// and its commits after the task that held it was stopped and a later version removed it, so a
// name is given where the generation gave it (plan_branches, which neither DeleteTasks nor
// DeletePlan deletes) and where another task of the generation holds it (BranchOf): a task that a
// release before this one started works on the issue's own branch with no branch on its row, so
// the issue's branch counts as given while such a task stands. So two tasks never share one name,
// a task that starts after the first task to start was removed does not take the issue's branch,
// and a removed id that comes back takes a later give of its slug.
//
// One case is different, so that a plan of one task goes on on the issue's branch: where the plan
// holds this task alone and the generation gave each name it gave to the one task of a plan of one
// (plan_branches.one_task), the names the generation gave are not counted, and the task takes the
// issue's branch again. That is the one task a later version of a plan of one task gives in place
// of its stopped task, which goes on on the issue's branch and its pull request, as the task before
// it did. Once the generation gave a name to a task of a plan of several, no name is given twice in
// it, whatever its plan holds later.
//
// The name is written on the task's row and among the names the generation gave, with whether the
// plan held the task alone. The generation's task rows are locked first, so two transactions that
// start two tasks of the issue at one time give their names one after the other. A task the plan
// does not hold is refused, naming it.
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
	names, err := tx.Query(ctx, `select branch, one_task from plan_branches where issue = $1 and generation = $2`, task.issue, int64(task.generation))
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	type nameRow struct {
		branch  string
		oneTask bool
	}
	gave, err := pgx.CollectRows(names, func(row pgx.CollectableRow) (nameRow, error) {
		var r nameRow
		return r, row.Scan(&r.branch, &r.oneTask)
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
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
	// The one name the generation can give again is the issue's branch, to the task a plan of one
	// holds alone, so that name keeps its first row.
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

// GaveBranchesToOneTask says whether each branch name the generation of issue gave went to the task
// a plan of one held alone (plan_branches.one_task), true where it gave none: the rule by which
// AssignTaskBranch counts no name the generation gave, and gives the issue's own branch again, to
// the task a plan holds alone. A version that replaces the one task of a plan of one reads it
// before the task it gives starts (the workflow's closeRemovedPullRequests), to know that task
// goes on on the issue's branch and its pull request.
func (s *Postgres) GaveBranchesToOneTask(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (bool, error) {
	var alone bool
	if err := tx.QueryRow(ctx, `select not exists (select 1 from plan_branches where issue = $1 and generation = $2 and not one_task)`,
		issue, int64(generation)).Scan(&alone); err != nil {
		return false, fmt.Errorf("read whether each branch %s gave at generation %d went to the one task of a plan of one: %w", issue, generation, err)
	}
	return alone, nil
}

// SetJoinResult writes what the end of a join of task of the plan of issue at generation found, in
// place of what the row held, in one write: needs, the needs whose merge into the branch the join
// of its needs is made on GitHub refused as a conflict (the task's branch, or its join branch where
// it has several needs), and unmerged, whether GitHub refused as a conflict the merge of the task's
// join branch into the task's own branch. Only the task's own work on its branch makes that second
// conflict, which a start again of the task meets, and its first step merges the join branch there
// by hand. Each end of a join (the workflow's taskJoined) writes both, so the newest join is the one
// its first step repairs. A task the plan does not hold is refused, naming it.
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

// HoldTask writes task of the plan of issue at generation held for reason, at the place it stands:
// "" for the failed claim of the agent at its running step, HoldEscalated where its owner escalated
// that hold, and HoldForChildren where the task waits before its retro for the issues beneath its
// issue. A held task takes the new reason, as the failed claim its owner escalates does, and keeps
// whether its hold's origin is unknown (PlanTask.HoldOriginUnknown): a new reason is no new hold. A
// running task holds no unknown origin, so the hold of one is from its place. The table refuses a
// hold for children of a task whose hold's origin is unknown (plan_tasks_hold_origin_unknown_check):
// that hold stands at the place of the task's retro or merge, never at no act. The reason of a
// stop is StopTask's, and any other reason, a task that is not running or held, and a task the plan
// does not hold are refused, naming it.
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

// ReleaseTask writes the held task of the plan of issue at generation free of its hold, with no hold
// reason and no unknown origin of its hold (PlanTask.HoldOriginUnknown), at the place it stands: the
// end of its hold, which moves it nowhere. A task held at an act runs again there. A task held at no
// act, whose first act never went out, waits there for that act again (TaskWaiting), as a task never
// held does, and its first step starts as every first step does (workflow's StartFirstPhase,
// startReady): no act is no place a task runs at (StoredPlan.Running). A release recovers no origin
// of a hold whose origin is unknown; it ends that hold. A task that is not held, and a task the plan
// does not hold, are refused, naming it.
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

// WaitForJoin writes that the step at the place of the running task of the plan of issue at
// generation waits for the join of its task's needs (StepWaitJoin), since at, and answers the
// attempt of that join: the task's last attempt and one more, written in the same statement, so
// each write of the wait names a join of its own. The task_branch row that makes the join carries
// the attempt and the end of the join names it again (record.TaskBranch, intake.TaskJoined), so
// the row and the end of a join that a stop and a later start of the task replaced are told from
// the ones of the join that follows. Every move and every stop of the task ends the wait and keeps
// the attempt (MoveTask, StopTask); SetStepWait with StepWaitNone ends it where the join ends. A
// task that is not running and a task the plan does not hold are refused, naming it.
func (s *Postgres) WaitForJoin(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, at time.Time) (int, error) {
	describe := fmt.Sprintf("write that the step of task %s of %s at generation %d waits for its join", task, issue, generation)
	var attempt int
	err := tx.QueryRow(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5, join_attempt = join_attempt + 1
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

// SetStepWait writes what the step at the place of the running task of the plan of issue at
// generation waits for, since at: StepWaitAgent, StepWaitAttestation or StepWaitAuthor with the
// moment its wait began, and StepWaitNone with a nil at, which ends a wait, the wait for a join
// (WaitForJoin) among them. A step that waits is one whose start was not delivered, which only a
// running task's place holds, and a later wait takes its own moment. A wait with no moment, no
// wait with one, a wait of no kind (the wait for a join is WaitForJoin's, which counts its
// attempt), a task that is not running and a task the plan does not hold are refused, naming it.
func (s *Postgres) SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait StepWait, at *time.Time) error {
	describe := fmt.Sprintf("write what the step of task %s of %s at generation %d waits for, %q", task, issue, generation, wait)
	switch {
	case wait != StepWaitNone && wait != StepWaitAgent && wait != StepWaitAttestation && wait != StepWaitAuthor:
		return fmt.Errorf("%s: a step waits for no such thing", describe)
	case (wait == StepWaitNone) != (at == nil):
		return fmt.Errorf("%s: a wait names the moment it began, and no wait names one", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5
		where issue = $1 and generation = $2 and task = $3 and state = 'running'`, issue, int64(generation), task, string(wait), at)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// AuthorDecision is the decision of the root's fresh-attester rule (R24) for one new start of a
// testing or review step. The task's column (PlanTask.AuthorDecision, plan_tasks.author_decision)
// hands the read's decision to StartRun, which keeps it on the run (Run.Author,
// step_starts.author_decision). A restart or owed entry inserts no run and keeps that decision;
// a new start decides again. CarryPlan does not copy the hand-off to the next generation.
// Position is the step's place in its task and Candidate the claim judged. The fence
// (AuthorshipFence) binds the read to its store facts; DefaultCommit is the default-branch commit
// the comparisons used (empty where none were read). Verdict is AuthorshipNotAuthor,
// AuthorshipAuthor or AuthorshipUndecidable, with its reason and the moment it was decided.
type AuthorDecision struct {
	Position int `json:"position"`
	// Starts is the place's highest allocated start count before this new start, across every
	// generation (0 before its first run). StartRun allocates Starts+1 for the run's StepRef.
	Starts        int64             `json:"starts"`
	Candidate     claim.Token       `json:"candidate"`
	Fence         string            `json:"fence"`
	DefaultCommit string            `json:"defaultCommit,omitempty"`
	Verdict       AuthorshipVerdict `json:"verdict"`
	Reason        string            `json:"reason"`
	DecidedAt     time.Time         `json:"decidedAt"`
}

// authorDecisionFrom decodes a task's hand-off or a run's kept authorship decision,
// answering nil for SQL null.
func authorDecisionFrom(raw []byte) (*AuthorDecision, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var decision AuthorDecision
	if err := json.Unmarshal(raw, &decision); err != nil {
		return nil, fmt.Errorf("decode an authorship decision %s: %w", raw, err)
	}
	return &decision, nil
}

// authorDecisionRefusal is the one rule of a recorded decision, for a task's hand-off
// (SetAuthorDecision) and a new run's decision (StartRun): a decided verdict, since
// AuthorshipReadNeeded asks for reads and decides nothing, a position from 1, the candidate
// claim and the fence. It answers nil for no decision.
func authorDecisionRefusal(decision *AuthorDecision) error {
	if decision == nil {
		return nil
	}
	switch decision.Verdict {
	case AuthorshipNotAuthor, AuthorshipAuthor, AuthorshipUndecidable:
	default:
		return fmt.Errorf("an authorship decision holds no decided verdict %q", decision.Verdict)
	}
	if decision.Position < 1 || decision.Candidate == "" || decision.Fence == "" {
		return errors.New("an authorship decision names its step's position, the candidate claim and the fence")
	}
	return nil
}

// SetAuthorDecision writes the read's hand-off to the next start of task of the plan of issue at
// generation (PlanTask.AuthorDecision, plan_tasks.author_decision), or clears it where decision
// is nil. It changes no wait, start or run decision. The reader compares its fence with the
// store's (AuthorshipFence) before using it. A decision names its step's position, the candidate
// claim and the fence, and a decided verdict (AuthorshipNotAuthor, AuthorshipAuthor or
// AuthorshipUndecidable): AuthorshipReadNeeded asks for reads and decides nothing, so it is
// refused, and so is a task the plan does not hold, naming it.
func (s *Postgres) SetAuthorDecision(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, decision *AuthorDecision) error {
	describe := fmt.Sprintf("write the authorship decision of task %s of %s at generation %d", task, issue, generation)
	if err := authorDecisionRefusal(decision); err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	var encoded []byte
	if decision != nil {
		var err error
		encoded, err = json.Marshal(decision)
		if err != nil {
			return fmt.Errorf("%s: %w", describe, err)
		}
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set author_decision = $4 where issue = $1 and generation = $2 and task = $3`,
		issue, int64(generation), task, encoded)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// KeepWaitedStart writes start as what the start of the step at the place of the running task of
// the plan of issue at generation kept for after the wait of that step for its join, its agent,
// its inputs' attestation or its authorship read (PlanTask.WaitedStart), in place of what the row
// kept: the workflow's Engine.start writes it in the transaction that finds the step waiting, after
// its wait (WaitForJoin, SetStepWait), so the start after the wait raises the entry and tells the
// task that start would have. Every move and every stop of the task clears it (MoveTask, StopTask),
// and a carry that carries its run copies it (CarryPlan). A task that is not running, whose step
// waits for none of those, or that the plan does not hold is refused, naming it.
func (s *Postgres) KeepWaitedStart(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, start WaitedStart) error {
	describe := fmt.Sprintf("keep the start of the step of task %s of %s at generation %d for after its wait", task, issue, generation)
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait_from = $4, start_report = $5, start_reason = $6, start_task = $7, start_moved_back = $8,
		start_readmission = $9
		where issue = $1 and generation = $2 and task = $3 and state = $10 and step_wait in ($11, $12, $13, $14)`,
		issue, int64(generation), task, string(start.StepWaitFrom), start.StartReport, start.StartReason, start.StartTask, start.StartMovedBack,
		readmissionColumn(start.Readmission), string(TaskRunning), string(StepWaitJoin), string(StepWaitAgent), string(StepWaitAttestation), string(StepWaitAuthor))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running with a step that waits for its join, its agent, its inputs' attestation or its authorship read", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// SetStartReadmission writes r as the person's re-admission the next start of task of the plan of
// issue at generation names (PlanTask.WaitedStart.Readmission), where the task waits at no act for
// that start: a person's todo on a held root that leaves a stopped task waiting for its first step,
// or for the tasks it needs, writes it (workflow's waitAtNoAct), so the start of that step, which
// admission or a need's completion makes on a later fact (workflow's startReady), names it too.
// The task's arrival at that step clears it (MoveTask), and a nil r
// writes none. A task that is not waiting at no act, or that the plan does not hold, is refused,
// naming it.
func (s *Postgres) SetStartReadmission(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, r *Readmission) error {
	describe := fmt.Sprintf("keep the re-admission of the next start of task %s of %s at generation %d", task, issue, generation)
	tag, err := tx.Exec(ctx, `update plan_tasks set start_readmission = $4
		where issue = $1 and generation = $2 and task = $3 and state = 'waiting' and running_kind = ''`,
		issue, int64(generation), task, readmissionColumn(r))
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that waits at no act", describe)
	}
	noteRecordWrite(ctx)
	return nil
}
