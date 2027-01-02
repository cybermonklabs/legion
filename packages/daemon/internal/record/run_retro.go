package record

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type RetroOutcome string

const (
	RetroOutcomePassed  RetroOutcome = "passed"
	RetroOutcomeStopped RetroOutcome = "stopped"
)

type RetroEndCause string

const (
	RetroEndReport     RetroEndCause = "report"
	RetroEndAgentGone  RetroEndCause = "agent_gone"
	RetroEndTodo       RetroEndCause = "todo"
	RetroEndReturn     RetroEndCause = "return"
	RetroEndRestart    RetroEndCause = "restart"
	RetroEndMergeMoved RetroEndCause = "merge_moved"
	RetroEndNextChange RetroEndCause = "next_change"
)

type TaskRetroKey struct {
	Issue      string
	Generation uint64
	Task       string
}

type RunRetro struct {
	Issue            string
	Generation       uint64
	Task             string
	Legacy           bool
	Tree             string
	StartedAt        time.Time
	RetroStartedAt   *time.Time
	OpenedAt         *time.Time
	Agent            claim.Token
	Entry            int64
	EndedAt          *time.Time
	Outcome          RetroOutcome
	EndedBy          RetroEndCause
	RetroBesideMerge bool
	TaskAttestations bool
}

func (r RunRetro) Key() TaskRetroKey {
	return TaskRetroKey{Issue: r.Issue, Generation: r.Generation, Task: r.Task}
}

func (r RunRetro) RetroHad() bool { return r.RetroStartedAt != nil }

func (r RunRetro) AfterClose() bool { return r.OpenedAt != nil }

func (r RunRetro) Open() bool { return r.OpenedAt != nil && r.EndedAt == nil }

func (r RunRetro) EndedHow() string {
	switch r.EndedBy {
	case RetroEndAgentGone:
		return "when its agent's claim failed, with no report"
	case RetroEndTodo:
		return "when the issue was set back to todo"
	case RetroEndReturn:
		return "when the merger sent the work back"
	case RetroEndRestart:
		return "when its task, stopped at its merge, started again"
	case RetroEndMergeMoved:
		return "when a later version of the plan moved the merge away from its task"
	case RetroEndNextChange:
		return "when a next change of the issue started"
	}
	return "by its report"
}

func RetroTaskOf(ctx context.Context, tx pgx.Tx, issue string, run uint64) (string, error) {
	var task string
	err := tx.QueryRow(ctx, `select min(task) from step_starts where issue = $1 and generation = $2 and kind = $3
		having count(distinct task) = 1`, issue, int64(run), PlaceRetro).Scan(&task)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", fmt.Errorf("read the task of the retro of %s run %d: %w", issue, run, err)
	}
	return task, nil
}

const runRetroColumns = `issue, generation, tree, started_at, retro_started_at, opened_at, agent, entry,
	ended_at, outcome, ended_by, retro_beside_merge, task_attestations`

const taskRetroRead = `select l.issue, l.generation, l.tree, l.started_at, l.retro_started_at, l.opened_at, l.agent, l.entry,
	l.ended_at, l.outcome, l.ended_by, coalesce(r.retro_beside_merge, not l.legacy), coalesce(r.task_attestations, false), l.task, l.legacy
	from retro_lifecycles l left join run_retros r using (issue, generation)`

const runRetroWithLifecycle = `select r.issue, r.generation, r.tree, r.started_at, coalesce(l.retro_started_at, r.retro_started_at),
	l.opened_at, coalesce(l.agent, ''), coalesce(l.entry, 0), l.ended_at, coalesce(l.outcome, ''),
	coalesce(l.ended_by, ''), r.retro_beside_merge, r.task_attestations, coalesce(l.task, ''), coalesce(l.legacy, false)
	from run_retros r left join lateral (
		select * from retro_lifecycles l where l.issue = r.issue and l.generation = r.generation
		order by opened_at desc, task limit 1
	) l on true`

func (s *Postgres) MarkRunStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string, at time.Time, besideMerge bool) error {
	const conflict = `
		on conflict (issue, generation) do update set tree = excluded.tree,
		started_at = least(run_retros.started_at, excluded.started_at)
		where run_retros.tree is distinct from excluded.tree or excluded.started_at < run_retros.started_at`
	query := `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge) values ($1, $2, $3, $4, $5)` + conflict
	if !besideMerge {
		query = `insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
		values ($1, $2, $3, $4, $5, false)` + conflict
	} else {
		carried := `with carried as (select bool_or(carried_task_attestations) as attests from issue_plans
			where issue = $1 and generation = $2)
		insert into run_retros (issue, generation, tree, started_at, retro_beside_merge, task_attestations)
		select $1::text, $2::bigint, $3::text, $4::timestamptz, $5::boolean, carried.attests from carried where carried.attests is not null` + conflict
		if _, err := tx.Exec(ctx, carried, issue, int64(generation), tree, at, besideMerge); err != nil {
			return fmt.Errorf("mark run %d of %s started with its carried rules: %w", generation, issue, err)
		}
	}
	if _, err := tx.Exec(ctx, query, issue, int64(generation), tree, at, besideMerge); err != nil {
		return fmt.Errorf("mark run %d of %s started: %w", generation, issue, err)
	}
	return nil
}

