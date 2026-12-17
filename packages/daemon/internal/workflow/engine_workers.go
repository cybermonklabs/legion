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

// OpenStepWorkers reads workers from the supplied open runs, never from a role's latest phase row.
func OpenStepWorkers(issue record.Issue, stored *record.StoredPlan, rows []record.PhaseRow, runs []record.Run) ([]OpenStepWorker, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	var workers []OpenStepWorker
	for _, step := range OpenStepsOf(issue) {
		s, err := scopeOfStepOn(issue, stored, step)
		if err != nil {
			return nil, err
		}
		run, open := record.RunOfStep(runs, issue.Key, step)
		var token claim.Token
		var row record.PhaseRow
		if open {
			s.run = run.Ref
			step.Role, step.RunsAsAgent = run.Role, tokenAgent(run.Claim)
			if at, ok := run.Phase(); ok {
				step.Phase = at
			}
			token, err = record.RunWorker(project, issue.Key, run.Role, run, true)
			row, _ = record.StepRowOf(rows, run.Role, run.Ref.Task().String(), run.Ref.Place().Place)
			row.Issue = issue.Key
		} else {
			token, err = placeClaim(s, s.workPhase())
			row = phaseRowIn(rows, issue, s.walk, step.Role)
		}
		if err != nil {
			return nil, err
		}
		if slices.ContainsFunc(workers, func(worker OpenStepWorker) bool { return worker.Token == token }) {
			continue
		}
		workers = append(workers, OpenStepWorker{Step: step, Scope: s, Run: run, Token: token, Row: row})
	}
	return workers, nil
}

// FixWorker is the worker of the fix that runs beside issue's steps (FixWorkerRuns,
// record.Issue.RunningFix): the scope of the fix's task at the fix's step, running and held
// nowhere, as the fix's start stands it (startFix), the claim of the agent that works that step
// there (the open run of that step where one is open, else the claim of the place, placeClaim),
// and that step's phases row, which names the fix's report even while the task stands at another
// step. found is false, with no error, where issue names no running fix or no task of its run
// holds that fix in state running. The ready (readyStepOf), the boot's resume
// (suspendedPhaseOwners) and admission's repair over phase workers (admit's phaseWorkersOf) read it
// beside the issue's open steps (OpenStepWorkers), in the caller's transaction.
func (e *Engine) FixWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, rows []record.PhaseRow) (OpenStepWorker, bool, error) {
	if !FixWorkerRuns(issue) {
		return OpenStepWorker{}, false, nil
	}
	w, fix, err := e.fixNamed(ctx, tx, issue, issue.RunningFix)
	if err != nil || fix == nil {
		return OpenStepWorker{}, false, err
	}
	s, err := e.scopeOf(ctx, tx, issue, w.Task)
	if err != nil {
		return OpenStepWorker{}, false, err
	}
	s.walk.Place = record.TaskPlace{Kind: record.PlaceStep, Position: fix.Place}
	s.walk.State, s.walk.Wait, s.walk.HoldReason = record.TaskRunning, record.StepWaitNone, ""
	planned := w.Steps[fix.Place-1]
	role := claim.Role(planned.Role)
	agent, runsAs := record.PlaceAgents(planned, true, role)
	step := record.RunningStep{Task: w.Task, Place: s.walk.Place, Role: role, Phase: s.workPhase(), Agent: agent, RunsAsAgent: runsAs}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return OpenStepWorker{}, false, err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return OpenStepWorker{}, false, err
	}
	var token claim.Token
	run, open := record.RunOfStep(runs, issue.Key, step)
	if open {
		s.run = run.Ref
		token, err = record.RunWorker(project, issue.Key, run.Role, run, true)
	} else {
		token, err = placeClaim(s, s.workPhase())
	}
	if err != nil {
		return OpenStepWorker{}, false, err
	}
	s.issue.Running = append(slices.Clone(s.issue.Running), step)
	return OpenStepWorker{Step: step, Scope: s, Run: run, Token: token, Row: phaseRowIn(rows, s.issue, s.walk, role)}, true, nil
}

func claimOf(issue record.Issue, role claim.Role, named claim.Token) (claim.Token, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	return record.ClaimOrOwn(project, issue.Key, role, named)
}

func (e *Engine) claimWorksOn(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role, named claim.Token) (bool, error) {
	of, err := claimOf(s.issue, role, named)
	if err != nil {
		return false, err
	}
	worker, err := e.taskWorkerOf(ctx, tx, s, role)
	return err == nil && worker == of, err
}

