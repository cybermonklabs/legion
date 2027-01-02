package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/plan"
	"github.com/cybermonklabs/legion/packages/daemon/internal/pods"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store/storetext"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelock"
)

type StepPlace struct {
	Task  string
	Kind  string
	Place int
}

type TaskID struct {
	issue      string
	generation uint64
	id         string
}

func (t TaskID) Issue() string { return t.issue }

func (t TaskID) Generation() uint64 { return t.generation }

func (t TaskID) String() string { return t.id }

func (t TaskID) zero() bool { return t.issue == "" || t.id == "" }

var errNoTask = errors.New("the task identity names no task: only a read of the store gives one")

type StepRef struct {
	task   TaskID
	kind   string
	place  int
	starts int64
}

func (r StepRef) Issue() string { return r.task.issue }

func (r StepRef) Generation() uint64 { return r.task.generation }

func (r StepRef) Task() TaskID { return r.task }

func (r StepRef) Kind() string { return r.kind }

func (r StepRef) Position() int { return r.place }

func (r StepRef) Starts() int64 { return r.starts }

func (r StepRef) Place() StepPlace { return StepPlace{Task: r.task.id, Kind: r.kind, Place: r.place} }

func (r StepRef) Notice() NoticeStep {
	return r.Place().Notice(r.starts)
}

func (p StepPlace) Notice(starts int64) NoticeStep {
	return NoticeStep{Task: p.Task, Kind: p.Kind, Place: p.Place, Starts: starts}
}

type StepRun string

const (
	RunOpen      StepRun = "open"
	RunEnded     StepRun = "ended"
	RunUncounted StepRun = "uncounted"
)

type RunEntry struct {
	Entry     int64
	Task      string
	Given     string
	GivenPull PullRequestSnapshot `json:"-"`
	From      phase.Phase
	MovedBack bool
}

type RunPullRequest struct {
	Repo   string
	Number int
}

type PullRequestSnapshot struct {
	Known  bool
	Repo   string
	Number int
}

func (r *RunPullRequest) Names(repo string, number int) bool {
	return r != nil && r.Number == number && strings.EqualFold(r.Repo, repo)
}

func RunPullRequestOf(run Run) *StepPullRequest {
	if own := run.PullRequest; own != nil {
		return (*StepPullRequest)(own)
	}
	if given := run.Entry.GivenPull; given.Known && given.Repo != "" && given.Number > 0 {
		return &StepPullRequest{Repo: given.Repo, Number: given.Number}
	}
	return nil
}

func PullRequestOfRunIn(prs []PullRequest, named *RunPullRequest) *PullRequest {
	if named == nil {
		return nil
	}
	for i := range prs {
		if named.Names(prs[i].Repo, prs[i].Number) {
			return &prs[i]
		}
	}
	return nil
}

type Run struct {
	Ref            StepRef
	Claim          claim.Token
	Role           claim.Role
	Entry          RunEntry
	PlanArtifact   string
	PlanVersion    int
	Branch         string
	PullRequest    *RunPullRequest
	StartedAt      time.Time
	Mark           StepRun
	Kept           StepRecord
	StartTotals    *StartTotals
	AwaitStartRead bool
	OwnerTold      OwnerTold
	NoticeEndedAt  time.Time
	StartCommit    string
	EndCommit      string
	Wait           *RunWait
}

func (r Run) ClaimOf(project string) (claim.Token, bool) { return r.projected().ClaimOf(project) }

func RunWorker(project, issue string, role claim.Role, run Run, found bool) (claim.Token, error) {
	if found {
		if token, ours := run.ClaimOf(project); ours {
			return token, nil
		}
	}
	return claim.NewToken(project, issue, role)
}

func RunOfStep(runs []Run, issue string, step RunningStep) (Run, bool) {
	at := step.At
	if at == (TaskPlace{}) {
		at = step.Place
	}
	place := at.StepPlace(step.Task)
	for _, run := range runs {
		if run.Ref.Issue() == issue && run.Ref.Place() == place {
			return run, true
		}
	}
	return Run{}, false
}

func (i Issue) RunWorkerAt(runs []Run, task string, p phase.Phase) claim.Role {
	var named claim.Role
	if p == phase.Admitted {
		named = claim.RoleArchitect
	}
	found := false
	for _, step := range i.Running {
		if step.Phase != p || task != "" && step.Task != task {
			continue
		}
		if _, open := RunOfStep(runs, i.Key, step); open {
			return step.Role
		}
		if !found {
			named, found = step.Role, true
		}
	}
	return named
}

func (i Issue) RunAt(runs []Run, task string, p phase.Phase) (Run, bool) {
	for _, step := range i.Running {
		if step.Phase != p || task != "" && step.Task != task {
			continue
		}
		if run, open := RunOfStep(runs, i.Key, step); open {
			return run, true
		}
	}
	return Run{}, false
}

type RunStart struct {
	Claim     claim.Token
	StartedAt time.Time
	Entry     RunEntry
	Record    func(StepRef) StepRecord

	PullRequestRead bool
	PullRequest     *PullRequest
}

func runRoleSQL(row string) string {
	return row + `.role`
}

const runRole builtSQL = "role"

