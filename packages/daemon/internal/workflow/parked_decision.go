package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func ReadmittedApprovalTask(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, root record.Issue) (string, *record.KeptDecisions, error) {
	approval, err := store.UnclaimedKept(ctx, tx, root.Key)
	if err != nil {
		return "", nil, err
	}
	owed := record.KeptDecisions{KeptApproval: approval}
	gates, err := ForgetSuperseded(ctx, tx, store, steps, root.Key, owed)
	if err != nil {
		return "", nil, err
	}
	task, kept := KeptDecisionsTask(gates, steps, root.Key, owed)
	if task == "" {
		return "", nil, nil
	}
	return task, &kept, nil
}

type KeptGates map[string]map[record.DesignStep]record.DesignGate

func ReadKeptGates(ctx context.Context, tx pgx.Tx, store record.Store, tree string, owed record.KeptDecisions) (KeptGates, error) {
	if owed.Approved == 0 {
		return nil, nil
	}
	return store.Gates(ctx, tx, []string{tree})
}

func ForgetSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, tree string,
	owed record.KeptDecisions) (KeptGates, error) {
	gates, err := ReadKeptGates(ctx, tx, store, tree, owed)
	if err != nil {
		return nil, err
	}
	if keptApprovalStands(gates, steps, tree, owed.KeptApproval) && record.GateOpen(gates[tree][owed.Step.OrSpec()]) {
		if err := store.ForgetKeptDecisions(ctx, tx, tree, owed, 0); err != nil {
			return nil, err
		}
	}
	return gates, nil
}

func KeptDecisionsTask(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptDecisions) (string, record.KeptDecisions) {
	step := owed.Step.OrSpec()
	if !keptApprovalStands(gates, steps, tree, owed.KeptApproval) || record.ToldStanding(gates[tree][step]) {
		return "", record.KeptDecisions{}
	}
	document, latest := owed.Step.Document(), max(owed.Latest, gates[tree][step].LatestVersion)
	task := fmt.Sprintf("A person approved version %d of the %s, and the %s is now at version %d. "+
		"Request approval of version %d with `dispatch request-approval`. "+
		"The other way is to write %s as a view on an approved ancestor and register the step on that ancestor's approval.",
		owed.Approved, document, document, latest, latest, tree)
	return task, owed
}

func keptApprovalStands(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptApproval) bool {
	step := owed.Step.OrSpec()
	return owed.Approved > 0 && record.TakesStep(steps, step) &&
		StepApprovalStands(gates[tree], step, owed.Artifact, owed.Approved, false)
}

func KeptApprovalWithheld(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptApproval) bool {
	gate := gates[tree][owed.Step.OrSpec()]
	return keptApprovalStands(gates, steps, tree, owed) && !record.GateOpen(gate) && record.ToldStanding(gate)
}

func (e *Engine) ReadmittedApprovalTask(ctx context.Context, tx pgx.Tx, root record.Issue) (string, *record.KeptDecisions, error) {
	return ReadmittedApprovalTask(ctx, tx, e.store, e.cfg.Steps, root)
}

func EnqueueNaming(ctx context.Context, tx pgx.Tx, store record.Store, issue, tree string, payload record.OutboxPayload,
	kept *record.KeptDecisions, at time.Time) error {
	if kept == nil {
		row, err := queuedRow(ctx, tx, store, issue, payload, at)
		if err != nil {
			return err
		}
		return store.Enqueue(ctx, tx, row)
	}
	_, err := enqueueNamingID(ctx, tx, store, issue, tree, payload, kept, at)
	return err
}

func enqueueNamingID(ctx context.Context, tx pgx.Tx, store record.Store, issue, tree string, payload record.OutboxPayload,
	kept *record.KeptDecisions, at time.Time) (int64, error) {
	row, err := queuedRow(ctx, tx, store, issue, payload, at)
	if err != nil {
		return 0, err
	}
	id, err := store.EnqueueID(ctx, tx, row)
	if err != nil {
		return 0, err
	}
	if kept != nil {
		if err := store.ClaimKeptDecisions(ctx, tx, tree, *kept, id); err != nil {
			return 0, err
		}
	}
	return id, nil
}

func (e *Engine) EnqueueNaming(ctx context.Context, tx pgx.Tx, issue, tree string, payload record.OutboxPayload, kept *record.KeptDecisions, at time.Time) error {
	return EnqueueNaming(ctx, tx, e.store, issue, tree, payload, kept, at)
}

func (e *Engine) HandOverKept(ctx context.Context, tx pgx.Tx, from int64, now time.Time) error {
	trees, err := e.store.ReleaseKeptClaims(ctx, tx, from)
	if err != nil || len(trees) == 0 {
		return err
	}
	return e.CatchUpTheTreesOwed(ctx, tx, trees, now)
}

func (e *Engine) CatchUpTheTreesOwed(ctx context.Context, tx pgx.Tx, trees []string, now time.Time) error {
	project, err := claim.ProjectToken(e.cfg.Project)
	if err != nil {
		return err
	}
	launches, err := e.store.ArchitectLaunches(ctx, tx, project, trees)
	if err != nil {
		return err
	}
	for _, key := range trees {
		root, err := e.store.Issue(ctx, tx, key)
		if err != nil {
			return err
		}
		if root == nil {
			continue
		}
		hears, err := ArchitectHears(ctx, tx, e.store, *root, e.cfg.Steps)
		if err != nil {
			return err
		}
		if !hears {
			continue
		}
		if err := QueueCatchUp(ctx, tx, e.store, e.cfg.Steps, *root, launches[key], "", now); err != nil {
			return err
		}
		if err := e.tellOwedAfterCatchUp(ctx, tx, *root, launches[key], toldByTreeCatchUp); err != nil {
			return err
		}
	}
	return nil
}

func ArchitectHears(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue, steps []record.DesignStep) (bool, error) {
	if !ArchitectHearsSlotted(root) {
		return false, nil
	}
	waits, err := record.WaitsForSlot(ctx, tx, store, root, steps)
	return !waits, err
}

func ArchitectHearsSlotted(root record.Issue) bool {
	return claim.IsTreeRoot(root.Key, root.Tree) && !root.Lingers() && !record.OutOfWorkflow(root.Status)
}

func (e *Engine) GatedSteps() []record.DesignStep { return e.cfg.Steps }

func stepRef(key string, step record.DesignStep) string {
	if step == record.DesignStepCriteria {
		return dispatch.DocumentRef(key, false, dispatch.VerificationSlug)
	}
	return dispatch.DocumentRef(key, true, "")
}

func refStep(key, ref string) (record.DesignStep, bool) {
	for _, step := range record.DesignSteps() {
		if stepRef(key, step) == ref {
			return step, true
		}
	}
	return "", false
}
