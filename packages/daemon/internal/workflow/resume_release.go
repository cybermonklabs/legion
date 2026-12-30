package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) resumeReleasedArchitects(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	released, err := e.store.ProjectReleasedClaims(ctx, tx, project)
	if err != nil || len(released) == 0 {
		return err
	}
	stopped := make(map[claim.Token]bool, len(released))
	for _, c := range released {
		stopped[c.Token] = true
	}
	var keys []record.RoleRunKey
	roots := make(map[claim.Token]record.Issue)
	for _, root := range owners.issues {
		if _, runs := owners.running[root.Key]; !runs || root.Project != e.cfg.Project || !record.InWorkflow(root) || root.StoppedBy != "" {
			continue
		}
		token, err := record.OwnerClaim(root)
		if err != nil {
			return err
		}
		if !stopped[token] {
			continue
		}
		if e.cfg.BootRelaunches != nil && e.cfg.BootRelaunches(token) {
			continue
		}
		roots[token] = root
		keys = append(keys, record.RunKey(token, root, claim.RoleArchitect).AllStartGenerations())
	}
	if len(keys) == 0 {
		return nil
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, key := range keys {
		run := runs[key.Token()]
		root := roots[key.Token()]
		if !BootRestartsReleasedArchitect(root, true, run.Claim) {
			continue
		}
		start := record.ReleaseRestart(root.Key, root.Tree, claim.RoleArchitect, "", root.GenerationOf("start", claim.RoleArchitect),
			run.Claim.ReleaseGeneration())
		held, err := store.TaskClaimHeldTx(ctx, tx, key.Token())
		if err != nil {
			return err
		}
		if held {
			continue
		}
		if slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
			restart := start
			restart.Claim, restart.Generation = queued.Request.Claim, queued.Request.Generation
			return queued.ID > run.Claim.StoppedStartRow && queued.ID >= run.Claim.LastStartRow &&
				(queued.Request == restart || queued.Request.ReleaseGeneration == 0 &&
					(queued.Request.BareRootRestart(root.Key) || queued.Request.CanStartReleasedAcceptanceArchitect(root)))
		}) {
			continue
		}
		if err := e.enqueue(ctx, tx, root.Key, start); err != nil {
			return err
		}
	}
	return nil
}

type releasedOutOfWorkflow struct {
	held  record.SuspendedClaim
	issue record.Issue
	out   OutOfWorkflowStart
}

func (e *Engine) resumeReleasedOutOfWorkflow(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	stopped, err := e.store.ProjectReleasedClaims(ctx, tx, project)
	if err != nil || len(stopped) == 0 {
		return err
	}
	byKey := make(map[string]record.Issue, len(owners.issues))
	for _, issue := range owners.issues {
		byKey[issue.Key] = issue
	}
	var candidates []releasedOutOfWorkflow
	var keys []record.RoleRunKey
	for _, held := range stopped {
		issue, ok := byKey[held.Issue]
		if !ok || issue.Project != e.cfg.Project || record.InWorkflow(issue) {
			continue
		}
		if e.cfg.BootRelaunches != nil && e.cfg.BootRelaunches(held.Token) {
			continue
		}
		out, err := OutOfWorkflowStartOf(ctx, e.store, tx, issue, held.Token, held.Role, e.now())
		if err != nil {
			return err
		}
		if !out.Starts() {
			continue
		}
		candidates = append(candidates, releasedOutOfWorkflow{held: held, issue: issue, out: out})
		keys = append(keys, record.RunKey(held.Token, issue, held.Role))
	}
	if len(candidates) == 0 {
		return nil
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
	for _, stopped := range candidates {
		run := releasedClaimRun(runs[stopped.held.Token], project, stopped.issue.Key, stopped.held.Token)
		if !run.Claim.ProjectReleased() || run.Claim.StopHolds() {
			continue
		}
		if stopped.out.Look != nil {
			if err := e.startReleasedLook(ctx, tx, project, stopped, run); err != nil {
				return err
			}
		}
		if stopped.out.RetroRun != 0 {
			if err := e.startReleasedRetro(ctx, tx, project, stopped, run); err != nil {
				return err
			}
		}
		if stopped.out.RetroWake {
			if err := e.startReleasedRetroWake(ctx, tx, stopped, run); err != nil {
				return err
			}
		}
	}
	return nil
}

func releasedClaimRun(run record.RoleRun, project, issue string, token claim.Token) record.RoleRun {
	var stop int64
	if run.Claim != nil {
		stop = run.Claim.StoppedStartRow
	}
	queued := make([]record.QueuedSupervise, 0, len(run.Queued))
	for _, q := range run.Queued {
		if of, err := q.Request.ClaimOf(project, issue); err == nil && of == token && q.ID > stop {
			queued = append(queued, q)
		}
	}
	run.Queued = queued
	return run
}

func (e *Engine) startReleasedLook(ctx context.Context, tx pgx.Tx, project string, stopped releasedOutOfWorkflow, run record.RoleRun) error {
	issue, check := stopped.issue, *stopped.out.Look
	for _, queued := range run.Queued {
		look := supervise.CheckLook{Look: queued.Request.CheckLook, OpenedAt: queued.Request.CheckOpenedAt}
		if queued.Request.Op == "start" && record.LookHolds(&issue, &check, stopped.held.Role, look, queued.Request.LookID) {
			return nil
		}
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, check.Role, stopped.held.Token)
	if err != nil {
		return err
	}
	start := record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: check.Role, Generation: issue.GenerationOf("start", check.Role),
		CheckLook: check.Looks, CheckOpenedAt: check.OpenedAt, LookID: check.CurrentLookID()}
	if start.LookID == "" {
		if start, _, err = e.reissuedLookStart(ctx, tx, issue, &check); err != nil {
			return err
		}
	}
	start.Claim, start.RuleResume = named, true
	if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped on the production check look it was in",
		"issue", issue.Key, "role", check.Role, "look", check.Looks, "lookReissue", start.LookReissue)
	return nil
}