func stepRoleSQL(key, generation string) string {
	return `coalesce((select ` + runRoleSQL("r") + ` from retained_runs r
		where r.issue = ` + key + ` and r.generation = ` + generation + ` and r.kind = 'step'
		and (case ` + runRoleSQL("r") + string(stepRolePhasesSQL) + `) = 'step'
		and (r.run = 'open' or exists (select 1 from retained_tasks t where t.issue = r.issue and t.generation = r.generation
			and t.task = r.task and t.state = 'stopped' and t.running_kind = 'step' and t.position = r.place))
		order by r.run = 'open' desc, r.task, r.starts desc limit 1), '')`
}

var stepRolePhasesSQL = builtSQL(func() string {
	cases := " when '' then null when '" + string(claim.RoleArchitect) + "' then '" + string(phase.Accepting) + "'"
	for _, role := range plan.BuiltinRolesInOrder() {
		at, _ := pods.RunPhase("step", claim.Role(role.Name))
		cases += " when '" + role.Name + "' then '" + string(at) + "'"
	}
	return cases + " else '" + string(phase.Step) + "' end"
}())

func standsAtStepSQL(issue string) string {
	return (`coalesce((select w.at = '` + string(phase.Step) + `'
		from (select p.*, bool_or(p.owner) over () as owned from (select t.task, t.state,
			a.at, coalesce(`) +
		(issue + `.children_wait_start = a.at and ` + issue + `.children_wait_owner = t.task and t.state = 'running', false) as owner
			from retained_tasks t cross join lateral (select case t.running_kind when '` + PlaceRetro + `' then '` + string(phase.Retro) + `'
				when '` + PlaceMerge + `' then '` + string(phase.Merging) + `'
				when '` + PlaceStep + `' then coalesce((select case s.role` + string(stepRolePhasesSQL) + ` from retained_roles s
					where s.issue = t.issue and s.generation = t.generation and s.task = t.task and s.position = t.position), '')
				else '` + string(phase.Admitted) + `' end as at) a`) +
		(` where t.issue = ` + issue + `.key and t.generation = ` + issue + `.generation and t.state in ('running', 'held', 'stopped')) p) w
		where not w.owner and (w.state = 'running' or not w.owned)
		order by w.state <> 'running', ` + orderRankSQL("w.at") + `, w.task limit 1), false)`)
}

func orderRankSQL(p string) string {
	return `coalesce(array_position(` + string(phaseOrderSQL) + `, case when ` + p + ` = '` + string(phase.Step) + `' then '` +
		string(phase.Implementing) + `' else ` + p + ` end), 0)`
}

var phaseOrderSQL = builtSQL(func() string {
	order := "array["
	for i, p := range phase.Order {
		if i > 0 {
			order += ", "
		}
		order += "'" + string(p) + "'"
	}
	return order + "]::text[]"
}())

func stepStandsFence(issue, generation, token, current, taskMatches string) string {
	runPhase := `case r.kind when 'retro' then 'retro' when 'merge' then 'merging'
		when 'step' then case ` + runRoleSQL("r") + string(stepRolePhasesSQL) + ` else null end`
	leadPhase := `case joined.lead_role` + string(stepRolePhasesSQL)
	return `exists (select 1 from retained_runs r
		left join lateral (select coalesce(nullif((select lr.role from retained_runs lr
				where lr.issue = t.issue and lr.generation = t.generation and lr.task = t.task
					and lr.kind = 'step' and lr.place = t.position
					and (lr.run = 'open' or t.position = any(t.join_reported))
				order by (lr.run = 'open') desc, lr.starts desc limit 1), ''), lead.role) as lead_role, t.join_reported
			from retained_tasks t
			join retained_roles lead on lead.issue = t.issue and lead.generation = t.generation
				and lead.task = t.task and lead.position = t.position
			where t.issue = r.issue and t.generation = r.generation and t.task = r.task
				and t.running_kind = 'step' and r.kind = 'step' and r.place >= t.position
				and exists (select 1 from retained_roles following where following.issue = t.issue
					and following.generation = t.generation and following.task = t.task
					and following.position = t.position + 1 and following.together)
				and exists (select 1 from retained_roles own where own.issue = t.issue
					and own.generation = t.generation and own.task = t.task and own.position = r.place)
				and not exists (select 1 from retained_roles gap where gap.issue = t.issue
					and gap.generation = t.generation and gap.task = t.task
					and gap.position > t.position and gap.position <= r.place and not gap.together)
		) joined on true
		where r.issue = ` + issue + ` and r.generation = ` + generation + `
		and r.claim = ` + token + ` and r.run = 'open'
		and (case when joined.lead_role is not null then (` + leadPhase + `)
			else (` + runPhase + `) end) = ` + current + taskMatches + `
		and (joined.lead_role is null or not r.place = any(joined.join_reported))
		and not exists (select 1 from retained_tasks t where t.issue = r.issue and t.generation = r.generation
			and t.task = r.task and (t.state in ('held', 'stopped') or (r.kind = 'merge' and t.state = 'done'))))`
}

func queuedStartClaimSQL(row string) string {
	return `coalesce(nullif(` + row + `.payload->>'claim', ''),
		'legion-' || lower(` + row + `.project) || '-' || lower(` + row + `.issue) || '-' || coalesce(` + row + `.payload->>'role', ''))`
}