func (s *Postgres) CarryRunRules(ctx context.Context, tx pgx.Tx, issue string, from, to uint64) error {
	if _, err := tx.Exec(ctx, `update issue_plans set carried_task_attestations = coalesce(
		(select task_attestations from run_retros where issue = $1 and generation = $2), false)
		where issue = $1 and generation = $3`, issue, int64(from), int64(to)); err != nil {
		return fmt.Errorf("carry the rules of run %d of %s to its plan at generation %d: %w", from, issue, to, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) MarkRetroStarted(ctx context.Context, tx pgx.Tx, issue string, generation uint64, at time.Time) error {
	tag, err := tx.Exec(ctx, `update run_retros set retro_started_at = coalesce(retro_started_at, $3)
		where issue = $1 and generation = $2`,
		issue, int64(generation), at)
	if err != nil {
		return fmt.Errorf("mark the retro of run %d of %s started: %w", generation, issue, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("mark the retro of run %d of %s started: the record holds no row of that run", generation, issue)
	}
	return nil
}

func (s *Postgres) OpenRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64, tree string,
	openedAt time.Time, agent claim.Token, entry int64) error {
	tag, err := tx.Exec(ctx, `update run_retros set tree = $3, opened_at = $4, agent = $5, entry = $6
		where issue = $1 and generation = $2 and opened_at is null`,
		issue, int64(generation), tree, openedAt, string(agent), entry)
	if err != nil {
		return fmt.Errorf("open the retro of no phase of %s run %d: %w", issue, generation, err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("open the retro of no phase of %s run %d: the record holds no row of that run, or its retro of no phase was opened already", issue, generation)
	}
	return nil
}

func (s *Postgres) OpenTaskRetro(ctx context.Context, tx pgx.Tx, key TaskRetroKey, tree string, startedAt, openedAt time.Time, agent claim.Token, entry int64) error {
	_, err := tx.Exec(ctx, `insert into task_retros (issue, generation, task, tree, retro_started_at, opened_at, agent, entry)
		values ($1, $2, $3, $4, $5, $6, $7, $8)`,
		key.Issue, int64(key.Generation), key.Task, tree, startedAt, openedAt, string(agent), entry)
	if err != nil {
		return fmt.Errorf("open the retro of task %s of %s run %d: %w", key.Task, key.Issue, key.Generation, err)
	}
	return nil
}

func (s *Postgres) DropTaskRetroQueued(ctx context.Context, tx pgx.Tx, key TaskRetroKey) error {
	if _, err := tx.Exec(ctx, `delete from outbox where issue = $1
		and kind = 'supervise' and payload->>'op' = 'start' and payload->>'retroRun' = $2
		and coalesce(payload->>'planTask', '') = $3`,
		key.Issue, fmt.Sprintf("%d", key.Generation), key.Task); err != nil {
		return fmt.Errorf("drop queued retro rows of task %s of %s run %d: %w", key.Task, key.Issue, key.Generation, err)
	}
	return nil
}

func RetroTaskHolds(issue Issue, run uint64) bool {
	return !InWorkflow(issue) || StandsIn(issue, phase.Merging, phase.Verifying) && issue.Generation == run
}

func TaskRetroHolds(issue Issue, stored *StoredPlan, retro RunRetro) bool {
	if !InWorkflow(issue) {
		return true
	}
	if issue.Generation != retro.Generation {
		return false
	}
	if stored == nil || retro.Task == "" {
		return RetroTaskHolds(issue, retro.Generation)
	}
	task, ok := stored.TaskOf(retro.Task)
	return ok && task.Place.Kind == PlaceMerge && (task.State.RunningOrHeld() || task.State == TaskDone || task.State == TaskStopped)
}

func RetroName(issue Issue, run uint64) string {
	switch {
	case issue.Generation != run:
		return "retro of no phase"
	case InWorkflow(issue):
		return "retro beside the merge"
	}
	return "retro after the close"
}

func (s *Postgres) EndRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string, generation uint64,
	endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (RunRetro, bool, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `update run_retros set ended_at = $3, outcome = $4, ended_by = $5
		where issue = $1 and generation = $2 and opened_at is not null and ended_at is null returning `+runRetroColumns+`, '', true`,
		issue, int64(generation), endedAt, string(outcome), string(cause)))
	if errors.Is(err, pgx.ErrNoRows) {
		return RunRetro{}, false, nil
	}
	if err != nil {
		return RunRetro{}, false, fmt.Errorf("end the retro of no phase of %s run %d: %w", issue, generation, err)
	}
	return row, true, nil
}

func (s *Postgres) EndTaskRetro(ctx context.Context, tx pgx.Tx, key TaskRetroKey,
	endedAt time.Time, outcome RetroOutcome, cause RetroEndCause) (RunRetro, bool, error) {
	row, err := scanRunRetro(tx.QueryRow(ctx, `with ended as (
		update task_retros set ended_at = $4, outcome = $5, ended_by = $6
		where issue = $1 and generation = $2 and task = $3 and ended_at is null returning *
	)
	select e.issue, e.generation, e.tree, r.started_at, e.retro_started_at, e.opened_at, e.agent, e.entry,
		e.ended_at, e.outcome, e.ended_by, coalesce(r.retro_beside_merge, true), coalesce(r.task_attestations, false), e.task, false
	from ended e left join run_retros r using (issue, generation)`,
		key.Issue, int64(key.Generation), key.Task, endedAt, string(outcome), string(cause)))
	if errors.Is(err, pgx.ErrNoRows) {
		return RunRetro{}, false, nil
	}
	if err != nil {
		return RunRetro{}, false, fmt.Errorf("end the retro of task %s of %s run %d: %w", key.Task, key.Issue, key.Generation, err)
	}
	return row, true, nil
}

func (s *Postgres) RetroOfTask(ctx context.Context, tx pgx.Tx, key TaskRetroKey) (*RunRetro, error) {
	return oneRunRetro(tx.QueryRow(ctx, taskRetroRead+` where l.issue = $1 and l.generation = $2 and l.task = $3`,
		key.Issue, int64(key.Generation), key.Task), fmt.Sprintf("read the retro of task %s of %s run %d", key.Task, key.Issue, key.Generation))
}

func (s *Postgres) RetroOfAgent(ctx context.Context, tx pgx.Tx, issue string, generation uint64, agent claim.Token) (*RunRetro, error) {
	rows, err := queryRunRetros(ctx, tx, fmt.Sprintf("read the retro served by %s of %s run %d", agent, issue, generation),
		taskRetroRead+` where l.issue = $1 and l.generation = $2 and l.agent = $3 limit 2`,
		issue, int64(generation), string(agent))
	if err != nil || len(rows) != 1 {
		return nil, err
	}
	return &rows[0], nil
}

func (s *Postgres) RetrosOfRun(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the retros of %s run %d", issue, generation),
		taskRetroRead+` where l.issue = $1 and l.generation = $2 order by l.task`, issue, int64(generation))
}

