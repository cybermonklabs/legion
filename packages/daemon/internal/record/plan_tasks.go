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
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// PullRequestConflict names a proposed task by index. An empty HolderIssue means another project
// owns the row. A nonempty issue without a HolderTask owns it without a plan.
type PullRequestConflict struct {
	TaskIndex   int
	HolderIssue string
	HolderTask  string
}

// PullRequestHolder checks the project's reservations and live owned rows under its fact lock.
// The proposed plan replaces this issue's authored reservations, but not an existing owner
// of the pull request. A link alone does not own it. An uncarried generation-zero plan reserves a
// pull request until its issue finishes. A physical row owned by another project is not a
// reservation: it prevents using the same repository-and-number key without touching that row.
func PullRequestHolder(ctx context.Context, tx pgx.Tx, project, issue string, tasks []PlanTask, renames ghrepo.Renames) (*PullRequestConflict, error) {
	var positions []int32
	var numbers []int64
	var repos, aliases []string
	for index, task := range tasks {
		pull := task.PullRequest
		if pull.IsZero() {
			continue
		}
		repo := pull.Repo.String()
		alias, _ := renames.Partner(repo)
		positions = append(positions, int32(index))
		numbers = append(numbers, pull.Number)
		repos = append(repos, strings.ToLower(repo))
		aliases = append(aliases, strings.ToLower(alias.StringOrEmpty()))
	}
	if len(positions) == 0 {
		return nil, nil
	}

	rows, err := tx.Query(ctx, `
		with wanted as (
			select * from unnest($3::int[], $4::bigint[], $5::text[], $6::text[]) as w(position, number, repo, alias)
		)
		select w.position, t.issue, t.task, '', 0, '', null::json
		from wanted w
		join plan_tasks t on t.work_number = w.number and lower(t.work_repo) in (w.repo, w.alias)
		left join issues i on i.key = t.issue
		where t.issue <> $1 and t.state <> 'left' and i.phase is distinct from 'done'
			and (i.project = $2 or (i.key is null and starts_with(t.issue, $2 || '-')))
			and (
				t.generation = i.generation
				or (t.generation = 0 and not exists (
					select 1
					from issue_plans waiting
					join issue_plans carried on carried.issue = waiting.issue
						and carried.version = waiting.version and carried.artifact_id = waiting.artifact_id
						and carried.generation > 0
					where waiting.issue = t.issue and waiting.generation = 0 and waiting.version = t.plan_version
				))
			)
		union all
		select w.position, pull_requests.issue, '', pull_requests.repo, pull_requests.number, pull_requests.branch, `+pullRequestPlan+`
		from wanted w
		join pull_requests on pull_requests.number = w.number and lower(pull_requests.repo) in (w.repo, w.alias)
		join issues i on i.key = pull_requests.issue
		where i.project = $2 and i.phase <> 'done'
		union all
		select w.position, '', '', '', 0, '', null::json
		from wanted w
		where exists (select 1 from pull_requests p join issues i on i.key = p.issue
			where p.number = w.number and lower(p.repo) in (w.repo, w.alias) and i.project <> $2)
		order by 1, 2, 3`, issue, project, positions, numbers, repos, aliases)
	if err != nil {
		return nil, fmt.Errorf("read pull request holders for %s: %w", issue, err)
	}
	defer rows.Close()
	for rows.Next() {
		var position int
		var holderIssue, holderTask, repo, branch string
		var number int
		var taskPlan []byte
		if err := rows.Scan(&position, &holderIssue, &holderTask, &repo, &number, &branch, &taskPlan); err != nil {
			return nil, fmt.Errorf("read a pull request holder for %s: %w", issue, err)
		}
		if holderIssue == "" {
			return &PullRequestConflict{TaskIndex: position}, nil
		}
		if holderTask == "" {
			owner, stored, err := pullRequestIssuePlan(holderIssue, taskPlan)
			if err != nil {
				return nil, err
			}
			task, held := stored.TaskOfPullRequest(owner, repo, number, branch)
			if !held {
				continue
			}
			holderTask = task
		}
		if holderTask != "" && holderIssue == issue && holderTask == tasks[position].Task {
			continue
		}
		return &PullRequestConflict{TaskIndex: position, HolderIssue: holderIssue, HolderTask: holderTask}, nil
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read pull request holders for %s: %w", issue, err)
	}
	return nil, nil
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
// issue's branch again. It serves a task that started on the issue's branch before tasks held
// branches on their rows, and the one task of a plan of one whose task before it left the plan
// under a release before this one: this release refuses a version that removes a task holding a
// branch (workflow's compareVersion). Once the generation gave a name to a task of a plan of
// several, no name is given twice in it, whatever its plan holds later.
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
	rows, err := tx.Query(ctx, `select task, branch, state, work_number from plan_tasks where issue = $1 and generation = $2
		order by task for update`, task.issue, int64(task.generation))
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	type taskRow struct {
		task, branch string
		state        TaskState
		work         int64
	}
	tasks, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (taskRow, error) {
		var r taskRow
		return r, row.Scan(&r.task, &r.branch, &r.state, &r.work)
	})
	if err != nil {
		return "", fmt.Errorf("%s: %w", describe, err)
	}
	given := map[string]bool{}
	held := false
	for _, r := range tasks {
		switch {
		case r.task == task.id && r.work != 0:
			if r.branch == "" {
				return "", fmt.Errorf("%s: its pull request is not bound", describe)
			}
			return r.branch, nil
		case r.work != 0 && r.branch == "":
			continue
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

// BindTaskPullRequest records the observed branch and head on the task after the caller owns
// the pull request row. The caller holds the project's fact lock throughout.
func BindTaskPullRequest(ctx context.Context, tx pgx.Tx, task PlanTask, branch, head string) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set branch = $4, passed_head = $5
		where issue = $1 and generation = $2 and task = $3 and branch = '' and work_number <> 0`,
		task.Issue, int64(task.Generation), task.Task, branch, head)
	if err != nil {
		return fmt.Errorf("bind the pull request of task %s of %s: %w", task.Task, task.Issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("bind the pull request of task %s of %s: no unbound task", task.Task, task.Issue)
	}
	noteRecordWrite(ctx)
	return nil
}

func ClearTaskBranch(ctx context.Context, tx pgx.Tx, task PlanTask) error {
	_, err := tx.Exec(ctx, `update plan_tasks set branch = '', passed_head = '', joined_head = '', joined_inputs = '{}'
		where issue = $1 and generation = $2 and task = $3`, task.Issue, int64(task.Generation), task.Task)
	if err != nil {
		return fmt.Errorf("clear the branch of task %s of %s: %w", task.Task, task.Issue, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func (p *StoredPlan) NeedsIssueBranch() bool {
	return p == nil || slices.ContainsFunc(p.Tasks, func(t PlanTask) bool { return t.PullRequest.IsZero() })
}

func PullRequestCopyBranch(key, task string) string {
	return claim.TaskBranch(key, plan.TaskSlug(task))
}

func (p *StoredPlan) NamesPullRequest(issue Issue, repo string, number int) bool {
	return p != nil && slices.ContainsFunc(p.Tasks, func(t PlanTask) bool {
		return t.namesPullRequest(issue, repo, number)
	})
}

// An imported task can name its issue repository by a configured rename partner. The
// registration and binding checks validate that identity; the pull request row uses the
// issue's repository spelling, not necessarily the one the architect wrote in the plan.
func (t PlanTask) namesPullRequest(issue Issue, repo string, number int) bool {
	return number > 0 && t.PullRequest.Number == int64(number) &&
		(strings.EqualFold(t.PullRequest.Repo.String(), repo) ||
			(issue.GitHubRepo != "" || issue.Repo != "") && inIssueRepository(issue, repo))
}

func (p *StoredPlan) TaskOfPullRequest(issue Issue, repo string, number int, branch string) (string, bool) {
	if p == nil {
		return "", p.HoldsBranch(issue, repo, branch)
	}
	for _, task := range p.Tasks {
		if task.Branch != "" && task.namesPullRequest(issue, repo, number) {
			return task.Task, true
		}
	}
	id, ok := p.TaskOfBranch(issue, repo, branch)
	if !ok {
		return "", false
	}
	task, _ := p.TaskOf(id)
	if !task.PullRequest.IsZero() {
		return "", false
	}
	return id, true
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
// every stop of the task clears it (MoveTask, StopTask), and a carry that carries its run copies it
// (CarryPlan). A task that is not running, whose step waits for neither, or that the plan does not
// hold is refused, naming it.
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