func queuedStartStandsSQL(row string) string {
	generation := `coalesce((` + row + `.payload->>'generation')::bigint, 0)`
	task := `coalesce(` + row + `.payload->>'planTask', '')`
	return `exists (select 1 from issues current_issue where current_issue.key = ` + row + `.issue
		and current_issue.generation = ` + generation + ` and ` +
		stepStandsFence(row+".issue", generation, queuedStartClaimSQL(row), row+".payload->>'phase'",
			` and (`+task+` = '' or r.task = `+task+`)`) + `)`
}

const runColumns builtSQL = `issue, generation, task, kind, (attempt).place, (attempt).starts, claim, entry, entry_task, given_task, entry_from,
	entry_moved_back, plan_artifact, plan_version, branch, pr_repo, pr_number, started_at, run, record, start_totals,
	start_commit, end_commit, owner_told_launch, owner_told_session, owner_notice_ended_at, declared_wait,
	given_pull_known, given_pull_repo, given_pull_number, ` + runRole

const runKey = `issue = $1 and generation = $2 and task = $3 and kind = $4 and attempt = row($5::integer, $6::bigint)::retained_attempt`

func (r StepRef) keyArgs(extra ...any) []any {
	args := make([]any, 6+len(extra))
	args[0], args[1], args[2] = r.task.issue, int64(r.task.generation), r.task.id
	args[3], args[4], args[5] = r.kind, r.place, r.starts
	copy(args[6:], extra)
	return args
}

func (r StepRef) describe() string {
	return fmt.Sprintf("run %d of %s %s/%s/%d at generation %d", r.starts, r.task.issue, r.task.id, r.kind, r.place, r.task.generation)
}

var errNoRun = errors.New("the step reference names no run: only a read of the store gives one")

func (r StepRef) zero() bool { return r.task.zero() || r.kind == "" }

func startRefusal(task TaskID, place TaskPlace, start RunStart) error {
	switch {
	case task.zero():
		return errNoTask
	case place.Kind == "":
		return errors.New("the place names no kind of step")
	case start.Claim == "":
		return errors.New("the start names no claim, and every run names the claim that runs it")
	}
	return nil
}

func (s *Postgres) StartRun(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (Run, error) {
	describe := fmt.Sprintf("start a run of %s %s/%s/%d", task.issue, task.id, place.Kind, place.Position)
	if err := startRefusal(task, place, start); err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	var starts int64
	if err := tx.QueryRow(ctx, `select coalesce(max(starts), 0) + 1 from retained_runs where issue = $1 and task = $2 and kind = $3 and place = $4`,
		task.issue, task.id, place.Kind, place.Position).Scan(&starts); err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return insertRun(ctx, tx, describe, task, place, starts, start)
}

func insertRun(ctx context.Context, tx pgx.Tx, describe string, task TaskID, place TaskPlace, starts int64, start RunStart) (Run, error) {
	ref := StepRef{task: task, kind: place.Kind, place: place.Position, starts: starts}
	written := start.Record(ref)
	kept, err := json.Marshal(written)
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	var at *time.Time
	if !start.StartedAt.IsZero() {
		at = new(start.StartedAt.UTC())
	}
	var branch string
	if err := tx.QueryRow(ctx, `select coalesce(nullif((select task.branch from plan_tasks task
		where task.issue = $1 and task.generation = $2 and task.task = $3), ''), $4)`,
		task.issue, int64(task.generation), task.id, claim.IssueBranch(task.issue)).Scan(&branch); err != nil {
		return Run{}, fmt.Errorf("%s: read the branch of its task: %w", describe, err)
	}
	own := start.PullRequest
	if !start.PullRequestRead {
		if own, err = ownOnBranch(ctx, tx, task.issue, branch, describe, "insertRun"); err != nil {
			return Run{}, err
		}
	}
	var prRepo *string
	var prNumber *int
	if own != nil {
		prRepo, prNumber = &own.Repo, &own.Number
	}
	run, err := scanRun(tx.QueryRow(ctx, `with cleared_sign_off as (
		delete from step_sign_offs where issue = $1 and task = $3 and kind = $4 and place = $5)
		insert into step_starts (issue, generation, task, kind, attempt, claim, started_at, run,
		record, entry, entry_task, given_task, entry_from, entry_moved_back, plan_artifact, plan_version, branch, pr_repo, pr_number,
		start_commit, end_commit, given_pull_known, given_pull_repo, given_pull_number, role, block_id)
		select $1::text, $2::bigint, $3::text, $4::text, row($5::integer, $6::bigint)::retained_attempt, $7::text, $8::timestamptz, 'open', $9::jsonb,
			$10::bigint, $11::text, $12::text, $13::text, $14::boolean,
			coalesce(given.artifact_id, ''), coalesce(given.version, 0), $15::text, $16::text, $17::integer,
			$18::text, '', $19::boolean, $20::text, $21::integer, step_run_role($1, $2, $3, $4, $5),
			coalesce((select block_id from plan_tasks
				where issue = $1 and generation = $2 and task = $3), '')
		from (select 1) one
		left join lateral (select plan.artifact_id, plan.version from issue_plans plan
			where plan.issue = $1 and plan.generation = $2 order by plan.version desc limit 1) given on true
		returning `+string(runColumns),
		task.issue, int64(task.generation), task.id, place.Kind, place.Position, starts, string(start.Claim), at, kept,
		start.Entry.Entry, storetext.Text(start.Entry.Task), storetext.Text(start.Entry.Given), string(start.Entry.From), start.Entry.MovedBack,
		branch, prRepo, prNumber, textOf(written.StartCommit), start.Entry.GivenPull.Known, start.Entry.GivenPull.Repo, start.Entry.GivenPull.Number))
	if err != nil {
		return Run{}, fmt.Errorf("%s: %w", describe, err)
	}
	return run, nil
}

type startTotalsState struct {
	*StartTotals
	AwaitRead     bool   `json:"awaitRead,omitempty"`
	BoundaryNanos *int64 `json:"startBoundaryUnixNanos,omitempty"`
}

func (s *Postgres) KeepModelEndBoundary(ctx context.Context, tx pgx.Tx, ref StepRef, boundary time.Time) error {
	if _, err := tx.Exec(ctx, `update step_starts
		set start_totals = jsonb_set(coalesce(start_totals, '{}'::jsonb), '{endBoundaryUnixNanos}', to_jsonb($7::bigint))
		where `+runKey+` and run = 'ended'`, ref.keyArgs(boundary.UnixNano())...); err != nil {
		return fmt.Errorf("keep the model end boundary of %s: %w", ref.describe(), err)
	}
	return nil
}

func (s *Postgres) LatestModelEndBoundary(ctx context.Context, tx pgx.Tx, issue string, agent claim.Token) (time.Time, error) {
	var nanos *int64
	err := tx.QueryRow(ctx, `select max((start_totals->>'endBoundaryUnixNanos')::bigint) from step_starts
		where issue = $1 and claim = $2 and run = 'ended'`, issue, string(agent)).Scan(&nanos)
	if err != nil {
		return time.Time{}, fmt.Errorf("read the latest model end boundary of %s for %s: %w", issue, agent, err)
	}
	if nanos == nil {
		return time.Time{}, nil
	}
	return time.Unix(0, *nanos), nil
}

func (s *Postgres) KeepStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals StartTotals) error {
	return s.keepStartTotals(ctx, tx, ref, startTotalsState{StartTotals: &totals})
}