func (e *Engine) startReleasedRetro(ctx context.Context, tx pgx.Tx, project string, stopped releasedOutOfWorkflow, run record.RoleRun) error {
	issue, role, retro, task := stopped.issue, stopped.held.Role, stopped.out.RetroRun, stopped.out.RetroTask
	for _, queued := range run.Queued {
		if queued.Request.Op == "start" && queued.Request.RetroRun == retro && queued.Request.PlanTask == task {
			return nil
		}
	}
	named, err := record.SuperviseClaimNamed(project, issue.Key, role, stopped.held.Token)
	if err != nil {
		return err
	}
	if err := e.enqueue(ctx, tx, issue.Key, record.SuperviseRequest{Op: "start", Tree: issue.Tree, Role: role, Claim: named,
		Generation: issue.Generation, RetroRun: retro, PlanTask: task, RuleResume: true}); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped on the retro after a close it was the agent of",
		"issue", issue.Key, "role", role, "run", retro, "task", task)
	return nil
}

func (e *Engine) startReleasedRetroWake(ctx context.Context, tx pgx.Tx, stopped releasedOutOfWorkflow, run record.RoleRun) error {
	if retroWakeQueued(run) {
		return nil
	}
	root, token := stopped.issue, string(stopped.held.Token)
	wake := wakeRow(root, claim.RoleArchitect, pods.WakeRoleMessage, token, "")
	wake.RetroWake, wake.RuleResume = true, true
	if err := e.enqueue(ctx, tx, root.Key, wake); err != nil {
		return err
	}
	e.logOnCommit(ctx, "workflow: the boot starts a closed tree's root architect the project release stopped while its tree takes a retro's wake",
		"tree", root.Key, "architect", token)
	return nil
}

// ReleasedArchitectMayStart is what any start of a root architect a project release stopped needs, whether the boot
// restarts it or native task custody's roster starts it in the boot's place (store.TaskClaimHeldTx): its tree runs in
// the workflow, no stop of the root holds it, and the claim is still as the release left it.
func ReleasedArchitectMayStart(root record.Issue, runs bool, c *record.RoleClaim) bool {
	return runs && record.InWorkflow(root) && root.StoppedBy == "" && c.ProjectReleased()
}

// BootRestartsReleasedArchitect is the boot's decision for a root architect a project release stopped that native task
// custody does not hold: the boot restarts it where it may start, no stop of the claim holds it, and it kept the process
// of its session or holds a task stopped at its acceptance. resumeReleasedArchitects and the release's forecast of the
// next boot both decide by it.
func BootRestartsReleasedArchitect(root record.Issue, runs bool, c *record.RoleClaim) bool {
	return ReleasedArchitectMayStart(root, runs, c) && !c.StopHolds() &&
		(c.ReleaseGeneration() != 0 || record.HeldAcceptanceArchitect(root, claim.RoleArchitect))
}

type OutOfWorkflowStart struct {
	Look      *record.ProductionCheck
	RetroRun  uint64
	RetroTask string
	RetroWake bool
}

func (s OutOfWorkflowStart) Starts() bool { return s.Look != nil || s.RetroRun != 0 || s.RetroWake }

func OutOfWorkflowStartOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, role claim.Role,
	now time.Time) (OutOfWorkflowStart, error) {
	open, err := records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	retro, architect, err := RetroWakeOf(ctx, records, tx, issue, token, now)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	out := OutOfWorkflowStart{RetroWake: architect}
	if retro != nil {
		out.RetroRun, out.RetroTask = retro.Generation, retro.Task
	}
	looks := record.CheckerStartsIn(issue)
	for i := len(open) - 1; looks && i >= 0; i-- {
		check := open[i]
		if !check.Open() || !check.LookOpen || check.Role != role || !check.CanRunIn(issue) {
			continue
		}
		worker, err := checkWorker(ctx, records, tx, issue, check)
		if err != nil {
			return OutOfWorkflowStart{}, err
		}
		if worker == token {
			out.Look, out.RetroWake = &check, false
			return out, nil
		}
	}
	return out, nil
}

func LeftToTaskRestart(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	stopped, err := StoppedStepRole(ctx, records, tx, issue, "")
	return err == nil && stopped == role, err
}