func (s *Postgres) RunRetro(ctx context.Context, tx pgx.Tx, issue string, generation uint64) (*RunRetro, error) {
	return oneRunRetro(tx.QueryRow(ctx, runRetroWithLifecycle+` where r.issue = $1 and r.generation = $2`, issue, int64(generation)),
		fmt.Sprintf("read run %d of %s", generation, issue))
}

func oneRunRetro(src pgx.Row, describe string) (*RunRetro, error) {
	row, err := scanRunRetro(src)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return &row, nil
}

func (s *Postgres) NewestRunRetro(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error) {
	return oneRunRetro(tx.QueryRow(ctx, runRetroWithLifecycle+` where r.issue = $1 order by r.generation desc limit 1`, issue),
		fmt.Sprintf("read the newest run of %s", issue))
}

// RunBeganAfter reports whether a new run of the issue began after at, where newest is what NewestRunRetro reads for
// the issue. A new run began where the issue is at a later run than newest, where newest has a date after at, or where
// a new run started its first step after at. An earlier date does not say that the run began before at, since a run is
// dated back to a merge that the record learned of late. A run that CarryRunRetro carried is no new run. It is always in
// a tree of the issue's own, and PutHandedOverRoot marks it. An issue keeps its newest mark alone, so each run in a tree
// of its own up to that mark counts as carried. A start with no date counts as one from before at.
func (s *Postgres) RunBeganAfter(ctx context.Context, tx pgx.Tx, issue Issue, newest *RunRetro, at time.Time) (bool, error) {
	if newest != nil && (newest.Generation < issue.Generation || newest.StartedAt.After(at)) {
		return true, nil
	}
	var began bool
	if err := tx.QueryRow(ctx, `select exists (select 1 from run_retros run
		where run.issue = $1
		and exists (select 1 from run_retros earlier where earlier.issue = run.issue and earlier.generation < run.generation)
		and not (run.tree = run.issue and exists (select 1 from handed_over_roots carried where carried.issue = run.issue and carried.generation >= run.generation))
		and (select min(coalesce(started_at, '-infinity')) from retained_runs where issue = run.issue and generation = run.generation) > $2)`,
		issue.Key, at).Scan(&began); err != nil {
		return false, fmt.Errorf("read whether a new run of %s began after %s: %w", issue.Key, at.UTC().Format(time.RFC3339), err)
	}
	return began, nil
}