func (s *Postgres) KeepPendingStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals StartTotals, boundary time.Time) error {
	return s.keepStartTotals(ctx, tx, ref, startTotalsState{
		StartTotals: &totals, AwaitRead: true, BoundaryNanos: new(boundary.UnixNano()),
	})
}

func (s *Postgres) keepStartTotals(ctx context.Context, tx pgx.Tx, ref StepRef, totals startTotalsState) error {
	if ref.zero() {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), errNoRun)
	}
	encoded, err := json.Marshal(totals)
	if err != nil {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), err)
	}
	tag, err := tx.Exec(ctx, `update step_starts set start_totals = $7 where `+runKey, ref.keyArgs(encoded)...)
	if err != nil {
		return fmt.Errorf("keep the start totals of %s: %w", ref.describe(), err)
	}
	if tag.RowsAffected() == 0 {
		return fmt.Errorf("keep the start totals of %s: the store holds no such run", ref.describe())
	}
	return nil
}

func KeepStartRead(ctx context.Context, tx pgx.Tx, ref StepRef, agent claim.Token, totals StartTotals, boundary time.Time) (bool, error) {
	state := startTotalsState{StartTotals: &totals, BoundaryNanos: new(boundary.UnixNano())}
	encoded, err := json.Marshal(state)
	if err != nil {
		return false, err
	}
	tag, err := tx.Exec(ctx, `update step_starts set start_totals = (start_totals - 'awaitRead') || $7::jsonb where `+runKey+
		` and run in ('open', 'ended') and claim = $8
		  and ((start_totals - 'endBoundaryUnixNanos') = (($7::jsonb - 'read') || '{"awaitRead":true}'::jsonb)
		    or ($7::jsonb ? 'read' and (start_totals - 'endBoundaryUnixNanos') = $7::jsonb))`,
		ref.keyArgs(encoded, string(agent))...)
	return tag.RowsAffected() == 1, err
}

// KeepAwaitedStartRead attaches a covering authenticated read to its run and any already committed end.
func KeepAwaitedStartRead(ctx context.Context, tx pgx.Tx, project, issue string, boundary time.Time, key LaunchKey, read LaunchRead) error {
	encoded, err := json.Marshal(read)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `with saved as (
		update step_starts s
		set start_totals = (s.start_totals - 'awaitRead') || jsonb_build_object('read', $6::jsonb)
		where s.issue = $2 and s.claim = $3 and s.run in ('open', 'ended')
		  and s.start_totals @> jsonb_build_object('awaitRead', true, 'generation', $5::bigint, 'startBoundaryUnixNanos', $4::bigint)
		  and exists (select 1 from issues i where i.key = s.issue and i.project = $1)
		returning s.record->>'id' as id
	)
	update step_late_counts pending set count = jsonb_set(pending.count, '{startRead}', $6::jsonb)
	from saved where pending.id = saved.id and pending.project = $1 and pending.issue = $2
	  and pending.agent = $3 and (pending.count->>'startGeneration')::bigint = $5`,
		project, issue, string(key.Claim), boundary.UnixNano(), int64(key.Generation), encoded)
	return err
}

