package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// everyClaim enqueues op for every claim of issue but except, the claims whose work goes on after
// the request (claimTargets), one row for each, on issue's tree and generation. A row of a stored
// claim names it (record.SuperviseRequest.Claim) beside its stored role only where it is not that
// role's own token (record.SuperviseClaimNamed); a row of a role's own claim, and a row of a role
// whose worker claim is no stored claim, name the role alone, and a reader of a row's claim reads
// such a row as the role's own claim (record.SuperviseRequest.ClaimOf). So with no plan that names
// a key no row carries a claim. The executor acts on the claim each row stands for (the daemon's
// outbox, by ClaimOf), so a row that names a stored claim reaches that claim.
func (e *Engine) everyClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, op record.SuperviseOp, reason string, except ...claim.Token) error {
	targets, err := e.claimTargets(ctx, tx, issue, except...)
	if err != nil {
		return err
	}
	for _, target := range targets {
		if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: op, Tree: issue.Tree, Role: target.role, Claim: target.token,
			Generation: issue.Generation, Reason: reason}); err != nil {
			return err
		}
	}
	return nil
}

// claimNamed is the claim a supervise row of role on issue names for token, the claim the row is
// for (record.SuperviseRequest.Claim): none where token is role's own token, token otherwise
// (record.SuperviseClaimNamed under issue's project token), as everyClaim's rows name theirs. The
// executor reads a row that names none as the role's own token (record.SuperviseRequest.ClaimOf),
// so every row for a claim that is not that token names it: the worker on a role's step
// (workerNamed), the retro's agent after a close (openRetroAfterClose), a released claim a wake
// brings back (wakeReleased).
func claimNamed(issue record.Issue, role claim.Role, token claim.Token) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.SuperviseClaimNamed(project, issue.Key, role, token)
}

// stepWorker is the claim of the worker on role's step. An issue whose key names no claim
// (recordsSteps) has no worker. Read the worker from workers if the caller already read the
// issue's phases rows in this fact, or from the record in tx otherwise (workerClaim).
func (e *Engine) stepWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, workers *stepWorkers) (claim.Token, error) {
	if !recordsSteps(issue) {
		return "", nil
	}
	if workers != nil {
		return workers.of(role)
	}
	return e.workerClaim(ctx, tx, issue, role)
}

// workerNamed is the claim a supervise row for the worker on role's step of issue names
// (claimNamed of stepWorker): none for the role's own token, or if the issue has no worker.
func (e *Engine) workerNamed(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, workers *stepWorkers) (claim.Token, error) {
	worker, err := e.stepWorker(ctx, tx, issue, role, workers)
	if err != nil {
		return "", err
	}
	return claimNamed(issue, role, worker)
}

// ScopeWorker is the claim of the worker on role's step of s's task, read from rows, the issue's
// phases rows: the worker of that step (stepWorkerOf, record.StepWorkerAt) over role's row where
// s's task stands (roleRowIn, the one rule of a role's row on a walk). A task's scope reads its own
// task's row, so where two tasks of one plan each stand at a step of one role, each names the claim
// of its own step. A scope with no plan rows reads the role's row now (record.RowNow).
func ScopeWorker(s TaskScope, role claim.Role, rows []record.PhaseRow) (claim.Token, error) {
	row, place, found := roleRowIn(rows, s.issue, s.walk, role)
	return stepWorkerOf(s.issue, s.walk, role, row, place, found)
}

// StepWorker is one of an issue's open steps as OpenStepWorkers names it.
type StepWorker struct {
	Step  record.RunningStep
	Scope TaskScope
	Token claim.Token
	Row   record.PhaseRow
}