func (s *Postgres) NewestRetroAfterClose(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error) {
	return oneRunRetro(tx.QueryRow(ctx, taskRetroRead+`
		where l.issue = $1 order by l.generation desc, l.opened_at desc, l.task limit 1`, issue),
		fmt.Sprintf("read the newest retro after a close of %s", issue))
}

func (s *Postgres) OpenRetroOfIssue(ctx context.Context, tx pgx.Tx, issue string) (*RunRetro, error) {
	return oneRunRetro(tx.QueryRow(ctx, taskRetroRead+`
		where l.issue = $1 and l.ended_at is null order by l.generation desc, l.opened_at desc, l.task limit 1`, issue),
		fmt.Sprintf("read the open retro after a close of %s", issue))
}

func (s *Postgres) OpenRetrosOfIssue(ctx context.Context, tx pgx.Tx, issue string) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the open retros of %s", issue),
		taskRetroRead+` where l.issue = $1 and l.ended_at is null order by l.generation, l.task`, issue)
}

// FailedRetroAgent is the agent of an open retro whose claim is stored failed, as an exhausted claim is stored too.
type FailedRetroAgent struct {
	Issue string
	Agent claim.Token
	Role  claim.Role
}

// FailedRetroAgents reads the agents of the project's open retros whose claims are stored failed.
func (s *Postgres) FailedRetroAgents(ctx context.Context, tx pgx.Tx, project string) ([]FailedRetroAgent, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `select distinct l.issue, l.agent, c.role from retro_lifecycles l join claims c on c.token = l.agent
		where c.project = $1 and l.opened_at is not null and l.ended_at is null and c.state = $2 order by l.issue, l.agent`,
		project, string(supervise.StateFailed))
	if err != nil {
		return nil, fmt.Errorf("read the failed agents of the open retros of project %s: %w", project, err)
	}
	defer rows.Close()
	var agents []FailedRetroAgent
	for rows.Next() {
		var agent FailedRetroAgent
		if err := rows.Scan(&agent.Issue, &agent.Agent, &agent.Role); err != nil {
			return nil, fmt.Errorf("read the failed agents of the open retros of project %s: %w", project, err)
		}
		agents = append(agents, agent)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the failed agents of the open retros of project %s: %w", project, err)
	}
	return agents, nil
}

func (s *Postgres) OpenRetrosOfTree(ctx context.Context, tx pgx.Tx, tree string) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the open retros after a close of tree %s", tree),
		taskRetroRead+` where l.tree = $1 and l.ended_at is null
		order by issue, generation, l.task`, tree)
}

// NativeClosedRetro identifies Dispatch's current generated assignment for a verified close.
// Its launches can end before the close is applied or start after it.
type NativeClosedRetro struct {
	Task, Attempt, Team string
}

func KeepNativeRetrosAtClose(ctx context.Context, tx pgx.Tx, root Issue, architect claim.Token, session string, retros []NativeClosedRetro) error {
	for _, retro := range retros {
		if _, err := tx.Exec(ctx, `insert into native_retros_at_close (issue, closed_at, task_key, attempt, team_run, architect, session)
			values ($1, $2, $3, $4::uuid, $5::uuid, $6, $7) on conflict do nothing`,
			root.Key, root.ClosedOnChecksAt, retro.Task, retro.Attempt, retro.Team, architect, session); err != nil {
			return fmt.Errorf("retain the retrospective %s at the verified close of %s: %w", retro.Task, root.Key, err)
		}
	}
	return nil
}

func TreeTakesLegacyRetroWake(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var takes bool
	if err := tx.QueryRow(ctx, `select `+pods.LegacyRetroWakeHoldsSQL("$1", "$2::timestamptz"), tree, now).Scan(&takes); err != nil {
		return false, fmt.Errorf("read whether the root architect of tree %s takes a retained legacy retro's wake: %w", tree, err)
	}
	return takes, nil
}

