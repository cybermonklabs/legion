package workflow

import (
	"context"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// resumeReleasedInWorkflow keeps the promise a project release's line makes for a claim it stopped on
// an issue of the workflow whose tree runs (bootStarts, from the release's bootLeaves): the next boot
// starts it. A claim the outbox holds a start of gets it from that start, and the boot's own relaunch
// and the acceptance architect's start take theirs; any other such claim would stay queued. The boot
// gives a claim that owns its issue's phase that phase's resume task, and any other its release start.
func (e *Engine) resumeReleasedInWorkflow(ctx context.Context, tx pgx.Tx, owners phaseOwners) error {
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
		return nil
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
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
		if owner, ok := owned[c.Token]; false && ok {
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