// OpenStepWorkers is the worker of each of issue's open steps (OpenStepsOf, in task id order), on
// stored, the plan of issue's run, and rows, its phases rows: the step; the scope of its task, at
// the phase the step runs as (scopeOfStepOn); the claim of the worker on that step, ScopeWorker on
// that scope; and the step's role's row read from that scope, stamped with the issue and the role
// (phaseRowIn). A claim that works two of the steps is named once, for the first. It is the one rule
// by which a repair that starts or weighs a phase worker takes the worker's claim, its row and the
// scope its start is built on, each of one step: admission's selection of phase workers, for its
// owed-entry repair and the tick's silent list (admit's phaseWorkersOf), the boot's resume
// (suspendedPhaseOwners) and the silence repairs (phaseWorkerRecord). So where two tasks each stand
// at a step of one role, each step's start carries its own task's claim, row and entry, never the
// role's row now across the issue, and a repair that starts from a claim takes the step whose
// worker that claim is, as the ready of a claim does (readyStepOf).
func OpenStepWorkers(issue record.Issue, stored *record.StoredPlan, rows []record.PhaseRow) ([]StepWorker, error) {
	var workers []StepWorker
	for _, step := range OpenStepsOf(issue) {
		s, err := scopeOfStepOn(issue, stored, step)
		if err != nil {
			return nil, err
		}
		token, err := ScopeWorker(s, step.Role, rows)
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(workers, func(named StepWorker) bool { return named.Token == token }) {
			continue
		}
		workers = append(workers, StepWorker{Step: step, Scope: s, Token: token, Row: phaseRowIn(rows, s.issue, s.walk, step.Role)})
	}
	return workers, nil
}

// openStepWorkers is OpenStepWorkers over issue's phases rows and the plan of its run, read from
// the record in tx: the reading of one issue that the boot's resume (suspendedPhaseOwners) and the
// silence repairs (phaseWorkerRecord) both make, where admission reads the rows and the plans of
// all its candidates in one statement each (admit's readSteps).
func (e *Engine) openStepWorkers(ctx context.Context, tx pgx.Tx, issue record.Issue) ([]StepWorker, error) {
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return nil, fmt.Errorf("read the phases rows of %s: %w", issue.Key, err)
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return nil, err
	}
	return OpenStepWorkers(issue, stored, rows)
}

// scopeWorkerOf is ScopeWorker over the issue's phases rows: from workers where the caller read
// them in this fact, from the record in tx otherwise.
func (e *Engine) scopeWorkerOf(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, workers *stepWorkers) (claim.Token, error) {
	if workers != nil {
		return ScopeWorker(s, role, workers.rows)
	}
	rows, err := e.store.Phases(ctx, tx, s.issue.Key)
	if err != nil {
		return "", fmt.Errorf("read the phases rows of %s: %w", s.issue.Key, err)
	}
	return ScopeWorker(s, role, rows)
}

// scopeWorkerNamed is the claim a supervise row for the worker on role's step of s's task names
// (claimNamed of ScopeWorker, through scopeWorkerOf): none for the role's own token, or where the
// issue records no steps.
func (e *Engine) scopeWorkerNamed(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, workers *stepWorkers) (claim.Token, error) {
	if !recordsSteps(s.issue) {
		return "", nil
	}
	worker, err := e.scopeWorkerOf(ctx, tx, s, role, workers)
	if err != nil {
		return "", err
	}
	return claimNamed(s.issue, role, worker)
}

// claimOf is the claim a row or fact of role on issue that names named stands for: named, or the
// role's own token where it names none (record.ClaimOrOwn under issue's project token), as a writer
// names a claim only where it is not that token (claimNamed).
func claimOf(issue record.Issue, role claim.Role, named claim.Token) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.ClaimOrOwn(project, issue.Key, role, named)
}

// claimWorks is whether the claim a fact of role on issue names (claimOf: named, else the role's
// own token) is the claim of the worker on role's step (Engine.workerClaim, read in tx): a fact of
// another claim of the role, two of which an issue can hold, is no fact of the step's worker. A
// reader that holds the fact's task reads claimWorksOn.
func (e *Engine) claimWorks(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role, named claim.Token) (bool, error) {
	of, err := claimOf(issue, role, named)
	if err != nil {
		return false, err
	}
	worker, err := e.workerClaim(ctx, tx, issue, role)
	return err == nil && worker == of, err
}

// claimWorksOn is claimWorks on s's task: whether the claim a fact of role names (claimOf) is the
// claim of the worker on role's step of s's task (ScopeWorker, over the issue's phases rows read in
// tx), so where two tasks each stand at a step of one role, a fact of one task's claim is no fact
// of the other task's worker.
func (e *Engine) claimWorksOn(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, named claim.Token) (bool, error) {
	of, err := claimOf(s.issue, role, named)
	if err != nil {
		return false, err
	}
	worker, err := e.scopeWorkerOf(ctx, tx, s, role, nil)
	return err == nil && worker == of, err
}