func (s *Postgres) Run(ctx context.Context, tx pgx.Tx, ref StepRef) (Run, bool, error) {
	if ref.zero() {
		return Run{}, false, fmt.Errorf("read %s: %w", ref.describe(), errNoRun)
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from step_starts where `+runKey, ref.keyArgs()...))
	if err != nil {
		return Run{}, false, fmt.Errorf("read %s: %w", ref.describe(), err)
	}
	return run, found, nil
}

func (s *Postgres) RunOfNotice(ctx context.Context, tx pgx.Tx, issue string, step NoticeStep) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from retained_runs
		where issue = $1 and generation = (select generation from issues where key = $1)
			and task = $2 and kind = $3 and place = $4 and starts = $5`,
		issue, step.Task, step.Kind, step.Place, step.Starts))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of the owner-step of %s %s/%s/%d at attempt %d: %w",
			issue, step.Task, step.Kind, step.Place, step.Starts, err)
	}
	return run, found, nil
}

func (s *Postgres) LatestRun(ctx context.Context, tx pgx.Tx, issue string, place StepPlace) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from retained_runs
		where issue = $1 and task = $2 and kind = $3 and place = $4 order by starts desc limit 1`, issue, place.Task, place.Kind, place.Place))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the latest run of %s %s/%s/%d: %w", issue, place.Task, place.Kind, place.Place, err)
	}
	return run, found, nil
}

func (s *Postgres) OpenRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	runs, err := queryRuns(ctx, tx, `select `+string(runColumns)+` from retained_runs
		where issue = any($1) and run = 'open' order by issue, task, kind, place, starts`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the open runs of %v: %w", issues, err)
	}
	return runs, nil
}

// TaskRunMovements reads when each task of the named issues last moved in the daemon, at the issue's
// generation: its newest run start or end. It reads every named issue alike. Whether an issue's
// movement is shown is the projection's to decide: an issue imported into Dispatch's task workflow
// (ImportedTaskWorkflows) moves in Dispatch, and the state shows no movement of its tasks here.
func (s *Postgres) TaskRunMovements(ctx context.Context, tx pgx.Tx, issues []string) (map[string]map[string]time.Time, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select s.issue, s.task,
			max(greatest(s.started_at, s.ended_at))
		from step_starts s
		join issues i on i.key = s.issue and i.generation = s.generation
		where s.issue = any($1)
		group by s.issue, s.task`, issues)
	if err != nil {
		return nil, fmt.Errorf("read task run movements: %w", err)
	}
	moves := make(map[string]map[string]time.Time)
	var issue, task string
	var at *time.Time
	if _, err := pgx.ForEachRow(rows, []any{&issue, &task, &at}, func() error {
		if at != nil {
			if moves[issue] == nil {
				moves[issue] = make(map[string]time.Time)
			}
			moves[issue][task] = *at
		}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read task run movements: %w", err)
	}
	return moves, nil
}

// ImportedTaskWorkflows reads which of the named issues the daemon imported into Dispatch's task
// workflow: those whose import completed (task_workflow_imports.imported_at, which the daemon sets
// when Dispatch accepts the import, or at once when the import has nothing to send). The import
// deletes nothing, so the plan, plan tasks and runs the daemon keeps of such an issue are the copy
// the import read, and its tasks move in Dispatch from then on.
func (s *Postgres) ImportedTaskWorkflows(ctx context.Context, tx pgx.Tx, issues []string) (map[string]bool, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select issue from task_workflow_imports
		where issue = any($1) and imported_at is not null`, issues)
	if err != nil {
		return nil, fmt.Errorf("read which of %d issues are imported into Dispatch's task workflow: %w", len(issues), err)
	}
	imported := make(map[string]bool)
	var issue string
	if _, err := pgx.ForEachRow(rows, []any{&issue}, func() error {
		imported[issue] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which of %d issues are imported into Dispatch's task workflow: %w", len(issues), err)
	}
	return imported, nil
}

func (s *Postgres) Runs(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	runs, err := queryRuns(ctx, tx, `select distinct on (issue, task, kind, place) `+string(runColumns)+`
		from retained_runs where issue = any($1) order by issue, task, kind, place, starts desc`, issues)
	if err != nil {
		return nil, fmt.Errorf("read the latest runs of %v: %w", issues, err)
	}
	return runs, nil
}

func (s *Postgres) LastRunOfRole(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, role claim.Role) (Run, bool, error) {
	runs, err := queryRuns(ctx, tx, `select distinct on (task) `+string(runColumns)+` from retained_runs
		where issue = $1 and generation = $2 and ($3 = '' or task = $3) and `+string(runRole)+` = $4
		order by task, run = 'open' desc, started_at desc nulls last, starts desc, kind, place limit 2`,
		issue, int64(generation), task, string(role))
	switch {
	case err != nil:
		return Run{}, false, fmt.Errorf("read the last run of %s's %s at generation %d on task %q: %w", issue, role, generation, task, err)
	case len(runs) == 0:
		return Run{}, false, nil
	case len(runs) > 1:
		return Run{}, false, fmt.Errorf("read the last run of %s's %s at generation %d: the %s has runs of two tasks (%s and %s), so name the task",
			issue, role, generation, role, runs[0].Ref.describe(), runs[1].Ref.describe())
	}
	return runs[0], true, nil
}

func (s *Postgres) RunOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from retained_runs
		where issue = $1 and generation = $3 and claim = $2
		order by run = 'open' desc, started_at desc nulls last, starts desc, task, kind, place limit 1`,
		issue, string(token), int64(generation)))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of %s that %s runs: %w", issue, token, err)
	}
	return run, found, nil
}

