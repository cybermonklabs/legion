package workflow

import (
	"context"
	"fmt"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/jackc/pgx/v5"
)

// goalOpen holds while a labelled root stays in the workflow once its spec's design gate has opened: an
// open goal keeps its cadence through verifying without a slot and through a next change, whose root
// waits in todo for admission again. Opening a goal also needs goalStarts.
func goalOpen(issue record.Issue, specOpened bool) bool {
	return claim.IsTreeRoot(issue.Key, issue.Tree) && record.InWorkflow(issue) && issue.HandedOver && specOpened
}

// goalStarts says admission has started the root's work, so a goal it does not hold may open now.
// Admission's record of the start is the slot it grants in the transaction that moves the root to
// in_progress and starts its architect's first turn; a root past its first phase started before and
// stays started without a slot, as while it verifies. A status write is no start: a person may move a
// root that waits for its first slot to in_progress, and admission still has not started it, nor gives
// it a slot as a queued root, which must be in todo. A root in todo has not started, a slot carried
// into a new tree included, until admission moves it.
func goalStarts(issue record.Issue, slotted bool) bool {
	return issue.Status != "todo" && (slotted || issue.Phase != phase.Admitted)
}

// specOpened says the root's spec step has opened its own design gate once. The goal reads that step
// alone, not every step the tree gates: a Verification document that still waits for its approval holds
// the tree's design gate closed, and the goal opens on the approved spec all the same.
func (e *Engine) specOpened(gates map[record.DesignStep]record.DesignGate) bool {
	spec, registered := gates[record.DesignStepSpec]
	return e.gatesStep(record.DesignStepSpec) && registered && spec.EverOpened
}

func (e *Engine) goalSpecOpened(issue record.Issue, gates map[record.DesignStep]record.DesignGate) bool {
	return e.specOpened(gates) || e.gatesStep(record.DesignStepSpec) && resumedGoalSpec(issue, gates) != ""
}

func resumedGoalSpec(issue record.Issue, gates map[record.DesignStep]record.DesignGate) string {
	if spec, registered := gates[record.DesignStepSpec]; registered && spec.ArtifactID != issue.ResumedGoalSpec {
		return ""
	}
	return issue.ResumedGoalSpec
}

// GoalSpecOnReturn keeps the goal's approved spec across a backlog return that clears the design gates.
func (e *Engine) GoalSpecOnReturn(ctx context.Context, tx pgx.Tx, issue record.Issue) (string, error) {
	if issue.Status != "backlog" || !claim.IsTreeRoot(issue.Key, issue.Tree) || !e.gatesStep(record.DesignStepSpec) {
		return "", nil
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Key)
	if err != nil {
		return "", err
	}
	spec := gates[record.DesignStepSpec]
	if e.specOpened(gates) && spec.ApprovedByPerson() != nil {
		return spec.ArtifactID, nil
	}
	return resumedGoalSpec(issue, gates), nil
}

func openingID(issue record.Issue, openedAt time.Time) string {
	return fmt.Sprintf("%s:%d:%d", issue.Key, issue.Generation, openedAt.UnixMicro())
}

func GoalCheckReason(root, planLink string) string {
	if planLink == "" {
		planLink = "the default task (no plan document)"
	}
	return fmt.Sprintf("Run the goal check of %s with skill://legion-goal-check: spec dispatch://%s/spec, plan %s, goal-check document dispatch://%s/artifact/goal-check-md.", root, root, planLink, root)
}

type GoalReconciler struct{ Engine *Engine }

func (GoalReconciler) Apply(context.Context, pgx.Tx, intake.Fact) (intake.Result, error) {
	return intake.Result{}, nil
}

func (GoalReconciler) OpenFact(ctx context.Context) context.Context { return ctx }