func NativeRetroWakeStatus(ctx context.Context, tx pgx.Tx, tree string, now, closedAt time.Time, binding, publisher string, publication bool) (launch string, pending bool, err error) {
	err = tx.QueryRow(ctx, `select binding_id::text, not wakes from (
		select binding_id, pending, active or coalesce((ended is not null or $6)
			and expires > $2::timestamptz, false) as wakes
		from (`+pods.NativeRetroLaunchesSQL("$1")+`) launches
		where closed and closed_at = $3 and latest
		  and ($4 = '' or binding_id::text = $4)
		  and ($5 = '' or session = $5 and not exists (select 1 from task_agent_launches previous
		      where previous.issue = $1 and previous.session = $5 and previous.binding_id <> launches.binding_id))
		) current_launch where wakes or pending order by wakes desc, binding_id limit 1`,
		tree, now, closedAt, binding, publisher, publication).Scan(&launch, &pending)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("read whether the root architect of tree %s takes a generated retro's wake: %w", tree, err)
	}
	return launch, pending, nil
}

func (s *Postgres) TreeTakesRetroWake(ctx context.Context, tx pgx.Tx, tree string, now time.Time) (bool, error) {
	var takes bool
	if err := tx.QueryRow(ctx, `select `+pods.RetroWakeHoldsSQL("$1", "$2::timestamptz"), tree, now).Scan(&takes); err != nil {
		return false, fmt.Errorf("read whether the root architect of tree %s takes a retro's wake: %w", tree, err)
	}
	return takes, nil
}

func (s *Postgres) RetrosOfTreeEndedSince(ctx context.Context, tx pgx.Tx, tree string, since time.Time) ([]RunRetro, error) {
	return queryRunRetros(ctx, tx, fmt.Sprintf("read the retros after a close of tree %s ended since %s", tree, since.UTC().Format(time.RFC3339)),
		taskRetroRead+` where l.tree = $1 and l.ended_at >= $2
		order by l.ended_at, issue, generation, l.task`, tree, since)
}

func (s *Postgres) CarryRunRetro(ctx context.Context, tx pgx.Tx, issue string, fromGen, toGen uint64, toTree string) error {
	if _, err := tx.Exec(ctx, `insert into run_retros (issue, generation, tree, started_at, retro_started_at, retro_beside_merge, task_attestations)
		select issue, $3, $4, started_at, retro_started_at, retro_beside_merge, task_attestations from run_retros where issue = $1 and generation = $2
		on conflict (issue, generation) do update set tree = excluded.tree,
		started_at = least(run_retros.started_at, excluded.started_at),
		retro_started_at = coalesce(run_retros.retro_started_at, excluded.retro_started_at),
		retro_beside_merge = case when excluded.started_at < run_retros.started_at
			then excluded.retro_beside_merge else run_retros.retro_beside_merge end,
		task_attestations = case when excluded.started_at < run_retros.started_at
			then excluded.task_attestations else run_retros.task_attestations end`,
		issue, int64(fromGen), int64(toGen), toTree); err != nil {
		return fmt.Errorf("carry run %d of %s to run %d in %s: %w", fromGen, issue, toGen, toTree, err)
	}
	return nil
}

func queryRunRetros(ctx context.Context, tx pgx.Tx, describe, query string, args ...any) ([]RunRetro, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	out, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (RunRetro, error) { return scanRunRetro(row) })
	if err != nil {
		return nil, fmt.Errorf("%s: %w", describe, err)
	}
	return out, nil
}

func scanRunRetro(row scanner) (RunRetro, error) {
	var r RunRetro
	var generation int64
	var agent, outcome, endedBy string
	var started *time.Time
	if err := row.Scan(&r.Issue, &generation, &r.Tree, &started, &r.RetroStartedAt, &r.OpenedAt,
		&agent, &r.Entry, &r.EndedAt, &outcome, &endedBy, &r.RetroBesideMerge, &r.TaskAttestations, &r.Task, &r.Legacy); err != nil {
		return RunRetro{}, err
	}
	r.Generation, r.Agent, r.Outcome, r.EndedBy = uint64(generation), claim.Token(agent), RetroOutcome(outcome), RetroEndCause(endedBy)
	if started != nil {
		r.StartedAt = started.UTC()
	}
	inUTC(r.RetroStartedAt)
	inUTC(r.OpenedAt)
	inUTC(r.EndedAt)
	return r, nil
}

func inUTC(at *time.Time) {
	if at != nil {
		*at = at.UTC()
	}
}