func (s *Postgres) RunOfEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, role claim.Role, entry int64) (Run, bool, error) {
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+` from retained_runs
		where issue = $1 and generation = $3 and claim = $2 and role = $5 and entry = $4
		order by started_at desc nulls last, starts desc, task, kind, place limit 1`,
		issue, string(token), int64(generation), entry, string(role)))
	if err != nil {
		return Run{}, false, fmt.Errorf("read the run of %s at generation %d that %s reports at entry %d: %w", issue, generation, token, entry, err)
	}
	return run, found, nil
}

func (s *Postgres) TasksOfClaim(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct task from step_starts
		where issue = $1 and generation = $2 and claim = $3 order by task`, issue, int64(generation), string(token))
	if err != nil {
		return nil, fmt.Errorf("read the tasks of %s whose runs at generation %d %s runs: %w", issue, generation, token, err)
	}
	tasks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the tasks of %s whose runs at generation %d %s runs: %w", issue, generation, token, err)
	}
	return tasks, nil
}

func (r Run) Phase() (phase.Phase, bool) { return r.projected().Phase() }

func (s *Postgres) StepStands(ctx context.Context, tx pgx.Tx, issue string, generation uint64, token claim.Token, at phase.Phase, task string) (bool, error) {
	var stands bool
	if err := tx.QueryRow(ctx, string(stepStandsSQL), issue, int64(generation), string(token), string(at), task).Scan(&stands); err != nil {
		return false, fmt.Errorf("read whether %s runs a step of %s at %s at generation %d: %w", token, issue, at, generation, err)
	}
	return stands, nil
}

var stepStandsSQL = builtSQL(`select ` + stepStandsFence("$1", "$2", "$3", "$4", ` and ($5::text = '' or r.task = $5::text)`))

func queryRuns(ctx context.Context, tx pgx.Tx, query string, args ...any) ([]Run, error) {
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Run, error) { return scanRun(row) })
}

func (s *Postgres) MarkSignedOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, at time.Time) error {
	if task.zero() {
		return fmt.Errorf("mark a sign-off: %w", errNoTask)
	}
	if _, err := tx.Exec(ctx, `insert into step_sign_offs (issue, task, kind, place, generation, unproved, signed_at)
		values ($1, $2, $3, $4, $5, null, $6)
		on conflict (issue, task, kind, place) do update set generation = excluded.generation, unproved = null,
			signed_at = case when step_sign_offs.generation = excluded.generation then step_sign_offs.signed_at
				else excluded.signed_at end`,
		task.issue, task.id, place.Kind, place.Position, int64(task.generation), at.UTC()); err != nil {
		return fmt.Errorf("mark the sign-off of %s %s/%s/%d: %w", task.issue, task.id, place.Kind, place.Position, err)
	}
	noteIssueWrite(ctx, task.issue)
	return nil
}

type SignOff struct {
	Task       string
	Place      TaskPlace
	Generation uint64
	SignedAt   time.Time
}

func SignOffsOf(ctx context.Context, tx pgx.Tx, issue string) ([]SignOff, error) {
	rows, err := tx.Query(ctx, `select task, kind, place, generation, signed_at from step_sign_offs
		where issue = $1 order by task, kind, place`, issue)
	if err != nil {
		return nil, fmt.Errorf("read the sign-offs of %s: %w", issue, err)
	}
	signOffs, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SignOff, error) {
		var (
			signOff    SignOff
			generation int64
		)
		err := row.Scan(&signOff.Task, &signOff.Place.Kind, &signOff.Place.Position, &generation, &signOff.SignedAt)
		signOff.Generation, signOff.SignedAt = uint64(generation), signOff.SignedAt.UTC()
		return signOff, err
	})
	if err != nil {
		return nil, fmt.Errorf("read the sign-offs of %s: %w", issue, err)
	}
	return signOffs, nil
}

type SignOffTaken struct {
	Owed     bool
	Unproved string
}

func (s *Postgres) TakeSignOff(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace) (SignOffTaken, error) {
	if task.zero() {
		return SignOffTaken{}, fmt.Errorf("take a sign-off: %w", errNoTask)
	}
	var (
		was      int64
		unproved *string
	)
	err := tx.QueryRow(ctx, `delete from step_sign_offs
		where issue = $1 and task = $2 and kind = $3 and place = $4 returning generation, unproved`,
		task.issue, task.id, place.Kind, place.Position).Scan(&was, &unproved)
	if errors.Is(err, pgx.ErrNoRows) {
		return SignOffTaken{}, nil
	}
	if err != nil {
		return SignOffTaken{}, fmt.Errorf("take the sign-off of %s %s/%s/%d: %w", task.issue, task.id, place.Kind, place.Position, err)
	}
	switch {
	case was != int64(task.generation):
		return SignOffTaken{}, nil
	case unproved != nil:
		return SignOffTaken{Unproved: *unproved}, nil
	}
	return SignOffTaken{Owed: true}, nil
}

func (s *Postgres) UnprovedSignOffs(ctx context.Context, tx pgx.Tx, project string) (int64, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return 0, err
	}
	var count int64
	if err := tx.QueryRow(ctx, `select count(*) from step_sign_offs s join issues i on i.key = s.issue
		where i.project = $1 and i.phase <> 'done' and s.unproved is not null
			and s.generation = i.generation`, project).Scan(&count); err != nil {
		return 0, fmt.Errorf("count the unproved sign-offs of %s: %w", project, err)
	}
	return count, nil
}

type OwnerTold struct {
	Launch  uint64
	Session string
}

func (s *Postgres) MarkOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef, told OwnerTold) error {
	if ref.zero() {
		return fmt.Errorf("record the owner-step of %s told: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_told_launch = $7, owner_told_session = $8
		where `+runKey+` and run = 'open'`, ref.keyArgs(int64(told.Launch), storetext.Text(told.Session))...); err != nil {
		return fmt.Errorf("record the owner-step of %s told: %w", ref.describe(), err)
	}
	return nil
}