// OpenStepWorker keeps a step's task scope, stored run, worker and report row together.
// Run is zero only before the step's first run has been inserted.
type OpenStepWorker struct {
	Step  record.RunningStep
	Scope TaskScope
	Run   record.Run
	Token claim.Token
	Row   record.PhaseRow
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
// hold one role (a second agent of the role runs its step on its own numbered claim), so a list of
// roles names no claim the issue holds twice and none of them once. except is the claims left out,
// none for none: the claims whose work goes on after a close, the claim of the worker on a merged
// child's checking role's step (Engine.checkRole), whose claim the check's own close retires
// (closeCheck), and the agent of a retro after the close (record.RunRetro.Agent), whose end retires
// it (finishRetroAfterClose).
//
// A claim can also come up after this read: a start already past its fences when the request's
// fact commits brings its claim up later, with no row of its own. So each role the issue can hold
// (record.IssueRoles over its phases rows: Legion's own and each role of the deployment or plan
// that ran on it) reaches each of its worker claims (roleWorkers: the claim of each open run the
// role works, else the role's own) that is none of the stored claims and none of except, by that
// worker claim, named only where it is not the role's own token (record.SuperviseClaimNamed). An
// issue whose key names no claim (recordsSteps) has no worker claim. The executor treats a request
// for a claim that does not exist as done.
func (e *Engine) claimTargets(ctx context.Context, tx pgx.Tx, issue record.Issue, except ...claim.Token) ([]claimTarget, error) {
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return nil, err
	}
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return nil, err
	}
	claims, err := e.store.IssueClaims(ctx, tx, project, issue.Key)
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
		token, err := record.SuperviseClaimNamed(project, issue.Key, c.Role, c.Token)
		if err != nil {
			return nil, fmt.Errorf("the claim %s of %s: %w", c.Token, issue.Key, err)
		}
		targets = append(targets, claimTarget{role: c.Role, token: token})
		named[c.Token] = true
	}
	if !recordsSteps(issue) {
		return targets, nil
	}
	for _, role := range record.IssueRoles(rows) {
		// Every issue key of Dispatch's shape names a claim token for each of its roles
		// (claim.NewToken): a failure here is a record the daemon did not write. A role that works
		// no open run, a role whose step is over, is its own claim.
		workers, err := roleWorkers(project, issue.Key, role, runs)
		if err != nil {
			return nil, fmt.Errorf("the %s of %s: %w", role, issue.Key, err)
		}
		for _, worker := range workers {
			if named[worker] {
				continue
			}
			token, err := record.SuperviseClaimNamed(project, issue.Key, role, worker)
			if err != nil {
				return nil, fmt.Errorf("the %s of %s: %w", role, issue.Key, err)
			}
			targets = append(targets, claimTarget{role: role, token: token})
			named[worker] = true
		}
	}
	return targets, nil
}

// entryRunOn is the run whose start raised the entry role stands on where the task of w, the walk
// of issue's run, stands (entryRunIn), read in tx: a phase worker's entry is its run's, and this is
// the run every reader of the entry on a walk reads, beside the row it reads there (phaseRowOn).
func (e *Engine) entryRunOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (record.Run, error) {
	runs, err := e.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return record.Run{}, err
	}
	return entryRunIn(runs, issue, w, role), nil
}

// entryRunIn is entryRunOn on runs, issue's entry runs as the caller read them in tx
// (record.Store.EntryRuns): the run of role's place where w's task stands, by the rule of the row
// there (record.RunPlaceAt, the place roleRowIn's row runs), whose start raised that place's latest
// entry at issue's generation (record.EntryRunAt); for a walk with no plan rows, and a role the task
// gives no place, the role's run of its highest entry. The zero Run is a role that stands on no
// entry there.
func entryRunIn(runs []record.Run, issue record.Issue, w Walk, role claim.Role) record.Run {
	place, placed := w.runPlace(role)
	return record.EntryRunAt(runs, issue.Key, issue.Generation, role, place, placed)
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
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, err
	}
	return phaseRowIn(rows, issue, w, role), nil
}

// phaseRowIn is phaseRowOn on rows, issue's phases rows as the caller read them in tx, so a caller
// that reads two rows, or the rows for something else too, reads them once.
func phaseRowIn(rows []record.PhaseRow, issue record.Issue, w Walk, role claim.Role) record.PhaseRow {
	row, _, _ := roleRowIn(rows, w, role)
	row.Issue, row.Role = issue.Key, role
	return row
}

