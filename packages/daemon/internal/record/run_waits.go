package record

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

type RunWait struct {
	ID            string     `json:"id"`
	WaitingOn     string     `json:"waitingOn"`
	WakeAt        time.Time  `json:"wakeAt"`
	DeclaredAt    time.Time  `json:"declaredAt"`
	Session       string     `json:"session"`
	TakenEntry    int64      `json:"takenEntry"`
	TakenDelivery string     `json:"takenDelivery,omitempty"`
	Blockers      []string   `json:"blockers,omitempty"`
	EndedAt       *time.Time `json:"endedAt,omitempty"`
	EndCause      string     `json:"endCause,omitempty"`
	EndedBy       string     `json:"endedBy,omitempty"`
}

const (
	WaitTimeCame         = "its time came"
	WaitBlockersFinished = "its blockers finished"
)

// WaitEndWakes says whether a wait that ended so woke its worker with a task fenced on the wait's
// id, which the task's delivery checks again.
func WaitEndWakes(cause string) bool {
	return cause == WaitTimeCame || cause == WaitBlockersFinished
}

func (s *Postgres) PutRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, token claim.Token, wait RunWait) error {
	if ref.zero() {
		return fmt.Errorf("declare a wait: %w", errNoRun)
	}
	if token == "" || wait.ID == "" || wait.Session == "" {
		return errors.New("a run wait needs its claim, id and session")
	}
	body, err := json.Marshal(wait)
	if err != nil {
		return fmt.Errorf("encode the wait of %s: %w", ref.describe(), err)
	}
	written, err := tx.Exec(ctx, `update step_starts set declared_wait = $8::jsonb ||
		case when declared_wait ? 'slotReleasedAt' then jsonb_build_object('slotReleasedAt', declared_wait->'slotReleasedAt') else '{}'::jsonb end
		where `+runKey+` and run = 'open' and claim = $7`, ref.keyArgs(string(token), body)...)
	if err != nil {
		return fmt.Errorf("declare the wait of %s: %w", ref.describe(), err)
	}
	if written.RowsAffected() != 1 {
		return fmt.Errorf("declare the wait of %s: the claim no longer owns that open run", ref.describe())
	}
	noteRowsWritten(ctx, written)
	return nil
}

func (s *Postgres) EndRunWait(ctx context.Context, tx pgx.Tx, ref StepRef, id, cause, by string, at time.Time) (bool, error) {
	if ref.zero() {
		return false, fmt.Errorf("end a wait: %w", errNoRun)
	}
	if id == "" || cause == "" || by == "" {
		return false, errors.New("a wait end needs its id, cause and source")
	}
	written, err := tx.Exec(ctx, `update step_starts set declared_wait = declared_wait ||
		jsonb_build_object('endedAt', $8::timestamptz, 'endCause', $9::text, 'endedBy', $10::text)
		where `+runKey+` and declared_wait->>'id' = $7 and not (declared_wait ? 'endedAt')`,
		ref.keyArgs(id, at.UTC(), cause, by)...)
	if err != nil {
		return false, fmt.Errorf("end the wait of %s: %w", ref.describe(), err)
	}
	noteRowsWritten(ctx, written)
	return written.RowsAffected() == 1, nil
}

// MarkDeclaredWaitRelease records on the issue's standing declarations that its slot release at at was for them. An earlier
// release's mark needs no clearing: it names another time.
func (s *Postgres) MarkDeclaredWaitRelease(ctx context.Context, tx pgx.Tx, issue string, at time.Time) error {
	written, err := tx.Exec(ctx, `update step_starts set declared_wait = declared_wait ||
		jsonb_build_object('slotReleasedAt', $2::timestamptz)
		where issue = $1 and run = 'open' and declared_wait is not null and not (declared_wait ? 'endedAt')`, issue, at)
	if err != nil {
		return fmt.Errorf("mark the waits %s gave its slot back for: %w", issue, err)
	}
	noteRowsWritten(ctx, written)
	return nil
}

