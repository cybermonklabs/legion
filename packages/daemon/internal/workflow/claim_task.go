package workflow

import (
	"context"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func (e *Engine) PhaseWorkerTask(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (task, head string, err error) {
	read, err := e.owedPhaseWorkerStep(ctx, tx, key, generation, role, token)
	if err != nil || read == nil {
		return "", "", err
	}
	return e.resumeTaskNamingFrom(ctx, tx, read.scope.of(role), nil)
}

func (e *Engine) PhaseWorkerOwedEntry(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (bool, error) {
	read, err := e.unpromptedPhaseWorkerStep(ctx, tx, key, generation, role, token)
	if err != nil || read == nil || !OwedEntry(read.run, read.root, role, read.entry.Entry.Entry) {
		return false, err
	}
	return true, e.sendOwedEntry(ctx, tx, read.scope, role, read.entry, nil, startMarks{})
}

func (e *Engine) ArchitectOwedEntry(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (bool, error) {
	return e.architectOwedEntry(ctx, tx, key, token, false)
}

// ArchitectStoppedEntry queues the start of the step of a root's architect that a stop cancelled, in the transaction that
// lifts the stop. A start that waits for the agent when a person stops it ends without acting, and nothing else sends
// that step to an agent that runs again. It queues nothing for a step the agent was given, or one a queued start
// brings, or an architect with no recorded entry, which says nothing of what it was given. The lift of the claim's stop
// is no leave to work for a root that Dispatch stopped. A start that waits without this step, or a task without it that
// the agent still holds, does not keep the step back: the start queued here waits behind them, as the cancelled one did.
func (e *Engine) ArchitectStoppedEntry(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (bool, error) {
	return e.architectOwedEntry(ctx, tx, key, token, true)
}

func (e *Engine) architectOwedEntry(ctx context.Context, tx pgx.Tx, key string, token claim.Token, lifted bool) (bool, error) {
	root, err := e.store.Issue(ctx, tx, key)
	if err != nil || root == nil || !claim.IsTreeRoot(root.Key, root.Tree) || root.Lingers() {
		return false, err
	}
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return false, err
	}
	if architect, err := claim.NewToken(project, root.Key, claim.RoleArchitect); err != nil || architect != token {
		return false, err
	}
	if weighed, err := e.architectWeighed(ctx, tx, *root); err != nil || !weighed {
		return false, err
	}
	if lifted && root.StoppedBy != "" {
		return false, nil
	}
	entries, err := e.store.ArchitectEntries(ctx, tx, []string{root.Key})
	if err != nil {
		return false, err
	}
	entry := entries[root.Key]
	if entry.Entry == 0 && lifted {
		return false, nil
	}
	run, err := e.store.RoleRun(ctx, tx, token, *root, claim.RoleArchitect)
	if err != nil || entry.Entry != 0 && !OwedEntry(run, *root, claim.RoleArchitect, entry.Entry) {
		return false, err
	}
	if !lifted {
		if c := run.Claim; c != nil && c.Pending != nil && c.Pending.StillWorked(root.GenerationOf("start", claim.RoleArchitect), root.Phase, c.State) {
			return false, nil
		}
		if _, pending := ArchitectStartPending(*root, entry.Entry, run); pending {
			return false, nil
		}
	}
	if !ArchitectHearsSlotted(*root) {
		return false, nil
	}
	if reached, err := ArchitectAtWork(ctx, tx, e.store, *root, entry, run); err != nil || !reached {
		return false, err
	}
	if entry.Entry == 0 {
		return true, e.RestoreArchitectEntry(ctx, tx, *root, nil)
	}
	rows, err := e.store.Phases(ctx, tx, root.Key)
	if err != nil {
		return false, err
	}
	row := record.ArchitectRow(rows)
	if lifted {
		return true, e.SendArchitectStart(ctx, tx, *root, row)
	}
	return true, e.RestoreArchitectEntry(ctx, tx, *root, &row)
}

func (e *Engine) architectWeighed(ctx context.Context, tx pgx.Tx, root record.Issue) (bool, error) {
	slots, err := e.store.Slots(ctx, tx)
	if err != nil {
		return false, err
	}
	if slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == root.Key }) {
		return true, nil
	}
	if root.Phase == phase.Done && root.Status != "todo" || !record.InWorkflow(root) ||
		root.ReleasedForWaitAt == nil && !e.cfg.SlotRule.InSlotlessPhase(root) {
		return false, nil
	}
	lifecycle, gate, err := record.RootFacts(ctx, e.store, tx, root, e.cfg.Steps)
	if err != nil {
		return false, err
	}
	return record.TreeRuns(root, lifecycle, gate), nil
}

func (e *Engine) owedPhaseWorkerStep(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (*phaseWorkerReading, error) {
	read, err := e.unpromptedPhaseWorkerStep(ctx, tx, key, generation, role, token)
	if err != nil || read == nil || OwedEntry(read.run, read.root, role, read.entry.Entry.Entry) {
		return nil, err
	}
	return read, nil
}

func (e *Engine) unpromptedPhaseWorkerStep(ctx context.Context, tx pgx.Tx, key string, generation uint64, role claim.Role, token claim.Token) (*phaseWorkerReading, error) {
	read, err := e.phaseWorkerRecord(ctx, tx, key, generation, role, token)
	if err != nil || read == nil || read.waits {
		return nil, err
	}
	if !unpromptedPhaseWorker(read.scope.issue, read.root, read.gate, role, read.scope.workPhase(), read.run) {
		return nil, nil
	}
	return read, nil
}

func (e *Engine) OwnersStepTask(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (task, head string, err error) {
	owed, err := e.ownersOwedStep(ctx, tx, key, token)
	if err != nil || owed == nil {
		return "", "", err
	}
	return owed.step.task, owed.step.head, nil
}

type ownerOwing struct {
	issue record.Issue
	claim record.RoleClaim
	step  owedStep
}

func (e *Engine) ownersOwedStep(ctx context.Context, tx pgx.Tx, key string, token claim.Token) (*ownerOwing, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return nil, err
	}
	owner, err := record.OwnerClaim(*issue)
	if err != nil || owner != token {
		return nil, nil
	}
	run, err := e.store.RoleRun(ctx, tx, owner, *issue, claim.RoleArchitect)
	if err != nil {
		return nil, err
	}
	c := run.Claim
	if c == nil || (c.State != supervise.StateReady && c.State != supervise.StateIdle) || c.UpdateRound != "" {
		return nil, nil
	}
	owed, ok, err := e.owedOwnersStep(ctx, tx, *issue)
	if err != nil || !ok {
		return nil, err
	}
	return &ownerOwing{issue: *issue, claim: *c, step: owed}, nil
}