// roleRowIn is role's row among rows, the phases rows of the issue of w's run, where the task of w
// stands, with its place in the task and how it was found (record.RoleRowAt): the one rule of the
// row every read and write of a role on a walk reads and every entry of a role raises. The task
// stands in the phase its place derives (Walk.placePhase), read from its walk and never from the
// issue's copy of its phase. A walk with no plan rows reads no task, so each role reads its one row
// of no step (record.RowNow).
func roleRowIn(rows []record.PhaseRow, w Walk, role claim.Role) (record.PhaseRow, int, record.RowFound) {
	if at := w.joinedPlace(role); at > 0 {
		row, found := record.StepRowOf(rows, role, w.Task, at)
		return row, at, found
	}
	return record.RoleRowAt(rows, role, w.storedTask(), w.Place, w.Steps, w.Merges, w.placePhase())
}

// StepWorker is the claim of the agent that works step, a running step of issue
// (record.Issue.Running), read from runs, the open runs of issue as one read the caller made in its
// fact or pass gave them (record.Store.OpenRuns): the claim of the open run at step's place
// (record.RunOfStep), where it is a claim of project, the project's token (record.Run.ClaimOf). A
// keyed agent on a step of another role runs that step's run under the claim it started on its
// first. Where no run of the step is open, a merge GitHub made, which no agent runs, among them, or
// the run names another project's claim (a run of that project's issue on the database the two
// share, whose claim this daemon does not run), no run of this project's is the step's, and its
// worker is the role's own claim (claim.NewToken), the claim the role's start runs under. Of roles,
// claim.NewToken refuses only a name claim.IsRole refuses.
func StepWorker(project, issue string, step record.RunningStep, runs []record.Run) (claim.Token, error) {
	run, open := record.RunOfStep(runs, issue, step)
	return record.RunWorker(project, issue, step.Role, run, open)
}

// roleWorkers is the claim of each agent that works role's step of issue, read from runs, the open
// runs of issue as one read in this fact gave them (record.Store.OpenRuns): the claim of each open
// run role works (record.Run.Role), each once, in task, kind and place order, where it is a claim of
// project (record.Run.ClaimOf). Two tasks that each stand at a step of role run two runs, each on the
// claim of its own step's agent, so a role can have two workers. Where role works no open run of
// project's (the architect but at the owner's acceptance, a phase worker whose step is over or has
// not started, a role of a phase no step runs), its one worker is its own claim (claim.NewToken), the
// claim a start of the role runs under.
func roleWorkers(project, issue string, role claim.Role, runs []record.Run) ([]claim.Token, error) {
	var workers []claim.Token
	for _, run := range runs {
		if run.Ref.Issue() != issue || run.Role != role {
			continue
		}
		if token, ours := run.ClaimOf(project); ours && !slices.Contains(workers, token) {
			workers = append(workers, token)
		}
	}
	if len(workers) > 0 {
		return workers, nil
	}
	own, err := claim.NewToken(project, issue, role)
	if err != nil {
		return nil, err
	}
	return []claim.Token{own}, nil
}

// RoleWorker is the one claim that works role's step of issue (roleWorkers over runs, the issue's
// open runs), for a reader that names a role and no task: what the engine tells a role's worker
// reaches that agent, a keyed agent on a step of another role included. Where role works open runs
// of issue on two claims, the steps of two tasks, it refuses, naming both, rather than pick one
// task's worker: such a reader names the task's step (StepWorker, taskWorker) instead.
func RoleWorker(project, issue string, role claim.Role, runs []record.Run) (claim.Token, error) {
	workers, err := roleWorkers(project, issue, role, runs)
	if err != nil {
		return "", err
	}
	if len(workers) > 1 {
		return "", fmt.Errorf("the %s of %s works open runs on %d claims (%s and %s), so name the task whose worker is meant",
			role, issue, len(workers), workers[0], workers[1])
	}
	return workers[0], nil
}

// taskLastWorker is the claim of the agent that works role's step of task of issue now or worked it
// last at the issue's generation: the claim of the run record.Store.LastRunOfRole reads there, where
// it is a claim of the issue's project (record.RunWorker); else the role's own claim. A retro of no
// phase is run by the agent that worked its role's step on its own task, a step that is over by
// then (retroAgent), so the role's open run alone would miss a keyed agent's claim there, and the
// run of another task's step is never it. An issue whose key names no claim (recordsSteps) has no
// worker: "".
func (e *Engine) taskLastWorker(ctx context.Context, tx pgx.Tx, issue record.Issue, task string, role claim.Role) (claim.Token, error) {
	if !recordsSteps(issue) {
		return "", nil
	}
	project, err := claim.ProjectToken(issue.Project)
	if err != nil {
		return "", err
	}
	run, found, err := e.store.LastRunOfRole(ctx, tx, issue.Key, issue.Generation, task, role)
	if err != nil {
		return "", err
	}
	return record.RunWorker(project, issue.Key, role, run, found)
}

