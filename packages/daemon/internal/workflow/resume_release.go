package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) resumeReleasedAcceptanceArchitects(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
	var keys []record.RoleRunKey
	roots := make(map[claim.Token]record.Issue)
	for _, root := range owners.issues {
		if _, runs := owners.running[root.Key]; !runs || root.Project != e.cfg.Project || !record.InWorkflow(root) ||
			!record.HeldAcceptanceArchitect(root, claim.RoleArchitect) {
			continue
		}
		token, err := record.OwnerClaim(root)
		if err != nil {
			return err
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
		if !run.Claim.ProjectReleased() || run.Claim.StopHolds() {
			continue
		}
		root := roots[key.Token()]
		if slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
			return queued.ID > run.Claim.StoppedStartRow && queued.Request.CanStartReleasedAcceptanceArchitect(root)
		}) {
			continue
		}
		start := record.ReleaseStoppedStart(root.Tree, claim.RoleArchitect, "", root.GenerationOf("start", claim.RoleArchitect))
		if err := e.enqueue(ctx, tx, root.Key, start); err != nil {
			return err
		}
	}
	return nil
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
type releasedOutOfWorkflow struct {
	held  record.SuspendedClaim
	issue record.Issue
	out   OutOfWorkflowStart
}

func (e *Engine) resumeReleasedOutOfWorkflow(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
=======
// resumeReleasedInWorkflow keeps the promise a project release's line makes for a claim it stopped on
// an issue of the workflow whose tree runs (bootStarts, from the release's bootLeaves): the next boot
// starts it. A claim the outbox holds a start of gets it from that start, and the boot's own relaunch
// and the acceptance architect's start take theirs; any other such claim would stay queued. The boot
// gives a claim that owns its issue's phase that phase's resume task, and any other its release start.
func (e *Engine) resumeReleasedInWorkflow(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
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
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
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
		out, err := OutOfWorkflowStartOf(ctx, e.store, tx, issue, held.Token, e.now())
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
=======
	owned := make(map[claim.Token]queuedOwner, len(owners.queued))
	for _, owner := range owners.queued {
		owned[owner.token] = owner
	}
	var keys []record.RoleRunKey
	held := make(map[claim.Token]record.SuspendedClaim, len(stopped))
	for _, c := range stopped {
		issue, ok := byKey[c.Issue]
		if !ok || issue.Project != e.cfg.Project || !record.InWorkflow(issue) || record.HeldAcceptanceArchitect(issue, c.Role) {
			continue
		}
		if _, runs := owners.running[issue.Tree]; !runs {
			continue
		}
		if e.cfg.BootRelaunches != nil && e.cfg.BootRelaunches(c.Token) {
			continue
		}
		left, err := LeftToTaskRestart(ctx, e.store, tx, issue, c.Role)
		if err != nil {
			return err
		}
		if left {
			continue
		}
		held[c.Token] = c
		keys = append(keys, record.RunKey(c.Token, issue, c.Role).AllStartGenerations())
	}
	if len(keys) == 0 {
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
		return nil
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
	for _, stopped := range candidates {
		run := releasedClaimRun(runs[stopped.held.Token], project, stopped.issue.Key, stopped.held.Token)
		if !run.Claim.ProjectReleased() || run.Claim.StopHolds() {
			continue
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
=======
	for _, key := range keys {
		c, run := held[key.Token()], runs[key.Token()]
		if run.Claim == nil || !run.Claim.ProjectReleased() || run.Claim.StopHolds() {
			continue
		}
		issue := byKey[c.Issue]
		if slices.ContainsFunc(run.Queued, func(queued record.QueuedSupervise) bool {
			of, err := queued.Request.ClaimOf(project, issue.Key)
			return queued.Request.Op == "start" && err == nil && of == c.Token
		}) {
			continue
		}
		if owner, ok := owned[c.Token]; ok {
			entry, err := e.entryRunOn(ctx, tx, owner.scope.issue, owner.scope.walk, owner.role)
			if err != nil {
				return err
			}
			behind, err := e.startQueuedOwner(ctx, tx, owner, entry)
			if err != nil {
				return err
			}
			if behind {
				e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped that owns its issue's phase and stands behind its entry, with that entry's work",
					"issue", issue.Key, "role", owner.role, "phase", owner.scope.at(), "entry", entry.Entry.Entry, "claim", c.Token)
				continue
			}
			e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped that owns its issue's phase, with that phase's resume task",
				"issue", issue.Key, "role", owner.role, "phase", owner.scope.at(), "claim", c.Token)
			continue
		}
		named, err := record.SuperviseClaimNamed(project, issue.Key, c.Role, c.Token)
		if err != nil {
			return err
		}
		if err := e.enqueue(ctx, tx, issue.Key, record.ReleaseStoppedStart(issue.Tree, c.Role, named, issue.GenerationOf("start", c.Role))); err != nil {
			return err
		}
		e.logOnCommit(ctx, "workflow: the boot starts a claim the project release stopped on an issue of the workflow, which the outbox held no start of",
			"issue", issue.Key, "role", c.Role, "claim", c.Token)
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
	}
	return nil
}

<<<<<<< 0152a704ee1055a545bca5779cc4a86a78a5b382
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

=======
>>>>>>> e5d8dccdcf320574846ba7bbc2aff0b1897cad31
type OutOfWorkflowStart struct {
	RetroRun  uint64
	RetroTask string
	RetroWake bool
}

func (s OutOfWorkflowStart) Starts() bool { return s.RetroRun != 0 || s.RetroWake }

func OutOfWorkflowStartOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token,
	now time.Time) (OutOfWorkflowStart, error) {
	retro, architect, err := RetroWakeOf(ctx, records, tx, issue, token, now)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	out := OutOfWorkflowStart{RetroWake: architect}
	if retro != nil {
		out.RetroRun, out.RetroTask = retro.Generation, retro.Task
	}
	return out, nil
}

func LeftToTaskRestart(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	stopped, err := StoppedStepRole(ctx, records, tx, issue, "")
	return err == nil && stopped == role, err
}
