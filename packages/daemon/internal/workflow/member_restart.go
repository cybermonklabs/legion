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

type memberRestartMode uint8

const (
	promoteMember memberRestartMode = iota
	moveMember
	moveMerger
)

// MemberRestart keeps a member's start candidates from the same record read the
// promotion uses to batch role runs. A move reads the same inputs in its own tree.
type MemberRestart struct {
	project  string
	mode     memberRestartMode
	plan     *record.StoredPlan
	open     []record.Run
	workers  []OpenStepWorker
	kept     []record.IssueClaim
	finished bool
}

func (e *Engine) PrepareMemberRestart(ctx context.Context, tx pgx.Tx, member record.Issue,
	stored *record.StoredPlan, rows []record.PhaseRow, open []record.Run,
) (MemberRestart, error) {
	return e.prepareMemberRestart(ctx, tx, member, stored, rows, open, promoteMember)
}

func (e *Engine) prepareMemberRestart(ctx context.Context, tx pgx.Tx, member record.Issue,
	stored *record.StoredPlan, rows []record.PhaseRow, open []record.Run, mode memberRestartMode,
) (MemberRestart, error) {
	restart := MemberRestart{mode: mode, plan: stored, open: open}
	finished, err := e.phaseFinished(ctx, tx, member)
	if err != nil {
		return MemberRestart{}, err
	}
	restart.finished = finished
	if !finished {
		restart.workers, err = OpenStepWorkers(member, stored, rows, open)
		if err != nil {
			return MemberRestart{}, err
		}
	}
	if mode == moveMerger {
		return restart, nil
	}
	project, err := claim.ProjectToken(member.Project)
	if err != nil {
		return MemberRestart{}, err
	}
	restart.project = project
	claims, err := e.store.IssueClaims(ctx, tx, project, member.Key)
	if err != nil {
		return MemberRestart{}, err
	}
	restart.kept = slices.DeleteFunc(claims, func(kept record.IssueClaim) bool {
		return claim.IsTreeArchitect(kept.Role, member.Key, member.Tree) ||
			slices.ContainsFunc(restart.workers, func(worker OpenStepWorker) bool { return worker.Token == kept.Token })
	})
	sortKeptClaims(restart.kept)
	return restart, nil
}

func (r MemberRestart) wantsWorker(worker OpenStepWorker) bool {
	return worker.Scope.walk.Wait == record.StepWaitNone &&
		(r.mode == promoteMember || worker.Run.Ref.Kind() == "") &&
		(r.mode != moveMerger || worker.Step.Role == claim.RoleMerger && worker.Step.Place.Kind == record.PlaceMerge)
}

// RoleRunKeys appends the roles the restart can act on, for the caller's batch read.
func (r MemberRestart) RoleRunKeys(keys []record.RoleRunKey, member record.Issue) []record.RoleRunKey {
	for _, worker := range r.workers {
		if r.wantsWorker(worker) {
			keys = append(keys, record.RunKey(worker.Token, member, worker.Step.Role))
		}
	}
	for _, kept := range r.kept {
		keys = append(keys, record.RunKey(kept.Token, member, kept.Role))
	}
	return keys
}

func (e *Engine) RestartPromotedMember(ctx context.Context, tx pgx.Tx, member, root record.Issue,
	restart MemberRestart, runs map[claim.Token]record.RoleRun, owed []record.OwedStart, carriedSlot bool,
) error {
	return e.restartMember(ctx, tx, member, root, restart, runs, owed, carriedSlot, root.Readmitted(), nil)
}

// restartMember applies the same task starts, child gate, run records and claim
// wakes after a promotion or move. Only a promotion carries readmission or a slot.
func (e *Engine) restartMember(ctx context.Context, tx pgx.Tx, member, root record.Issue, restart MemberRestart,
	runs map[claim.Token]record.RoleRun, owed []record.OwedStart, carriedSlot bool, readmission *record.Readmission, mergerQueued *bool,
) error {
	startingWorker := false
	for _, worker := range restart.workers {
		if !restart.wantsWorker(worker) ||
			!StartFor(runs[worker.Token], root, member.GenerationOf("start", worker.Step.Role), worker.Step.Phase) {
			continue
		}
		startingWorker = true
		held, err := e.StartPromotedWorker(ctx, tx, worker.Scope, worker.Step.Role, carriedSlot, readmission, mergerQueued)
		if err != nil || held {
			return err
		}
	}
	if !startingWorker {
		held, err := e.stopPromotedWorker(ctx, tx, member, restart.plan, owed)
		if err != nil || held {
			return err
		}
	}
	if restart.mode == moveMerger {
		return nil
	}
	if !restart.finished {
		if err := e.startUnopenedSteps(ctx, tx, member, restart.plan, restart.open); err != nil {
			return err
		}
	}
	var open []record.Run
	readOpen := false
	for _, kept := range restart.kept {
		run := runs[kept.Token]
		if run.Claim == nil {
			continue
		}
		if !readOpen {
			var err error
			open, err = e.store.OpenRuns(ctx, tx, []string{member.Key})
			if err != nil {
				return err
			}
			readOpen = true
		}
		start, wanted, err := keptClaimStart(restart.project, member, root, kept, run, open, readmission)
		if err != nil {
			return err
		}
		if !wanted || kept.Role == claim.RoleArchitect && start.Phase != "" && queuedStartActs(run, actingStop(run, root), "") {
			// An already queued taskless wake also gives the owner its acceptance at ClaimReady.
			continue
		}
		if err := e.enqueue(ctx, tx, member.Key, start); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) resumeMovedMember(ctx context.Context, tx pgx.Tx, member, root record.Issue, resumeKeptClaims bool, mergerQueued *bool) error {
	if !recordsSteps(member) || record.OutOfWorkflow(member.Status) || member.Phase == phase.Admitted || member.Phase == phase.AwaitingChildren {
		return nil
	}
	mode := moveMerger
	if resumeKeptClaims {
		mode = moveMember
	}
	stored, err := e.store.Plan(ctx, tx, member.Key, member.Generation)
	if err != nil {
		return err
	}
	open, err := e.store.OpenRuns(ctx, tx, []string{member.Key})
	if err != nil {
		return err
	}
	restart, err := e.prepareMemberRestart(ctx, tx, member, stored, nil, open, mode)
	if err != nil {
		return err
	}
	runs, err := e.store.RoleRuns(ctx, tx, restart.RoleRunKeys(nil, member))
	if err != nil {
		return err
	}
	for token, run := range runs {
		// A suspend of the source stops only a claim still in that tree.
		run.Queued = slices.DeleteFunc(run.Queued, func(row record.QueuedSupervise) bool {
			return row.Request.Tree != member.Tree
		})
		runs[token] = run
	}
	return e.restartMember(ctx, tx, member, root, restart, runs, nil, false, nil, mergerQueued)
}

// sortKeptClaims keeps built-in roles in claim.Roles order, then custom roles by name.
// Claims of the same role are ordered by token, including numbered claims of a built-in role.
func sortKeptClaims(kept []record.IssueClaim) {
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

// keptClaimStart prepares a taskless start of an existing claim that owns no phase worker
// start. Only a claim that owns an open run at the member's current phase gets that phase as a fence.
func keptClaimStart(project string, member, root record.Issue, kept record.IssueClaim, run record.RoleRun, open []record.Run, readmission *record.Readmission) (record.SuperviseRequest, bool, error) {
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
