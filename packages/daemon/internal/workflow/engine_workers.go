package workflow

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) everyClaim(ctx context.Context, tx pgx.Tx, issue record.Issue, op record.SuperviseOp, cutsTurn bool, reason string, except ...claim.Token) error {
	return e.superviseIssueClaims(ctx, tx, issue, record.SuperviseRequest{Op: op, Reason: reason, CutsTurn: cutsTurn}, false, except...)
}

func (e *Engine) superviseIssueClaims(ctx context.Context, tx pgx.Tx, issue record.Issue, request record.SuperviseRequest, fenceStarts bool, except ...claim.Token) error {
	targets, err := e.claimTargets(ctx, tx, issue, except...)
	if err != nil {
		return err
	}
	request.Tree, request.Generation = issue.Tree, issue.Generation
	for _, target := range targets {
		request.Role, request.Claim = target.role, target.token
		fenced := fenceStarts && target.stored != ""
		backlog := request.Op == "end_session" && request.Release && stagefault.QueuingBacklogStop(ctx, issue.Key)
		if !fenced && !backlog {
			if err := e.enqueue(ctx, tx, issue.Key, request); err != nil {
				return err
			}
			continue
		}
		row, err := record.NewOutboxRow(issue.Key, request, e.now())
		if err != nil {
			return err
		}
		enqueue := func() (int64, error) {
			id, err := e.store.EnqueueID(ctx, tx, row)
			if err == nil && backlog {
				stagefault.BindBacklogStop(ctx, issue.Key, id)
			}
			return id, err
		}
		if fenced {
			err = store.QueueClaimStop(ctx, tx, target.stored, enqueue)
		} else {
			_, err = enqueue()
		}
		if err != nil {
			return err
		}
	}
	return nil
}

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

type OpenStepWorker struct {
	Step  record.RunningStep
	Scope TaskScope
	Run   record.Run
	Token claim.Token
	Row   record.PhaseRow
}

type claimTarget struct {
	role   claim.Role
	token  claim.Token
	stored claim.Token
}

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
		targets = append(targets, claimTarget{role: c.Role, token: token, stored: c.Token})
		named[c.Token] = true
	}
	if !recordsSteps(issue) {
		return targets, nil
	}
	for _, role := range record.IssueRoles(rows) {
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

func (e *Engine) entryRunOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (record.Run, error) {
	runs, err := e.store.EntryRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return record.Run{}, err
	}
	return entryRunIn(runs, issue, w, role), nil
}

func entryRunIn(runs []record.Run, issue record.Issue, w Walk, role claim.Role) record.Run {
	place, placed := w.runPlace(role)
	return record.EntryRunAt(runs, issue.Key, issue.Generation, role, place, placed)
}

func (e *Engine) phaseRow(ctx context.Context, tx pgx.Tx, issue record.Issue, role claim.Role) (record.PhaseRow, error) {
	s, err := e.standingScope(ctx, tx, issue)
	if err != nil {
		return record.PhaseRow{}, err
	}
	return e.phaseRowOn(ctx, tx, s.issue, s.walk, role)
}

func (e *Engine) phaseRowOn(ctx context.Context, tx pgx.Tx, issue record.Issue, w Walk, role claim.Role) (record.PhaseRow, error) {
	rows, err := e.store.Phases(ctx, tx, issue.Key)
	if err != nil {
		return record.PhaseRow{}, err
	}
	return phaseRowIn(rows, issue, w, role), nil
}

func phaseRowIn(rows []record.PhaseRow, issue record.Issue, w Walk, role claim.Role) record.PhaseRow {
	row, _, _ := roleRowIn(rows, w, role)
	row.Issue, row.Role = issue.Key, role
	return row
}

func roleRowIn(rows []record.PhaseRow, w Walk, role claim.Role) (record.PhaseRow, int, record.RowFound) {
	if at := w.joinedPlace(role); at > 0 {
		row, found := record.StepRowOf(rows, role, w.Task, at)
		return row, at, found
	}
	return record.RoleRowAt(rows, role, w.storedTask(), w.Place, w.Steps, w.Merges, w.placePhase())
}

func StepWorker(project, issue string, step record.RunningStep, runs []record.Run) (claim.Token, error) {
	run, open := record.RunOfStep(runs, issue, step)
	return record.RunWorker(project, issue, step.Role, run, open)
}

func WorksItsRolesStep(c supervise.Claim, issue record.Issue, step record.RunningStep, runs []record.Run) bool {
	run, ran := record.RunOfStep(runs, issue.Key, step)
	if ran && run.Ref.Generation() != issue.Generation {
		ran = false
	}
	worker, err := record.RunWorker(c.Project, c.Issue, step.Role, run, ran)
	return err == nil && worker == c.Token
}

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

func latestStepWorker(project string, issue record.Issue, fallbackRole claim.Role, step record.PlanStep, run record.Run, ran bool) (claim.Token, error) {
	if ran && run.Ref.Generation() == issue.Generation {
		if worker, ours := run.ClaimOf(project); ours {
			return worker, nil
		}
	}
	return record.StepRunClaim(issue.Project, issue.Key, fallbackRole, step, true)
}

func taskWorker(s TaskScope, role claim.Role, runs []record.Run) (claim.Token, error) {
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return "", err
	}
	return taskWorkerIn(project, s, role, runs)
}

func taskWorkerIn(project string, s TaskScope, role claim.Role, runs []record.Run) (claim.Token, error) {
	for _, run := range runs {
		if run.Ref.Issue() == s.issue.Key && run.Ref.Place().Task == s.walk.Task && run.Role == role {
			return record.RunWorker(project, s.issue.Key, role, run, true)
		}
	}
	return record.RunWorker(project, s.issue.Key, role, record.Run{}, false)
}

func (e *Engine) taskWorkerOf(ctx context.Context, tx pgx.Tx, s TaskScope, role claim.Role) (claim.Token, error) {
	runs, err := e.store.OpenRuns(ctx, tx, []string{s.issue.Key})
	if err != nil {
		return "", err
	}
	return taskWorker(s, role, runs)
}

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

func entryWorker(s TaskScope, role claim.Role, entry record.Run) (claim.Token, error) {
	project, err := claim.ProjectToken(s.issue.Project)
	if err != nil {
		return "", err
	}
	if entry.Role != role {
		entry = record.Run{}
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
