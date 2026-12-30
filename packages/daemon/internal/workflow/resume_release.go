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
		if !run.Claim.ProjectReleased() || run.Claim.StopHolds() {
			continue
		}
		root := roots[key.Token()]
		start := record.ReleaseStoppedStart(root.Tree, claim.RoleArchitect, "", root.GenerationOf("start", claim.RoleArchitect))
		if run.Claim.Session != "" && run.Claim.Launch != 0 {
			start.ReleaseGeneration = run.Claim.Launch
		} else if !record.HeldAcceptanceArchitect(root, claim.RoleArchitect) {
			continue
		}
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