// latestStepWorker keeps a latest run's claim at this generation, or derives the claim the
// selected plan step will start under. fallbackRole is the step's role, not necessarily its
// consumer's role (the retro uses an earlier implementation step).
func latestStepWorker(project string, issue record.Issue, fallbackRole claim.Role, step record.PlanStep, run record.Run, ran bool) (claim.Token, error) {
	if ran && run.Ref.Generation() == issue.Generation {
		if worker, ours := run.ClaimOf(project); ours {
			return worker, nil
		}
	}
	return record.StepRunClaim(issue.Project, issue.Key, fallbackRole, step, true)
}

// taskWorker is the claim of the worker on role's step of s's task, read from runs, the issue's
// open runs as the caller read them in tx: the claim of the open run of that task that role works
// (record.Run.Role, at any place of the task), where it names a claim of the issue's project
// (record.RunWorker); else the role's own claim (claim.NewToken), as RoleWorker answers a role that works
// no open run. So where two tasks each stand at a step of one role, each names the claim of its
// own step's run, a second agent's numbered claim among them, and a start written after its entry
// opened the step's run names that run's claim.
func taskWorker(s TaskScope, role claim.Role, runs []record.Run) (claim.Token, error) {
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return "", err
	}
	return taskWorkerIn(project, s, role, runs)
}

// taskWorkerIn is taskWorker with the project's token already normalized.
func taskWorkerIn(project string, s TaskScope, role claim.Role, runs []record.Run) (claim.Token, error) {
	for _, run := range runs {
		if run.Ref.Issue() == s.issue.Key && run.Ref.Place().Task == s.walk.Task && run.Role == role {
			return record.RunWorker(project, s.issue.Key, role, run, true)
		}
	}
	return record.RunWorker(project, s.issue.Key, role, record.Run{}, false)
}

// taskWorkerOf is taskWorker over the issue's open runs read in tx, for a reader that reads no
// other run of the issue.
func (e *Engine) taskWorkerOf(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) (claim.Token, error) {
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return "", err
	}
	return taskWorker(s, role, runs)
}

// taskWorkerNamed is the claim a supervise row for the worker on role's step of s's task names
// (record.SuperviseClaimNamed of taskWorkerOf): none for the role's own token, and none where the
// issue records no steps (recordsSteps). The executor reads a row that names none as the role's
// own token (record.SuperviseRequest.ClaimOf).
func (e *Engine) taskWorkerNamed(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) (claim.Token, error) {
	if !recordsSteps(s.issue) {
		return "", nil
	}
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return "", err
	}
	return taskWorkerNamedIn(s, role, runs)
}

// taskWorkerNamedIn names the selected task's worker from an already-read open-run snapshot.
func taskWorkerNamedIn(s TaskScope, role claim.Role, runs []record.Run) (claim.Token, error) {
	if !recordsSteps(s.issue) {
		return "", nil
	}
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return "", err
	}
	worker, err := taskWorkerIn(project, s, role, runs)
	if err != nil {
		return "", err
	}
	return record.SuperviseClaimNamed(project, s.issue.Key, role, worker)
}

// entryWorker is the claim of the worker on role's step where s's task stands, for a fence that
// holds a fact of that role to its worker: the claim of entry, the run whose start raised the entry
// the role stands on there (entryRunIn), where it is a run of the issue's generation and names a
// claim of the issue's project (record.Run.ClaimOf); and, for a step no run of which has started
// at that generation, the claim its start will run it on (record.StepRunClaim, the start's own
// rule) at role's own place where the task stands (record.RunPlaceAt, the place entryRunIn reads),
// so a role whose step the task has left is held to its own step's worker, never to the claim of
// the step the task stands at now; the role's own token where the task gives the role no place.
// Before a new generation's first raise of the role, entryRunIn answers the role's run of an
// earlier generation, the number that raise rises above, whose claim works nothing now.
func entryWorker(s TaskScope, role claim.Role, entry record.Run) (claim.Token, error) {
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return "", err
	}
	if place, ok := s.walk.runPlace(role); ok && place.Kind == record.PlaceRetro && ownersRetro(s.walk) {
		if entry.Ref.Generation() == s.issue.Generation {
			if worker, ours := entry.ClaimOf(project); ours {
				return worker, nil
			}
		}
		return record.OwnerClaim(s.issue)
	}
	return record.EntryWorker(project, s.issue.Key, s.issue.Generation, role, entry, func() (record.PlanStep, bool) {
		w := s.walk
		place, placed := w.runPlace(role)
		if !placed {
			return record.PlanStep{}, false
		}
		return w.stepAt(place.TaskPlace())
	})
}
