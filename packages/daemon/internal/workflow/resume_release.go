package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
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
	RetroWake bool
}

func (s OutOfWorkflowStart) Starts() bool { return s.Look != nil || s.RetroRun != 0 || s.RetroWake }

func OutOfWorkflowStartOf(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, token claim.Token, role claim.Role,
	now time.Time) (OutOfWorkflowStart, error) {
	open, err := records.OpenProductionChecksOfIssue(ctx, tx, issue.Key)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	run, architect, err := RetroWakeOf(ctx, records, tx, issue, token, now)
	if err != nil {
		return OutOfWorkflowStart{}, err
	}
	for i := len(open) - 1; i >= 0; i-- {
		if check := open[i]; check.Open() && check.LookOpen && check.Role == role {
			return OutOfWorkflowStart{Look: &check, RetroRun: run}, nil
		}
	}
	return OutOfWorkflowStart{RetroRun: run, RetroWake: architect}, nil
}

func LeftToTaskRestart(ctx context.Context, records record.Store, tx pgx.Tx, issue record.Issue, role claim.Role) (bool, error) {
	stopped, err := StoppedStepRole(ctx, records, tx, issue, "")
	return err == nil && stopped == role, err
}