// claimTarget is one claim a request for every claim of an issue reaches: a stored claim by its
// token with its stored role, the token "" where it is that role's own (record.SuperviseClaimNamed),
// or the worker on a role's step that no stored claim is, for a claim that comes up after the read,
// named as a stored claim is.
type claimTarget struct {
	role  claim.Role
	token claim.Token
}

// claimTargets is every claim of issue a request for all of them reaches (everyClaim, and the
// linger's tree close, closeTreeRows), but except: each stored claim of issue
// (record.Store.IssueClaims), named by its token only where it is not its role's own, whether or
// not its agent ever reported a handoff — its architect among them, which admission starts with a
// root's tree and a child's first phase start starts for a child (StartFirstPhase). Two claims can
// hold one role (record.WorkerClaim), so a list of roles names no claim the issue holds twice and
// none of them once. except is the
// claims left out, none for none: the
// claims whose work goes on after a close, the claim of the worker on a merged child's checking
// role's step (Engine.checkRole), whose claim the check's own close retires (closeCheck), and the
// agent of a retro after the close (record.RunRetro.Agent), whose end retires it
// (finishRetroAfterClose).
//
// A claim can also come up after this read: a start already past its fences when the request's
// fact commits brings its claim up later, with no row of its own. So each role the issue can hold
// (record.IssueRoles: Legion's own and each role of the deployment that ran on it) whose worker
// claim (stepWorker) is neither empty, one of the stored claims, nor one of except is a target
// by that worker claim. Name it only where it is not the role's own token. The executor treats a
// request for a claim that does not exist as done.
func (e *Engine) claimTargets(ctx context.Context, tx pgx.Tx, issue record.Issue, except ...claim.Token) ([]claimTarget, error) {
	workers, err := e.workersOf(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	claims, err := e.store.IssueClaims(ctx, tx, workers.project, issue.Key)
	if err != nil {
		return nil, err
	}
	var targets []claimTarget
	// The excepted claims count as reached, so no row by role reaches them either.
	named := make(map[claim.Token]bool, len(claims)+len(except))
	for _, token := range except {
		named[token] = token != ""
	}
	for _, c := range claims {
		if named[c.Token] {
			continue
		}
		token, err := record.SuperviseClaimNamed(workers.project, issue.Key, c.Role, c.Token)
		if err != nil {
			return nil, fmt.Errorf("the claim %s of %s: %w", c.Token, issue.Key, err)
		}
		targets = append(targets, claimTarget{role: c.Role, token: token})
		named[c.Token] = true
	}
	for _, role := range record.IssueRoles(workers.rows) {
		worker, err := e.stepWorker(ctx, tx, issue, role, &workers)
		if err != nil {
			return nil, fmt.Errorf("the %s of %s: %w", role, issue.Key, err)
		}
		if worker != "" && !named[worker] {
			token, err := record.SuperviseClaimNamed(workers.project, issue.Key, role, worker)
			if err != nil {
				return nil, fmt.Errorf("the %s of %s: %w", role, issue.Key, err)
			}
			targets = append(targets, claimTarget{role: role, token: token})
		}
	}
	return targets, nil
}

// phaseRow is role's phases row of issue where its task stands (roleRowIn, record.RoleRowAt),
// stamped with the issue and the role, also where the record holds none: every caller that writes
// the row back writes the row the role's next entry raises, and a caller that only reads it reads
// the zero value of each field. issue is the record as the caller read it in tx.
func (e *Engine) phaseRow(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (record.PhaseRow, error) {
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return record.PhaseRow{}, err
	}
	return e.phaseRowOn(ctx, tx, s.issue, s.walk, role)
}

// phaseRowOn is phaseRow on w, the walk of issue's run as the caller holds it in tx, so a caller
// that read the walk reads it once.
func (e *Engine) phaseRowOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (record.PhaseRow, error) {
	row, _, _, err := e.stepRowOn(ctx, tx, issue, w, role)
	return row, err
}

// stepRowOn is phaseRowOn with the place of the row in the task and how it was found (stepRowIn),
// by which the step-worker fences name the worker of the row's step (stepWorkerOf).
func (e *Engine) stepRowOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (record.PhaseRow, record.TaskPlace, record.RowFound, error) {
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, record.TaskPlace{}, 0, err
	}
	row, place, found := stepRowIn(rows, issue, w, role)
	return row, place, found, nil
}

