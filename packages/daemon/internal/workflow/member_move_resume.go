package workflow

import (
	"cmp"
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// resumeMovedMember restores work the source would otherwise hand over. The caller has already
// joined the issue to the running destination and decided that it may resume. A parked source
// gives up only its eligible merger; the rest of its claims stay paused.
func (e *Engine) resumeMovedMember(ctx context.Context, tx pgx.Tx, issue, root record.Issue, resumeKeptClaims bool) error {
	if !recordsSteps(issue) || record.OutOfWorkflow(issue.Status) || issue.Phase == phase.Admitted || issue.Phase == phase.AwaitingChildren {
		return nil
	}
	finished, err := e.phaseFinished(ctx, tx, issue)
	if err != nil {
		return err
	}
	if !resumeKeptClaims && (issue.Phase != phase.Merging || finished) {
		return nil
	}
	stored, err := e.store.Plan(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	open, err := e.store.OpenRuns(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	var workers []OpenStepWorker
	var keys []record.RoleRunKey
	if !finished {
		workers, err = OpenStepWorkers(issue, stored, nil, open)
		if err != nil {
			return err
		}
		for _, worker := range workers {
			if !resumeKeptClaims && (worker.Step.Role != claim.RoleMerger || worker.Step.Place.Kind != record.PlaceMerge) {
				continue
			}
			if worker.Run.Ref.Kind() == "" && worker.Scope.walk.Wait == record.StepWaitNone {
				keys = append(keys, record.RunKey(worker.Token, issue, worker.Step.Role))
			}
		}
	}
	var project string
	var kept []record.IssueClaim
	if resumeKeptClaims {
		project, err = claim.ProjectToken(issue.Project)
		if err != nil {
			return err
		}
		kept, err = e.store.IssueClaims(ctx, tx, project, issue.Key)
		if err != nil {
			return err
		}
		kept = slices.DeleteFunc(kept, func(other record.IssueClaim) bool {
			return claim.IsTreeArchitect(other.Role, issue.Key, issue.Tree) || slices.ContainsFunc(workers, func(worker OpenStepWorker) bool {
				return other.Token == worker.Token
			})
		})
		SortKeptClaims(kept)
		for _, other := range kept {
			keys = append(keys, record.RunKey(other.Token, issue, other.Role))
		}
	}
	runs, err := e.store.RoleRuns(ctx, tx, keys)
	if err != nil {
		return err
	}
	for token, run := range runs {
		// JoinTree repoints queued starts. A suspend of the source stops only a claim still in
		// that tree; it cannot cancel a destination start, even if its row is newer.
		run.Queued = slices.DeleteFunc(run.Queued, func(row record.QueuedSupervise) bool {
			return row.Request.Tree != issue.Tree
		})
		runs[token] = run
	}
	started := false
	for _, worker := range workers {
		run, eligible := runs[worker.Token]
		if !eligible || !StartFor(run, root, issue.GenerationOf("start", worker.Step.Role), worker.Step.Phase) {
			continue
		}
		started = true
		if held, err := e.StartPromotedWorker(ctx, tx, worker.Scope, worker.Step.Role, false, nil); err != nil || held {
			return err
		}
	}
	if !resumeKeptClaims {
		return nil
	}

	// The owner does not take a phase worker's task. Restore the acceptance run before
	// queuing the wake; ClaimReady will tell the architect the work of the new run.
	openedAcceptance := false
	if issue.Hold == nil && slices.ContainsFunc(issue.Running, func(step record.RunningStep) bool {
		return step.Phase == phase.Accepting && step.Role == claim.RoleArchitect && !step.Held
	}) {
		scopes := scopesOn(issue, stored)
		for _, scope := range scopes {
			step, ok := ownersAcceptance(scope)
			if !ok || slices.ContainsFunc(open, func(run record.Run) bool {
				return run.Ref.Generation() == issue.Generation && run.Ref.Place() == step.place
			}) {
				continue
			}
			if !started && !openedAcceptance && issue.Phase == phase.Accepting {
				if held, err := e.StopPromotedWorker(ctx, tx, issue, nil); err != nil || held {
					return err
				}
			}
			if len(scopes) == 1 {
				err = e.StartStepRecord(ctx, tx, issue)
			} else {
				// StartStepRecord would also open records for the other tasks of this plan.
				err = e.startNamedStep(ctx, tx, scope, step, taskPull{})
			}
			if err != nil {
				return err
			}
			openedAcceptance = true
		}
	}
	if len(kept) > 0 && openedAcceptance {
		if open, err = e.store.OpenRuns(ctx, tx, []string{issue.Key}); err != nil {
			return err
		}
	}
	for _, other := range kept {
		run := runs[other.Token]
		start, ok, err := KeptClaimStart(project, issue, root, other, run, open, nil)
		if err != nil {
			return err
		}
		if !ok || other.Role == claim.RoleArchitect && start.Phase != "" && queuedStartActs(run, actingStop(run, root), "") {
			// An already queued, unphased architect start also leads to ClaimReady.
			continue
		}
		if err := e.enqueue(ctx, tx, issue.Key, start); err != nil {
			return err
		}
	}
	return nil
}

// SortKeptClaims keeps built-in roles in claim.Roles order, then custom roles by name. Claims
// of the same role are ordered by token, including numbered claims of a built-in role.
func SortKeptClaims(kept []record.IssueClaim) {
	rank := func(role claim.Role) int {
		if i := slices.Index(claim.Roles, role); i >= 0 {
			return i
		}
		return len(claim.Roles)
	}
	slices.SortStableFunc(kept, func(x, y record.IssueClaim) int {
		return cmp.Or(cmp.Compare(rank(x.Role), rank(y.Role)), cmp.Compare(x.Role, y.Role), cmp.Compare(x.Token, y.Token))
	})
}

// KeptClaimStart prepares a taskless start of an existing claim that owns no promoted worker
// start. Only a claim that owns an open run at the member's current phase gets that phase as a
// fence. The caller decides which claims may resume and supplies the open runs after recording
// any replacement steps. A transfer does not carry a readmission.
func KeptClaimStart(project string, member, root record.Issue, kept record.IssueClaim, run record.RoleRun, open []record.Run, readmission *record.Readmission) (record.SuperviseRequest, bool, error) {
	if run.Claim == nil {
		return record.SuperviseRequest{}, false, nil
	}
	named, err := record.SuperviseClaimNamed(project, member.Key, kept.Role, kept.Token)
	if err != nil {
		return record.SuperviseRequest{}, false, err
	}
	start := record.SuperviseRequest{Op: "start", Tree: member.Tree, Role: kept.Role, Claim: named,
		Generation: member.GenerationOf("start", kept.Role), Readmission: readmission}
	start.Phase = standingRunPhase(open, member, kept.Token, start.Generation)
	return start, StartFor(run, root, start.Generation, start.Phase), nil
}

// standingRunPhase is the phase of the open run token owns at the member's current, unheld step,
// or empty if the claim has no such run. Another task may still run while this one is held.
func standingRunPhase(open []record.Run, member record.Issue, token claim.Token, generation uint64) phase.Phase {
	stands := record.StandsAt(member)
	if member.Phase != stands {
		return ""
	}
	for _, run := range open {
		if run.Claim != token || run.Ref.Generation() != generation {
			continue
		}
		if at, ok := run.Phase(); !ok || at != stands {
			continue
		}
		if slices.ContainsFunc(member.Running, func(step record.RunningStep) bool {
			return !step.Held && step.Place.StepPlace(step.Task) == run.Ref.Place()
		}) {
			return stands
		}
	}
	return ""
}