func (s *Postgres) MarkOwnerStepEnded(ctx context.Context, tx pgx.Tx, ref StepRef, at time.Time) error {
	if ref.zero() {
		return fmt.Errorf("record the end of the owner-step of %s: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_notice_ended_at = $7
		where `+runKey+` and run = 'open'`, ref.keyArgs(at.UTC())...); err != nil {
		return fmt.Errorf("record the end of the owner-step of %s: %w", ref.describe(), err)
	}
	return nil
}

func (s *Postgres) ForgetOwnerStepTold(ctx context.Context, tx pgx.Tx, ref StepRef) error {
	if ref.zero() {
		return fmt.Errorf("forget whom the owner-step of %s reached: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set owner_told_launch = 0, owner_told_session = ''
		where `+runKey+` and run = 'open'`, ref.keyArgs()...); err != nil {
		return fmt.Errorf("forget whom the owner-step of %s reached: %w", ref.describe(), err)
	}
	return nil
}

type StepEntry struct {
	Place  StepPlace
	Starts int64
}

func (s *Postgres) OpenStep(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) (StepEntry, error) {
	var entry StepEntry
	err := tx.QueryRow(ctx, `select task, kind, place, starts from retained_runs
		where issue = $1 and generation = $2 and ($3 = '' or task = $3) and run = 'open'
		order by started_at desc nulls last, task, kind, place limit 1`, issue, int64(generation), task).
		Scan(&entry.Place.Task, &entry.Place.Kind, &entry.Place.Place, &entry.Starts)
	if errors.Is(err, pgx.ErrNoRows) {
		return StepEntry{}, nil
	}
	if err != nil {
		return StepEntry{}, fmt.Errorf("read the open step of %s at generation %d on task %q: %w", issue, generation, task, err)
	}
	return entry, nil
}

func (s *Postgres) EndRun(ctx context.Context, tx pgx.Tx, ref StepRef, endCommit string) (Run, bool, error) {
	if ref.zero() {
		return Run{}, false, fmt.Errorf("end %s: %w", ref.describe(), errNoRun)
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `update step_starts set run = 'ended', end_commit = $7 where `+runKey+` and run = 'open'
		returning `+string(runColumns), ref.keyArgs(endCommit)...))
	if err != nil {
		return Run{}, false, fmt.Errorf("end %s: %w", ref.describe(), err)
	}
	return run, found, nil
}

func (s *Postgres) MarkRunEnded(ctx context.Context, tx pgx.Tx, ref StepRef, at time.Time) error {
	if ref.zero() {
		return fmt.Errorf("mark the end of %s: %w", ref.describe(), errNoRun)
	}
	if _, err := tx.Exec(ctx, `update step_starts set ended_at = $7 where `+runKey+` and run = 'ended'`, ref.keyArgs(at)...); err != nil {
		return fmt.Errorf("mark the end of %s: %w", ref.describe(), err)
	}
	return nil
}