// phaseRowIn is phaseRowOn on rows, issue's phases rows as the caller read them in tx, so a caller
// that reads two rows, or the rows for something else too, reads them once.
func phaseRowIn(rows []record.PhaseRow, issue record.Issue, w Walk, role claim.Role) record.PhaseRow {
	row, _, _ := stepRowIn(rows, issue, w, role)
	return row
}

// stepRowIn is role's row among rows, issue's phases rows, where the task of w stands, with its
// place in the task and how it was found (roleRowIn), stamped with the issue and the role, also
// where the record holds none.
func stepRowIn(rows []record.PhaseRow, issue record.Issue, w Walk, role claim.Role) (record.PhaseRow, record.TaskPlace, record.RowFound) {
	row, place, found := roleRowIn(rows, issue, w, role)
	row.Issue, row.Role = issue.Key, role
	return row, place, found
}

// roleRowIn is role's row among rows, issue's phases rows, where the task of w, the walk of
// issue's run, stands, with its place in the task and how it was found (record.RoleRowAt): the one
// rule of the row every read and write of a role on a walk reads and every entry of a role raises.
// A walk with no plan rows reads no task, so each role reads its one row (record.RowNow).
func roleRowIn(rows []record.PhaseRow, issue record.Issue, w Walk, role claim.Role) (record.PhaseRow, record.TaskPlace, record.RowFound) {
	var task string
	if w.Stored {
		task = w.Task
	}
	return record.RoleRowAt(rows, role, task, w.Place, w.Steps, w.Merges, record.StandsAt(issue))
}

// workerClaim is the claim of the agent that works role's step of issue now, read from the issue's
// phases rows in tx under issue's project token (record.ReadWorkerClaim over the engine's store):
// what the engine tells a role's worker reaches that agent, a numbered agent of the role included.
// Where the role's row runs no step of the plan, it is the role's own token.
func (e *Engine) workerClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.ReadWorkerClaim(ctx, e.store, tx, project, issue.Key, role)
}

// rowWorker is the claim of the agent that works role's step, read from row, the one row of role
// the caller holds — the role's row now or the row an entry raises (enter), or the row where the
// task stands (phaseRowOn) — as record.WorkerClaimOfRow reads it: row.Claim where that row runs a
// step of the plan and names a claim of issue's project, the role's own token otherwise, so a row
// that runs a step but names none reads as the role's own claim's step rather than no worker's.
func rowWorker(issue record.Issue, role claim.Role, row record.PhaseRow) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.WorkerClaimOfRow(project, issue.Key, role, row)
}

// stepWorkerOf is the claim of the agent that works role's step at place of the task of w, the walk
// of issue's run, where roleRowIn found role's row there as row, found: record.StepWorkerAt under
// issue's project token, on w's steps.
func stepWorkerOf(issue record.Issue, w Walk, role claim.Role, row record.PhaseRow, place record.TaskPlace, found record.RowFound) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.StepWorkerAt(project, issue.Key, role, row, found, place, w.Steps)
}

// stepWorkers is one read of an issue's phases rows under its project token, what
// record.WorkerClaim reads of the issue: each reader that asks for the workers of several roles of
// one issue, or for a role's worker and its row, in one fact, reads the rows once under the fact
// lock (the ready of a claim, claimReady, hands its read to each reader of it).
type stepWorkers struct {
	issue   string
	project string
	rows    []record.PhaseRow
}

// workersOf reads issue's phases rows in tx (stepWorkers), failing as record.ReadWorkerClaim fails.
func (e *Engine) workersOf(ctx context.Context, tx pgx.Tx, issue record.Issue) (stepWorkers, error) {
	return readStepWorkers(ctx, e.store, tx, issue)
}

// readStepWorkers is Engine.workersOf through phases, for a reader with no engine (askAgain's
// from the daemon's executor, MergeForwardAskEnded).
func readStepWorkers(ctx context.Context, phases record.PhaseReader, tx pgx.Tx, issue record.Issue) (stepWorkers, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return stepWorkers{}, err
	}
	rows, err := phases.Phases(ctx, tx, issue.Key)
	if err != nil {
		return stepWorkers{}, fmt.Errorf("read the phases rows of %s: %w", issue.Key, err)
	}
	return stepWorkers{issue: issue.Key, project: project, rows: rows}, nil
}

// of is the claim of the worker on role's step (record.WorkerClaim over the rows read).
func (w stepWorkers) of(role claim.Role) (claim.Token, error) {
	return record.WorkerClaim(w.project, w.issue, role, w.rows)
}
