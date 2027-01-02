package workflow

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) relayParkedDecision(ctx context.Context, tx pgx.Tx, key, ask string, decision record.ParkedDecision) error {
	root, err := treeRootOf(ctx, tx, e.store, key)
	if err != nil || root == nil {
		return err
	}
	outcome, err := record.RelayParkedDecision(ctx, tx, e.store, key, *root, root.Lingers(), decision, e.cfg.Steps)
	if err != nil {
		return err
	}
	args := []any{"issue", key, "root", root.Key, "ask", ask, "decision", decision.Decision, "ref", decision.Ref, "actor", decision.Actor}
	switch outcome {
	case record.RelayKeptParked:
		e.logOnCommit(ctx, "workflow: a person's decision on a parked tree is kept for its tree's next start", args...)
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

func (e *Engine) forgetUndoneDecision(ctx context.Context, tx pgx.Tx, key, ask string, opened record.EventMark, answerAt *time.Time) error {
	ref := itemRef(key, "ask", ask)
	decision, err := e.store.ForgetReopenedAsk(ctx, tx, key, ref, opened, answerAt)
	if err != nil {
		return err
	}
	if err := record.TellTakenBack(ctx, tx, e.store, record.DecisionTakeBackSubject(ref), e.now()); err != nil {
		return err
	}
	if decision == "" {
		return nil
	}
	e.logOnCommit(ctx, "workflow: the ask opened again, so the decision kept on it is no longer owed",
		"issue", key, "ask", ask, "ref", ref, "decision", decision)
	return nil
}

func (e *Engine) forgetWithdrawnApproval(ctx context.Context, tx pgx.Tx, fact intake.DispatchAskOpened) error {
	documents := fact.ApprovalWithdrawalDocuments()
	if len(documents) == 0 {
		return nil
	}
	for _, review := range fact.WithdrawnCarries {
		if err := record.RecordWithdrawnCarriedApproval(ctx, tx, fact.Key, review); err != nil {
			return err
		}
	}
	withdrawal, err := e.store.ForgetWithdrawnApproval(ctx, tx, fact.Key, fact.Ask, documents, *fact.WithdrawnAnswerAt)
	if err != nil {
		return err
	}
	for _, document := range documents {
		if err := record.TellTakenBack(ctx, tx, e.store, record.ApprovalTakeBackSubject(document), e.now()); err != nil {
			return err
		}
	}
	for _, unmatched := range withdrawal.Unmatched {
		e.warnOnCommit(ctx, "workflow: a take-back could not be matched to an approval the daemon kept before it recorded which answer gave it, so that approval stays",
			"issue", fact.Key, "ask", fact.Ask, "answer_at", *fact.WithdrawnAnswerAt, "step", unmatched.Step.OrSpec(),
			"artifact", unmatched.Artifact, "approved", unmatched.Approved, "latest", unmatched.Latest)
	}
	for _, ref := range withdrawal.UnmatchedParked {
		e.warnOnCommit(ctx, "workflow: a take-back could not be matched to a parked approval, so the approval stays owed",
			"issue", fact.Key, "ask", fact.Ask, "answer_at", *fact.WithdrawnAnswerAt, "ref", ref)
	}
	forgotten := withdrawal.Forgotten
	if forgotten.Approved == 0 {
		return nil
	}
	e.logOnCommit(ctx, "workflow: a person took back the answer that gave the approval kept for the tree, so it is no longer owed",
		"issue", fact.Key, "ask", fact.Ask, "step", forgotten.Step.OrSpec(), "artifact", forgotten.Artifact,
		"approved", forgotten.Approved, "latest", forgotten.Latest)
	return nil
}

func RelaysDecision(ctx context.Context, tx pgx.Tx, store record.Store, key, actor string, steps []record.DesignStep) (bool, error) {
	root, err := treeRootOf(ctx, tx, store, key)
	if err != nil || root == nil {
		return false, err
	}
	outcome, err := record.RelayDecisionOutcome(ctx, tx, store, *root, root.Lingers(), actor, steps)
	if err != nil {
		return false, err
	}
	return outcome == record.RelayKeptParked || outcome == record.RelayKept, nil
}

func treeRootOf(ctx context.Context, tx pgx.Tx, store record.Store, key string) (*record.Issue, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Tree == key {
		return issue, err
	}
	return store.Issue(ctx, tx, issue.Tree)
}

func ParkedDecisionTask(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, root record.Issue) (string, *record.KeptDecisions, error) {
	decisions, approval, err := store.UnclaimedKept(ctx, tx, root.Key)
	if err != nil {
		return "", nil, err
	}
	if approval.Approved > 0 {
		withdrawn, err := store.KeptApprovalWithdrawn(ctx, tx, approval)
		if err != nil {
			return "", nil, err
		}
		if withdrawn {
			if _, err := store.ForgetKeptDecisions(ctx, tx, root.Key, record.KeptDecisions{KeptApproval: approval}, 0); err != nil {
				return "", nil, err
			}
			approval = record.KeptApproval{}
		}
	}
	owed := record.KeptDecisions{KeptApproval: approval}
	for _, d := range decisions {
		owed.Decisions = append(owed.Decisions, d.Mark())
	}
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
	var issues []string
	for _, d := range owed.Decisions {
		if !slices.Contains(issues, d.Issue) {
			issues = append(issues, d.Issue)
		}
	}
	if owed.Approved > 0 && !slices.Contains(issues, tree) {
		issues = append(issues, tree)
	}
	return store.Gates(ctx, tx, issues)
}

func ForgetSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, tree string,
	owed record.KeptDecisions) (KeptGates, error) {
	gates, err := ReadKeptGates(ctx, tx, store, tree, owed)
	if err != nil {
		return nil, err
	}
	var spent record.KeptDecisions
	for _, d := range owed.Decisions {
		if keptSuperseded(gates[d.Issue], steps, d) != nil {
			spent.Decisions = append(spent.Decisions, d)
		}
	}
	if keptApprovalStands(gates, steps, tree, owed.KeptApproval) && record.GateOpen(gates[tree][owed.Step.OrSpec()]) {
		spent.KeptApproval = owed.KeptApproval
	}
	if len(spent.Decisions) > 0 || spent.Approved > 0 {
		if _, err := store.ForgetKeptDecisions(ctx, tx, tree, spent, 0); err != nil {
			return nil, err
		}
	}
	return gates, nil
}

func KeptDecisionsTask(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptDecisions) (string, record.KeptDecisions) {
	var kept record.KeptDecisions
	named := make([]string, 0, len(owed.Decisions))
	for _, d := range owed.Decisions {
		if keptSuperseded(gates[d.Issue], steps, d) != nil {
			continue
		}
		kept.Decisions = append(kept.Decisions, d)
		named = append(named, fmt.Sprintf("%s (%s by %s)", d.Ref, d.Decision, d.Actor))
	}
	step := owed.Step.OrSpec()
	if keptApprovalStands(gates, steps, tree, owed.KeptApproval) && !record.ToldStanding(gates[tree][step]) {
		kept.KeptApproval = owed.KeptApproval
	}
	var parts []string
	if len(named) > 0 {
		parts = append(parts, fmt.Sprintf("While nobody in %s's tree could hear it, a person decided on the tree: %s. Read each before you continue.",
			tree, strings.Join(named, "; ")))
	}
	if kept.Approved > 0 {
		document, latest := kept.Step.Document(), kept.Latest
		if gate, held := gates[tree][step]; held {
			latest = max(latest, gate.LatestVersion)
		}
		parts = append(parts, fmt.Sprintf("A person approved version %d of the %s, and the %s is now at version %d. "+
			"Request approval of version %d with `dispatch request-approval`.",
			kept.Approved, document, document, latest, latest))
	}
	return strings.Join(parts, " "), kept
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

func keptSuperseded(gates map[record.DesignStep]record.DesignGate, steps []record.DesignStep, mark record.DecisionMark) *Supersession {
	return RefSuperseded(gates, steps, mark.Issue, mark.Ref, Decision{Kind: mark.Decision, Artifact: mark.Artifact,
		Version: mark.Version, Mark: record.EventMark{Seq: mark.Seq, At: mark.At}})
}

func (e *Engine) ParkedDecisionTask(ctx context.Context, tx pgx.Tx, root record.Issue) (string, *record.KeptDecisions, error) {
	return ParkedDecisionTask(ctx, tx, e.store, e.cfg.Steps, root)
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

// ReturnUnreadKept settles a catch-up of issue that nobody read. It owes again
// forgotten, the part of named that the daemon forgot for that catch-up, and with catchUp it queues a new
// one for what is owed and no queued catch-up names. An earlier end of the same catch-up has owed it
// already, and a later catch-up can have told it since, so a second end passes nothing as forgotten.
// What was not forgotten still stands, or another message told it. An issue that moved under another root
// has left the tree that the approval was kept for, and the other root has no part in it.
func (e *Engine) ReturnUnreadKept(ctx context.Context, tx pgx.Tx, issue string, named, forgotten record.KeptDecisions, catchUp bool, now time.Time) error {
	root, err := e.store.Issue(ctx, tx, issue)
	if err != nil || root == nil {
		return err
	}
	trees := []string{root.Tree}
	for _, mark := range named.Decisions {
		owner, err := e.store.Issue(ctx, tx, mark.Issue)
		if err != nil {
			return err
		}
		if owner == nil {
			continue
		}
		if slices.ContainsFunc(forgotten.Decisions, func(gone record.DecisionMark) bool { return gone.Issue == mark.Issue && gone.Ref == mark.Ref }) {
			if err := e.store.OweDecisionAgain(ctx, tx, mark.Parked()); err != nil {
				return err
			}
		}
		if !slices.Contains(trees, owner.Tree) {
			trees = append(trees, owner.Tree)
		}
	}
	gates, err := ReadKeptGates(ctx, tx, e.store, root.Tree, record.KeptDecisions{KeptApproval: forgotten.KeptApproval})
	if err != nil {
		return err
	}
	if claim.IsTreeRoot(root.Key, root.Tree) && keptApprovalStands(gates, e.cfg.Steps, root.Tree, forgotten.KeptApproval) {
		if err := e.store.OweApprovalAgain(ctx, tx, root.Tree, forgotten.KeptApproval); err != nil {
			return err
		}
	}
	owed, err := e.dropReplacedKept(ctx, tx, trees)
	if err != nil || !catchUp {
		return err
	}
	return e.CatchUpTheTreesOwed(ctx, tx, owed, now)
}

func (e *Engine) dropReplacedKept(ctx context.Context, tx pgx.Tx, trees []string) (owed []string, err error) {
	for _, tree := range trees {
		root, err := e.store.Issue(ctx, tx, tree)
		if err != nil {
			return nil, err
		}
		if root == nil {
			continue
		}
		task, _, err := e.ParkedDecisionTask(ctx, tx, *root)
		if err != nil {
			return nil, err
		}
		if task != "" {
			owed = append(owed, tree)
		}
	}
	return owed, nil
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

func ChangesSuperseded(gates map[record.DesignStep]record.DesignGate, issue string, notice record.Notice) bool {
	for step, gate := range gates {
		if stepRef(issue, step) == notice.Ref {
			return gate.ToldChangesVersion != nil && (*gate.ToldChangesVersion != notice.Version || gate.ToldChangesReason != notice.Reason)
		}
	}
	return false
}

func itemRef(key, kind, id string) string { return "dispatch://" + key + "/" + kind + "/" + id }
