package workflow

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) relayParkedDecision(ctx context.Context, tx pgx.Tx, key, ask string, decision record.ParkedDecision) error {
	root, err := treeRootOf(ctx, tx, e.store, key)
	if err != nil || root == nil {
		return err
	}
	outcome, err := record.RelayParkedDecision(ctx, tx, e.store, key, *root, root.Lingers(), decision, record.Notice{})
	if err != nil {
		return err
	}
	args := []any{"issue", key, "root", root.Key, "ask", ask, "decision", decision.Decision, "ref", decision.Ref, "actor", decision.Actor}
	switch outcome {
	case record.RelaySent:
		e.logOnCommit(ctx, "workflow: a person's decision on a parked tree goes to the controller", args...)
	case record.RelayKept:
		e.logOnCommit(ctx, "workflow: a person's decision on a tree waiting for its slot is kept for its architect's start", args...)
	case record.RelayNoPerson:
		if decision.Decision == record.DecisionAskReply {
			e.logOnCommit(ctx, "workflow: a session's reply on a parked tree is not relayed", args...)
		} else {
			e.logOnCommit(ctx, "workflow: a session's answer or resolution on a parked tree is not relayed", args...)
		}
	case record.RelayNoPersonWaiting:
		e.logOnCommit(ctx, "workflow: a session's decision on a tree waiting for its slot is not kept", args...)
	case record.RelayNotParked:
		e.logOnCommit(ctx, "workflow: a decision on a lingering root someone moved back into the workflow is not relayed", args...)
	}
	return nil
}

func RelaysDecision(ctx context.Context, tx pgx.Tx, store record.Store, key, actor string) (bool, error) {
	root, err := treeRootOf(ctx, tx, store, key)
	if err != nil || root == nil {
		return false, err
	}
	outcome, err := record.RelayDecisionOutcome(ctx, tx, store, *root, root.Lingers(), actor)
	if err != nil {
		return false, err
	}
	return outcome == record.RelaySent || outcome == record.RelayKept, nil
}

func treeRootOf(ctx context.Context, tx pgx.Tx, store record.Store, key string) (*record.Issue, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Tree == key {
		return issue, err
	}
	return store.Issue(ctx, tx, issue.Tree)
}

func ParkedDecisionTask(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue) (string, *record.KeptDecisions, error) {
	decisions, err := store.UnclaimedKept(ctx, tx, root.Key)
	if err != nil {
		return "", nil, err
	}
	var owed record.KeptDecisions
	for _, d := range decisions {
		owed.Decisions = append(owed.Decisions, d.Mark())
	}
	task := KeptDecisionsTask(root.Key, owed)
	if task == "" {
		return "", nil, nil
	}
	return task, &owed, nil
}

func KeptDecisionsTask(tree string, owed record.KeptDecisions) string {
	if len(owed.Decisions) == 0 {
		return ""
	}
	named := make([]string, len(owed.Decisions))
	for i, d := range owed.Decisions {
		named[i] = fmt.Sprintf("%s (%s by %s)", d.Ref, d.Decision, d.Actor)
	}
	return fmt.Sprintf("While nobody in %s's tree could hear it, a person decided on the tree: %s. Read each before you continue.",
		tree, strings.Join(named, "; "))
}

func (e *Engine) ParkedDecisionTask(ctx context.Context, tx pgx.Tx, root record.Issue) (string, *record.KeptDecisions, error) {
	return ParkedDecisionTask(ctx, tx, e.store, root)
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
		hears, err := ArchitectHears(ctx, tx, e.store, *root)
		if err != nil {
			return err
		}
		if !hears {
			continue
		}
		if err := QueueCatchUp(ctx, tx, e.store, *root, launches[key], "", now); err != nil {
			return err
		}
		if err := e.tellOwedAfterCatchUp(ctx, tx, *root, launches[key], toldByTreeCatchUp); err != nil {
			return err
		}
	}
	return nil
}

func ArchitectHears(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue) (bool, error) {
	if !ArchitectHearsSlotted(root) {
		return false, nil
	}
	waits, err := record.WaitsForSlot(ctx, tx, store, root)
	return !waits, err
}

func ArchitectHearsSlotted(root record.Issue) bool {
	return claim.IsTreeRoot(root.Key, root.Tree) && !root.Lingers() && !record.OutOfWorkflow(root.Status)
}

func itemRef(key, kind, id string) string { return "dispatch://" + key + "/" + kind + "/" + id }