func (s *Postgres) OpenUncountedStep(ctx context.Context, tx pgx.Tx, task TaskID, place TaskPlace, start RunStart) (bool, error) {
	describe := fmt.Sprintf("open the uncounted step of %s %s/%s/%d", task.issue, task.id, place.Kind, place.Position)
	if err := startRefusal(task, place, start); err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	latest := StepRef{task: task, kind: place.Kind, place: place.Position}
	var mark StepRun
	var generation int64
	var kept RunEntry
	err := tx.QueryRow(ctx, `select generation, starts, run, entry, entry_task, given_task, entry_from, entry_moved_back,
		given_pull_known, given_pull_repo, given_pull_number
		from retained_runs where issue = $1 and task = $2 and kind = $3 and place = $4 order by starts desc limit 1 for update`,
		task.issue, task.id, place.Kind, place.Position).Scan(&generation, &latest.starts, &mark,
		&kept.Entry, &kept.Task, &kept.Given, &kept.From, &kept.MovedBack,
		&kept.GivenPull.Known, &kept.GivenPull.Repo, &kept.GivenPull.Number)
	starts := int64(0)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		if start.Entry == (RunEntry{}) {
			if start.Entry, err = legacyRowEntry(ctx, tx, task.issue, task.generation, place.StepPlace(task.id)); err != nil {
				return false, fmt.Errorf("%s: %w", describe, err)
			}
		}
	case err != nil:
		return false, fmt.Errorf("%s: %w", describe, err)
	case mark != RunUncounted:
		return false, nil
	default:
		latest.task.generation = uint64(generation)
		if _, err := tx.Exec(ctx, `update step_starts set run = 'ended' where `+runKey, latest.keyArgs()...); err != nil {
			return false, fmt.Errorf("%s: end %s: %w", describe, latest.describe(), err)
		}
		starts = latest.starts + 1
		switch {
		case start.Entry != (RunEntry{}):
		case latest.task.generation == task.generation:
			start.Entry = kept
		default:
			if start.Entry, err = legacyRowEntry(ctx, tx, task.issue, task.generation, place.StepPlace(task.id)); err != nil {
				return false, fmt.Errorf("%s: %w", describe, err)
			}
		}
	}
	if _, err := insertRun(ctx, tx, describe, task, place, starts, start); err != nil {
		return false, err
	}
	return true, nil
}

func legacyRowEntry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, place StepPlace) (RunEntry, error) {
	var entry RunEntry
	err := tx.QueryRow(ctx, `select p.entry, p.entry_task, coalesce(p.entry_given_task, ''), coalesce(p.entry_from, ''), p.entry_moved_back
		from retained_phases p
		where p.issue = $1 and p.role = step_run_role($1, $2, $3, $4, $5)
			and (p.step_task = $3 and p.step_place = $5 or p.step_task = '' and p.step_place = 0)
		order by p.step_task = '' limit 1`,
		issue, int64(generation), place.Task, place.Kind, place.Place).Scan(&entry.Entry, &entry.Task, &entry.Given, &entry.From, &entry.MovedBack)
	if errors.Is(err, pgx.ErrNoRows) {
		return RunEntry{}, nil
	}
	if err != nil {
		return RunEntry{}, fmt.Errorf("read the entry the release before raised on the row of %s %s/%s/%d: %w",
			issue, place.Task, place.Kind, place.Place, err)
	}
	if entry.Entry <= 0 {
		return RunEntry{}, nil
	}
	return entry, nil
}

func scanOptionalRun(row pgx.Row) (Run, bool, error) {
	run, err := scanRun(row)
	if errors.Is(err, pgx.ErrNoRows) {
		return Run{}, false, nil
	}
	if err != nil {
		return Run{}, false, err
	}
	return run, true, nil
}

func scanRun(row pgx.Row) (Run, error) {
	var run Run
	var generation, launch int64
	var repo *string
	var number *int
	var at, ended *time.Time
	var kept, totals, waiting []byte
	if err := row.Scan(&run.Ref.task.issue, &generation, &run.Ref.task.id, &run.Ref.kind, &run.Ref.place, &run.Ref.starts, &run.Claim,
		&run.Entry.Entry, &run.Entry.Task, &run.Entry.Given, &run.Entry.From, &run.Entry.MovedBack, &run.PlanArtifact, &run.PlanVersion,
		&run.Branch, &repo, &number, &at, &run.Mark, &kept, &totals, &run.StartCommit, &run.EndCommit, &launch, &run.OwnerTold.Session, &ended,
		&waiting, &run.Entry.GivenPull.Known, &run.Entry.GivenPull.Repo, &run.Entry.GivenPull.Number, &run.Role); err != nil {
		return Run{}, err
	}
	run.Ref.task.generation = uint64(generation)
	run.OwnerTold.Launch = uint64(launch)
	if repo != nil && number != nil {
		run.PullRequest = &RunPullRequest{Repo: *repo, Number: *number}
	}
	if at != nil {
		run.StartedAt = at.UTC()
	}
	if ended != nil {
		run.NoticeEndedAt = ended.UTC()
	}
	if kept != nil {
		if err := json.Unmarshal(kept, &run.Kept); err != nil {
			return Run{}, fmt.Errorf("read the kept start of %s: %w", run.Ref.describe(), err)
		}
	}
	if totals != nil {
		var stored startTotalsState
		if err := json.Unmarshal(totals, &stored); err != nil {
			return Run{}, fmt.Errorf("read the start totals of %s: %w", run.Ref.describe(), err)
		}
		run.StartTotals, run.AwaitStartRead = stored.StartTotals, stored.AwaitRead
	}
	if waiting != nil {
		run.Wait = new(RunWait)
		if err := json.Unmarshal(waiting, run.Wait); err != nil {
			return Run{}, fmt.Errorf("read the declared wait of %s: %w", run.Ref.describe(), err)
		}
	}
	return run, nil
}