func (r GoalReconciler) SettleFact(ctx context.Context, tx pgx.Tx) error {
	e := r.Engine
	goals, err := e.store.GoalChecks(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	issues, err := e.store.LiveIssues(ctx, tx, e.cfg.Project)
	if err != nil {
		return err
	}
	var roots []record.Issue
	var keys []string
	for _, issue := range issues {
		if goalOpen(issue, true) {
			roots = append(roots, issue)
			keys = append(keys, issue.Key)
		}
	}
	if len(roots) == 0 && len(goals) == 0 {
		return nil
	}
	gates, err := e.store.Gates(ctx, tx, keys)
	if err != nil {
		return err
	}
	// The slots decide only for a root that a slot alone starts (goalStarts), so they are read once,
	// at the first such root that has no goal yet.
	var slotted map[string]bool
	now := e.now().Truncate(time.Microsecond)
	for _, issue := range roots {
		if !e.goalSpecOpened(issue, gates[issue.Key]) {
			continue
		}
		if _, open := goals[issue.Key]; open {
			delete(goals, issue.Key)
			continue
		}
		held := false
		if goalStarts(issue, true) && !goalStarts(issue, false) {
			if slotted == nil {
				slots, err := e.store.Slots(ctx, tx)
				if err != nil {
					return err
				}
				slotted = make(map[string]bool, len(slots))
				for _, slot := range slots {
					slotted[slot.Issue] = true
				}
			}
			held = slotted[issue.Key]
		}
		if !goalStarts(issue, held) {
			continue
		}
		goal := record.GoalCheck{Issue: issue.Key, Opening: openingID(issue, now), Generation: issue.Generation,
			OpenedAt: now, DueAt: now.Add(e.cfg.GoalCheckInterval).Truncate(time.Microsecond)}
		if err := e.armGoalCheck(ctx, tx, goal); err != nil {
			return err
		}
	}
	for issue := range goals {
		if err := e.endGoalCheck(ctx, tx, issue); err != nil {
			return err
		}
	}
	return nil
}

func (e *Engine) endGoalCheck(ctx context.Context, tx pgx.Tx, issue string) error {
	dropped, err := e.store.EndGoalCheck(ctx, tx, issue)
	for _, notice := range dropped {
		e.logOnCommit(ctx, record.GoalNoticeDroppedMessage, "row", notice.Row, "issue", notice.Issue, "opening", notice.Opening)
	}
	return err
}

func (e *Engine) armGoalCheck(ctx context.Context, tx pgx.Tx, goal record.GoalCheck) error {
	if err := e.store.PutGoalCheck(ctx, tx, goal); err != nil {
		return err
	}
	return e.enqueueAt(ctx, tx, goal.Issue, record.GoalCheckDue{Opening: goal.Opening, DueAt: goal.DueAt}, goal.DueAt)
}

func (e *Engine) goalCheckDue(ctx context.Context, tx pgx.Tx, fact intake.GoalCheckDue) (intake.Result, error) {
	goal, err := e.store.GoalCheckOf(ctx, tx, fact.Issue)
	if err != nil || goal == nil || goal.Opening != fact.Opening || goal.DueAt.UnixMicro() != fact.DueAt.UnixMicro() {
		return intake.Result{}, err
	}
	now := e.now().Truncate(time.Microsecond)
	if now.Before(goal.DueAt) {
		return intake.Result{}, fmt.Errorf("goal check for %s is not due until %s", fact.Issue, goal.DueAt)
	}
	issue, err := e.store.Issue(ctx, tx, fact.Issue)
	if err != nil {
		return intake.Result{}, err
	}
	if issue == nil || issue.Project != e.cfg.Project {
		return intake.Result{}, nil
	}
	gates, err := e.store.GatesOf(ctx, tx, issue.Key)
	if err != nil {
		return intake.Result{}, err
	}
	if !goalOpen(*issue, e.goalSpecOpened(*issue, gates)) {
		return intake.Result{}, e.endGoalCheck(ctx, tx, fact.Issue)
	}
	pending, err := e.store.GoalCheckNoticePending(ctx, tx, issue.Key, goal.Opening)
	if err != nil {
		return intake.Result{}, err
	}
	if !pending {
		if err := e.notice(ctx, tx, issue.Key, record.Notice{Kind: record.GoalCheckNotice, Role: claim.RoleArchitect,
			GoalCheck: &record.NoticeGoalCheck{Opening: goal.Opening}}); err != nil {
			return intake.Result{}, err
		}
	}
	goal.DueAt = goal.DueAt.Add(e.cfg.GoalCheckInterval).Truncate(time.Microsecond)
	if !goal.DueAt.After(now) {
		goal.DueAt = now.Add(e.cfg.GoalCheckInterval).Truncate(time.Microsecond)
	}
	return intake.Result{}, e.armGoalCheck(ctx, tx, *goal)
}