// DeclaredWaitReleases names the issues that last gave their slot back for declared waits. It reads every run of the issue,
// because new work can start another run of the step that waited.
func (s *Postgres) DeclaredWaitReleases(ctx context.Context, tx pgx.Tx, issues []string) (map[string]struct{}, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	rows, err := tx.Query(ctx, `select key from issues where key = any($1) and exists (select 1 from step_starts
		where step_starts.issue = issues.key and step_starts.generation = issues.generation
		and (step_starts.declared_wait->>'slotReleasedAt')::timestamptz = issues.released_for_wait_at)`, issues)
	if err != nil {
		return nil, fmt.Errorf("read which of %v gave their slots back for declared waits: %w", issues, err)
	}
	released := make(map[string]struct{}, len(issues))
	var issue string
	if _, err := pgx.ForEachRow(rows, []any{&issue}, func() error {
		released[issue] = struct{}{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which of %v gave their slots back for declared waits: %w", issues, err)
	}
	return released, nil
}

func (s *Postgres) RunOfWait(ctx context.Context, tx pgx.Tx, issue, id string) (Run, bool, error) {
	if issue == "" || id == "" {
		return Run{}, false, errors.New("read a wait: its issue and id are required")
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+`
		from retained_runs where issue = $1 and declared_wait->>'id' = $2`, issue, id))
	if err != nil {
		return Run{}, false, fmt.Errorf("read wait %s of %s: %w", id, issue, err)
	}
	return run, found, nil
}

func (s *Postgres) RunOfClaimWait(ctx context.Context, tx pgx.Tx, issue string, token claim.Token, id string) (Run, bool, error) {
	if issue == "" || id == "" {
		return Run{}, false, errors.New("read a reported wait: its issue and id are required")
	}
	run, found, err := scanOptionalRun(tx.QueryRow(ctx, `select `+string(runColumns)+`
		from retained_runs where issue = $1 and claim = $2 and declared_wait->>'id' = $3`, issue, string(token), id))
	if err != nil {
		return Run{}, false, fmt.Errorf("read wait %s of %s on %s: %w", id, token, issue, err)
	}
	return run, found, nil
}

const standingStoredWait = `declared_wait is not null and not (declared_wait ? 'endedAt')`

// RetainedTaskWaitOpen reads whether the wait of the original session is still standing.
func RetainedTaskWaitOpen(ctx context.Context, tx pgx.Tx, issue, id, session string) (bool, error) {
	var standing bool
	err := tx.QueryRow(ctx, `select exists (select 1 from step_starts
		where issue = $1 and declared_wait->>'id' = $2 and declared_wait->>'session' = $3
		and `+standingStoredWait+`)`, issue, id, session).Scan(&standing)
	return standing, err
}

// RetainedTaskWaitRuns reads standing waits on the original runs, even if the import changed their phase or session.
func RetainedTaskWaitRuns(ctx context.Context, tx pgx.Tx, issues []string) ([]Run, error) {
	if len(issues) == 0 {
		return nil, nil
	}
	columns := strings.Replace(string(runColumns), "declared_wait,", "coalesce(receipt.wait, retained_runs.declared_wait) as declared_wait,", 1)
	return queryRuns(ctx, tx, `select `+columns+` from retained_runs
		left join lateral (select l.run->'declared_wait' as wait from task_workflow_imports i
			cross join lateral jsonb_array_elements(i.legacy->'runs') as l(run)
			where i.issue = retained_runs.issue and i.imported_at is not null
			and l.run->'declared_wait'->>'id' = retained_runs.declared_wait->>'id' limit 1) receipt on true
		where retained_runs.issue = any($1) and retained_runs.declared_wait is not null
		and not (coalesce(receipt.wait, retained_runs.declared_wait) ? 'endedAt')
		order by issue, task, kind, place, starts`, issues)
}

func (s *Postgres) WaitingRuns(ctx context.Context, tx pgx.Tx, project string) ([]Run, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	runs, err := queryRuns(ctx, tx, `select `+string(runColumns)+` from retained_runs
		where `+standingStoredWait+`
		and issue in (select key from issues where project = $1)
		order by issue, task, kind, place, starts`, project)
	if err != nil {
		return nil, fmt.Errorf("read the waits of %s: %w", project, err)
	}
	return runs, nil
}

type waitStateReader interface {
	Issue(context.Context, pgx.Tx, string) (*Issue, error)
	Phases(context.Context, pgx.Tx, string) ([]PhaseRow, error)
	StepStands(context.Context, pgx.Tx, string, uint64, claim.Token, phase.Phase, string) (bool, error)
	ClaimSession(context.Context, pgx.Tx, claim.Token) (string, plan.AgentID, error)
	RetroOfTask(context.Context, pgx.Tx, TaskRetroKey) (*RunRetro, error)
}

type waitRunKey struct {
	issue      string
	generation uint64
}

type waitStepKey struct {
	waitRunKey
	claim claim.Token
	at    phase.Phase
}

type waitPhaseRows struct {
	rows []PhaseRow
	err  error
}

type waitStateRows struct {
	issues    map[string]*Issue
	phases    map[string]waitPhaseRows
	retros    map[TaskRetroKey]*RunRetro
	standings map[waitStepKey]bool
	sessions  map[claim.Token]string
}

func (r waitStateRows) Issue(_ context.Context, _ pgx.Tx, issue string) (*Issue, error) {
	return r.issues[issue], nil
}

func (r waitStateRows) Phases(_ context.Context, _ pgx.Tx, issue string) ([]PhaseRow, error) {
	result := r.phases[issue]
	return result.rows, result.err
}

func (r waitStateRows) RetroOfTask(_ context.Context, _ pgx.Tx, key TaskRetroKey) (*RunRetro, error) {
	return r.retros[key], nil
}

func (r waitStateRows) StepStands(_ context.Context, _ pgx.Tx, issue string, generation uint64, token claim.Token, at phase.Phase, _ string) (bool, error) {
	return r.standings[waitStepKey{waitRunKey{issue, generation}, token, at}], nil
}

func (r waitStateRows) ClaimSession(_ context.Context, _ pgx.Tx, token claim.Token) (string, plan.AgentID, error) {
	return r.sessions[token], "", nil
}

func queryWaitPhases(ctx context.Context, tx pgx.Tx, issues []string) (map[string]waitPhaseRows, error) {
	rows, err := tx.Query(ctx, phasesByIssueSQL, issues)
	if err != nil {
		return nil, fmt.Errorf("list phases of waiting runs: %w", err)
	}
	defer rows.Close()
	phases := make(map[string]waitPhaseRows, len(issues))
	for rows.Next() {
		fields, err := scanPhaseFields(rows)
		if err != nil {
			return nil, fmt.Errorf("list phases of waiting runs: %w", err)
		}
		issue := fields.phase.Issue
		result := phases[issue]
		if result.err != nil {
			continue
		}
		phase, err := fields.decode()
		if err != nil {
			phases[issue] = waitPhaseRows{err: fmt.Errorf("list phases for %s: %w", issue, err)}
			continue
		}
		result.rows = append(result.rows, phase)
		phases[issue] = result
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list phases of waiting runs: %w", err)
	}
	return phases, nil
}

var waitIssuesSQL = builtSQL(`select ` + issueColumns + ` from issues where project = $2 and key in
	(select unnest($1::text[]) union select tree from issues where project = $2 and key = any($1::text[]))`)

var waitStepStandingsSQL = builtSQL(`select w.issue, w.generation, w.claim, w.at, ` +
	stepStandsFence("w.issue", "w.generation", "w.claim", "w.at", "") + `
	from unnest($1::text[], $2::bigint[], $3::text[], $4::text[]) as w(issue, generation, claim, at)`)

func readWaitState(ctx context.Context, tx pgx.Tx, project string, runs []Run) (*waitStateRows, error) {
	if err := treelock.ProjectRead(ctx); err != nil {
		return nil, err
	}
	if len(runs) == 0 {
		return nil, nil
	}
	keys := make([]string, 0, len(runs))
	tokens := make([]string, 0, len(runs))
	var retroIssues []string
	var retroGenerations []int64
	var retroTasks []string
	steps := make([]string, 0, len(runs))
	generations := make([]int64, 0, len(runs))
	claims := make([]string, 0, len(runs))
	phases := make([]string, 0, len(runs))
	for _, run := range runs {
		keys = append(keys, run.Ref.Issue())
		tokens = append(tokens, string(run.Claim))
		if run.Ref.Kind() == PlaceRetro {
			retroIssues = append(retroIssues, run.Ref.Issue())
			retroGenerations = append(retroGenerations, int64(run.Ref.Generation()))
			retroTasks = append(retroTasks, run.Ref.Task().String())
		}
		if at, ok := run.Phase(); ok {
			steps = append(steps, run.Ref.Issue())
			generations = append(generations, int64(run.Ref.Generation()))
			claims = append(claims, string(run.Claim))
			phases = append(phases, string(at))
		}
	}
	issues, err := queryIssues(ctx, tx, string(waitIssuesSQL), keys, project)
	if err != nil {
		return nil, fmt.Errorf("read the issues and roots of waiting runs: %w", err)
	}
	state := &waitStateRows{issues: make(map[string]*Issue, len(issues))}
	for i := range issues {
		state.issues[issues[i].Key] = &issues[i]
	}
	if len(retroIssues) > 0 {
		retros, err := queryRunRetros(ctx, tx, "read the retros of waiting runs", taskRetroRead+`
			where (l.issue, l.generation, l.task) in (select * from unnest($1::text[], $2::bigint[], $3::text[]))`,
			retroIssues, retroGenerations, retroTasks)
		if err != nil {
			return nil, err
		}
		state.retros = make(map[TaskRetroKey]*RunRetro, len(retros))
		for i := range retros {
			row := &retros[i]
			state.retros[TaskRetroKey{Issue: row.Issue, Generation: row.Generation, Task: row.Task}] = row
		}
	}
	if len(steps) > 0 {
		state.standings = make(map[waitStepKey]bool, len(steps))
		rows, err := tx.Query(ctx, string(waitStepStandingsSQL), steps, generations, claims, phases)
		if err != nil {
			return nil, fmt.Errorf("read the standing steps of waiting runs: %w", err)
		}
		var issue, token, at string
		var generation int64
		var stands bool
		if _, err := pgx.ForEachRow(rows, []any{&issue, &generation, &token, &at, &stands}, func() error {
			state.standings[waitStepKey{waitRunKey{issue, uint64(generation)}, claim.Token(token), phase.Phase(at)}] = stands
			return nil
		}); err != nil {
			return nil, fmt.Errorf("read the standing steps of waiting runs: %w", err)
		}
	}
	state.phases, err = queryWaitPhases(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, "select token, session from claims where token = any($1::text[])", tokens)
	if err != nil {
		return nil, fmt.Errorf("read the sessions of waiting runs: %w", err)
	}
	state.sessions = make(map[claim.Token]string, len(tokens))
	var token, session string
	if _, err := pgx.ForEachRow(rows, []any{&token, &session}, func() error {
		state.sessions[claim.Token(token)] = session
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the sessions of waiting runs: %w", err)
	}
	return state, nil
}

func (s *Postgres) WaitEndCauses(ctx context.Context, tx pgx.Tx, project string, runs []Run) (map[StepRef]string, map[string]*Issue, error) {
	state, err := readWaitState(ctx, tx, project, runs)
	if err != nil || state == nil {
		return nil, nil, err
	}
	causes := make(map[StepRef]string)
	for _, run := range runs {
		issue := state.issues[run.Ref.Issue()]
		if issue == nil {
			causes[run.Ref] = "issue no longer recorded"
			continue
		}
		cause, err := waitEndCause(ctx, state, tx, *issue, run)
		if err != nil {
			return nil, nil, err
		}
		if cause != "" {
			causes[run.Ref] = cause
		}
	}
	return causes, state.issues, nil
}

func WaitEndCause(ctx context.Context, records Store, tx pgx.Tx, issue Issue, run Run) (string, error) {
	return waitEndCause(ctx, records, tx, issue, run)
}

func waitEndCause(ctx context.Context, records waitStateReader, tx pgx.Tx, issue Issue, run Run) (string, error) {
	if run.Mark != RunOpen {
		return "run ended", nil
	}
	if run.Ref.Generation() != issue.Generation {
		return "new generation", nil
	}
	ownRun, err := retroOfNoPhase(ctx, records, tx, run)
	if err != nil {
		return "", err
	}
	if !ownRun {
		if cause, err := phaseWaitEndCause(ctx, records, tx, issue, run); err != nil || cause != "" {
			return cause, err
		}
	}
	if run.Ref.Kind() != PlaceMerge {
		rows, err := records.Phases(ctx, tx, issue.Key)
		if err != nil {
			return "", err
		}
		row, _ := StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
		if row.Completed() {
			return "completed", nil
		}
	}
	session, _, err := records.ClaimSession(ctx, tx, run.Claim)
	if err != nil {
		return "", err
	}
	if run.Wait != nil && session != run.Wait.Session {
		return "fresh session", nil
	}
	return "", nil
}

func phaseWaitEndCause(ctx context.Context, records waitStateReader, tx pgx.Tx, issue Issue, run Run) (string, error) {
	if !InWorkflow(issue) {
		return "left the workflow", nil
	}
	root := &issue
	if issue.Tree != issue.Key {
		var err error
		root, err = records.Issue(ctx, tx, issue.Tree)
		if err != nil {
			return "", err
		}
	}
	if root == nil || root.Lingers() {
		return "tree closed or lingers", nil
	}
	at, known := run.Phase()
	if !known {
		return "run has no working phase", nil
	}
	stands, err := records.StepStands(ctx, tx, issue.Key, issue.Generation, run.Claim, at, "")
	if err != nil {
		return "", err
	}
	if !stands {
		return "step no longer open", nil
	}
	return "", nil
}

func RetroOfNoPhase(ctx context.Context, records Store, tx pgx.Tx, run Run) (bool, error) {
	return retroOfNoPhase(ctx, records, tx, run)
}

func retroOfNoPhase(ctx context.Context, records waitStateReader, tx pgx.Tx, run Run) (bool, error) {
	if run.Ref.Kind() != PlaceRetro {
		return false, nil
	}
	retro, err := records.RetroOfTask(ctx, tx, TaskRetroKey{Issue: run.Ref.Issue(), Generation: run.Ref.Generation(), Task: run.Ref.Task().String()})
	if err != nil || retro == nil {
		return false, err
	}
	return retro.Open() && retro.Agent == run.Claim, nil
}
