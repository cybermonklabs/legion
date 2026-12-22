package record

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// StartTask writes the start of task at place, the one write of a start (the workflow's start of a
// waiting task and its start again of a stopped one, at its first step, through Engine.moveTask):
// it gives the task its branch (AssignTaskBranch), moves it running to place (MoveTask), and, where
// the task works on a branch of its own or needs other tasks (PlanTask.JoinsNeeds), writes that its
// step waits for the join of its needs since at (WaitForJoin), answering that join's attempt, 0
// where the step waits for none. A task that is not waiting or stopped, and a task one of whose needs
// has not finished its own steps (StoredPlan.UnfinishedNeed), are refused, naming why.
func (s *Postgres) StartTask(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, at time.Time) (int, error) {
	describe := fmt.Sprintf("start task %s of %s at generation %d at %s %d", task.id, task.issue, task.generation, place.Kind, place.Position)
	if task.zero() {
		return 0, fmt.Errorf("%s: %w", describe, errNoTask)
	}
	branches, err := lockTaskBranches(ctx, tx, task)
	if err != nil {
		return 0, fmt.Errorf("%s: lock its plan's tasks: %w", describe, err)
	}
	stored, err := s.Plan(ctx, tx, task.issue, task.generation)
	if err != nil {
		return 0, err
	}
	row, ok := stored.TaskOf(task.id)
	switch {
	case !ok:
		return 0, fmt.Errorf("%s: the plan holds no such task", describe)
	case row.State != TaskWaiting && row.State != TaskStopped:
		return 0, fmt.Errorf("%s: a start moves a waiting or stopped task, and this one is %s (State)", describe, row.State)
	}
	if need := stored.UnfinishedNeed(row); need != "" {
		return 0, fmt.Errorf("%s: its need %s has not finished its own steps (Needs)", describe, need)
	}
	if err := s.move(ctx, tx, task, place, TaskRunning); err != nil {
		return 0, err
	}
	branch, err := assignTaskBranch(ctx, tx, task, branches, describe)
	if err != nil {
		return 0, err
	}
	row.Branch = branch
	if !row.JoinsNeeds(task.issue) {
		return 0, nil
	}
	return s.WaitForJoin(ctx, tx, task.issue, task.generation, task.id, at)
}

// JoinEnd is what the end of a task's join found: the needs whose merge GitHub refused as a
// conflict, whether the join branch merged into the task's own branch, and, in a run that takes task
// attestations, the head the join left and its inputs' passed heads it read (Head "" in a run that
// takes none).
type JoinEnd struct {
	Conflicts []string
	Unmerged  bool
	Head      string
	Inputs    map[string]string
}

// EndJoin writes the end of the join of task of the plan of issue at generation, the one write of
// that end (the workflow's taskJoined): the joined head and its inputs where end names a head
// (SetJoinedHeads), what the join found (SetJoinResult), the end of what the start that waited kept
// (KeepWaitedStart with none), which the start after the join has read before this write, and the
// end of its step's wait for the join (SetStepWait with StepWaitNone).
func (s *Postgres) EndJoin(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, end JoinEnd) error {
	if end.Head != "" {
		if err := s.SetJoinedHeads(ctx, tx, issue, generation, task, end.Head, end.Inputs); err != nil {
			return err
		}
	}
	if err := s.SetJoinResult(ctx, tx, issue, generation, task, end.Conflicts, end.Unmerged); err != nil {
		return err
	}
	if err := s.KeepWaitedStart(ctx, tx, issue, generation, task, WaitedStart{}); err != nil {
		return err
	}
	return s.SetStepWait(ctx, tx, issue, generation, task, StepWaitNone, nil)
}

// PassStep records the joined head of a passing step without changing the inputs its join read.
// recordPass also advances the passed head: the last implementation step's pass, or the final
// pass of a task that does not implement.
func (s *Postgres) PassStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, recordPass bool) error {
	if recordPass && head == "" {
		return fmt.Errorf("record the passed head of task %s of %s: no commit", task, issue)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set joined_head = $4,
		passed_head = case when $5 then $4 else passed_head end
		where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task, head, recordPass)
	if err != nil {
		return fmt.Errorf("record the pass of task %s of %s at generation %d: %w", task, issue, generation, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the pass of task %s of %s at generation %d: the plan holds no such task", task, issue, generation)
	}
	noteRecordWrite(ctx)
	return nil
}

// DoneState is the state a task's move to done leaves it in, the one rule of that move: passed in a
// run that takes task attestations for a task that does not merge, which waits there for the run's
// final attestation, and done otherwise.
func DoneState(attestations, merges bool) TaskState {
	if attestations && !merges {
		return TaskPassed
	}
	return TaskDone
}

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
// Every generation from the issue's newest next change on (issues.newest_next_change, the
// generation that change opened, which the end of the change and a re-admission keep) also counts
// each name a generation before that change gave, save the issue's own branch: that generation's
// work merged, and GitHub keeps each of its branches, the join branches with them, at the head it
// stood at then. So a task of the next change takes a name GitHub does not have, which the task's
// branch row makes at the head of its base, and a task of a re-admission after it takes the name it
// held in the change, as a re-admission gives each task its name again. The issue's own branch is
// given again to the first task to start, as in every generation, and the next change's
// issue_branch row moves it to the head of its base.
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
	tasks, err := lockTaskBranches(ctx, tx, task)
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	return assignTaskBranch(ctx, tx, task, tasks, describe)
}

type taskBranchRow struct {
	task, branch string
	state        TaskState
}

func lockTaskBranches(ctx context.Context, tx pgx.Tx, task TaskID) ([]taskBranchRow, error) {
	rows, err := tx.Query(ctx, `select task, branch, state from plan_tasks where issue = $1 and generation = $2
		order by task for update`, task.issue, int64(task.generation))
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskBranchRow, error) {
		var r taskBranchRow
		return r, row.Scan(&r.task, &r.branch, &r.state)
	})
}

func assignTaskBranch(ctx context.Context, tx pgx.Tx, task TaskID, tasks []taskBranchRow, describe string) (string, error) {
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
// generation waits for, since at: StepWaitAgent with the moment its wait began, and StepWaitNone
// with a nil at, which ends a wait, the wait for a join (WaitForJoin) among them. A step that waits
// is one whose start was not delivered, which only a running task's place holds, and a later wait
// takes its own moment. A passed task waits only for the verifying of another task
// (StepWaitVerifying), and StepWaitNone ends that wait too; a running task waits for that verifying
// in place of its attestation. A held task that waited for a verifying gets its attestation wait
// back from the settle that finds none verifying (the core's releaseVerifying), which its hold keeps
// for its release (HoldTask, ReleaseTask), and is written no other wait. A wait with no moment, no
// wait with one, a wait of no kind (the wait for a join is WaitForJoin's, which counts its attempt),
// another wait of a passed or a held task, a wait of a task of another state and a task the plan
// does not hold are refused, naming it.
func (s *Postgres) SetStepWait(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, wait StepWait, at *time.Time) error {
	describe := fmt.Sprintf("write what the step of task %s of %s at generation %d waits for, %q", task, issue, generation, wait)
	switch {
	case wait != StepWaitNone && wait != StepWaitAgent && wait != StepWaitAttestation && wait != StepWaitVerifying:
		return fmt.Errorf("%s: a step waits for no such thing", describe)
	case (wait == StepWaitNone) != (at == nil):
		return fmt.Errorf("%s: a wait names the moment it began, and no wait names one", describe)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait = $4, step_wait_since = $5,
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

// KeepWaitedStart writes start as what the start of the step at the place of the running task of
// the plan of issue at generation kept for after the wait of that step for its join or its agent
// (PlanTask.WaitedStart), in place of what the row kept: the workflow's Engine.start writes it in
// the transaction that finds the step waiting, after its wait (WaitForJoin, SetStepWait), so the
// start after the wait raises the entry and tells the task that start would have. Every move and
// every stop of the task clears it (MoveTask, StopTask), and so does the end of its join (EndJoin);
// a carry that carries its run copies it (CarryPlan). A task that is not running, whose step waits
// for neither, or that the plan does not hold is refused, naming it.
func (s *Postgres) KeepWaitedStart(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, start WaitedStart) error {
	describe := fmt.Sprintf("keep the start of the step of task %s of %s at generation %d for after its wait", task, issue, generation)
	tag, err := tx.Exec(ctx, `update plan_tasks set step_wait_from = $4, start_report = $5, start_reason = $6, start_task = $7, start_moved_back = $8,
		start_readmission = $9, start_pull_known = $10, start_pull_repo = $11, start_pull_number = $12, start_first = $13, agent_wait_effect = $18
		where issue = $1 and generation = $2 and task = $3 and state = $14 and step_wait in ($15, $16, $17)`,
		issue, int64(generation), task, string(start.StepWaitFrom), start.StartReport, start.StartReason, start.StartTask, start.StartMovedBack,
		readmissionColumn(start.Readmission), start.StartPull.Known, start.StartPull.Repo, start.StartPull.Number, start.StartFirst,
		string(TaskRunning), string(StepWaitJoin), string(StepWaitAgent), string(StepWaitAttestation), start.AgentWaitEffect)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("%s: the plan holds no such task that is running with a step that waits for its join or its agent", describe)
	}
	noteRecordWrite(ctx)
	return nil
}

// KeepStartAtNoAct writes reason and r as what the next start of task of the plan of issue at
// generation names (PlanTask.WaitedStart.StartReason and Readmission), where the task waits at no
// act: a restart waiting for unfinished needs keeps its reason, and a person's todo on a held root
// keeps that re-admission for a stopped task waiting for its first step or its needs (workflow's
// waitAtNoAct). Admission or a need's completion makes that start on a later fact (workflow's
// startReady), which reads both before the task's arrival clears them (MoveTask). It writes both
// whatever they hold, the empty reason and a nil r included; workflow's waitAtNoAct calls it only
// where one of them holds something. A task that is not waiting at no act, or that the plan does
// not hold, is refused, naming it.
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

// ReportJoinedStep writes the report of the step at place, a step of the join at the place of the
// running task of the plan of issue at generation, as taken (PlanTask.JoinReported), so that step
// is no running step any longer, and returnTo, the step a failed report named as the one its task
// returns to (0 for none), as the join's return where it is earlier than the one it kept
// (PlanTask.JoinReturnTo). A place taken twice is kept once. A place below 1, a step to return to
// below 0, and a task that is not running or not in the plan are refused.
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

// RetractJoinedReport takes back the report of the step at place, a step of the join at the place
// of the running task of the plan of issue at generation (PlanTask.JoinReported), so that step runs
// again, and writes returnTo, the step the join returns to (0 for none), in place of the one it
// kept (PlanTask.JoinReturnTo): the caller decides whether the target a report named still holds,
// as the workflow's startJoinedAgain keeps the current-head tester's and drops a stale tester's. A
// place whose report the join has not taken stays untaken. A place below 1, a step to return to
// below 0, and a task that is not running or not in the plan are refused.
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
