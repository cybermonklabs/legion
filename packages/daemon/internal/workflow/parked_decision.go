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
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) relayParkedDecision(ctx context.Context, tx pgx.Tx, key, ask string, decision record.ParkedDecision) error {
	root, err := treeRootOf(ctx, tx, e.store, key)
	if err != nil || root == nil {
		return err
	}
	outcome, err := record.RelayParkedDecision(ctx, tx, e.store, key, *root, root.Lingers(),
		decision, record.Notice{}, e.cfg.Steps)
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

func RelaysDecision(ctx context.Context, tx pgx.Tx, store record.Store, key, actor string, steps []record.DesignStep) (bool, error) {
	root, err := treeRootOf(ctx, tx, store, key)
	if err != nil || root == nil {
		return false, err
	}
	outcome, err := record.RelayDecisionOutcome(ctx, tx, store, *root, root.Lingers(), actor, steps)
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

// ParkedDecisionTask words what root is owed and no message holds, and answers what it names: each
// decision, and the approval of the first design step that can be told. A message names one approval, so
// an approval that cannot be told now does not hold back the other step's.
func ParkedDecisionTask(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, root record.Issue) (string, *record.KeptDecisions, error) {
	decisions, approvals, err := store.UnclaimedKept(ctx, tx, root.Key)
	if err != nil {
		return "", nil, err
	}
	var owed record.KeptDecisions
	for _, d := range decisions {
		owed.Decisions = append(owed.Decisions, d.Mark())
	}
	gates, err := ForgetSuperseded(ctx, tx, store, steps, root.Key, owed.Decisions, approvals...)
	if err != nil {
		return "", nil, err
	}
	if first := slices.IndexFunc(approvals, func(approval record.KeptApproval) bool {
		return keptApprovalTold(gates, steps, root.Key, approval)
	}); first >= 0 {
		owed.KeptApproval = approvals[first]
	}
	task, kept := KeptDecisionsTask(gates, steps, root.Key, owed)
	if task == "" {
		return "", nil, nil
	}
	return task, &kept, nil
}

type KeptGates map[string]map[record.DesignStep]record.DesignGate

func ReadKeptGates(ctx context.Context, tx pgx.Tx, store record.Store, tree string, decisions []record.DecisionMark,
	approvals ...record.KeptApproval) (KeptGates, error) {
	var issues []string
	for _, d := range decisions {
		if !slices.Contains(issues, d.Issue) {
			issues = append(issues, d.Issue)
		}
	}
	owed := func(approval record.KeptApproval) bool { return approval.Approved > 0 }
	if slices.ContainsFunc(approvals, owed) && !slices.Contains(issues, tree) {
		issues = append(issues, tree)
	}
	return store.Gates(ctx, tx, issues)
}

func ForgetSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, tree string,
	decisions []record.DecisionMark, approvals ...record.KeptApproval) (KeptGates, error) {
	gates, err := ReadKeptGates(ctx, tx, store, tree, decisions, approvals...)
	if err != nil {
		return nil, err
	}
	var spent []record.KeptDecisions
	var superseded []record.DecisionMark
	for _, d := range decisions {
		if keptSuperseded(gates[d.Issue], steps, d) != nil {
			superseded = append(superseded, d)
		}
	}
	if len(superseded) > 0 {
		spent = append(spent, record.KeptDecisions{Decisions: superseded})
	}
	for _, approval := range approvals {
		if keptApprovalStands(gates, steps, tree, approval) && record.GateOpen(gates[tree][approval.Step.OrSpec()]) {
			spent = append(spent, record.KeptDecisions{KeptApproval: approval})
		}
	}
	for _, gone := range spent {
		if _, err := store.ForgetKeptDecisions(ctx, tx, tree, gone, 0); err != nil {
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
	if keptApprovalTold(gates, steps, tree, owed.KeptApproval) {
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
			"Request approval of version %d with `dispatch request-approval`. "+
			"The other way is to write %s as a view on an approved ancestor and register the step on that ancestor's approval.",
			kept.Approved, document, document, latest, latest, tree))
	}
	return strings.Join(parts, " "), kept
}

func keptApprovalStands(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptApproval) bool {
	step := owed.Step.OrSpec()
	return owed.Approved > 0 && record.TakesStep(steps, step) &&
		StepApprovalStands(gates[tree], step, owed.Artifact, owed.Approved, false)
}

func keptApprovalTold(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptApproval) bool {
	return keptApprovalStands(gates, steps, tree, owed) && !record.ToldStanding(gates[tree][owed.Step.OrSpec()])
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

// CatchUpOnTheNextApproval queues a catch-up for what tree is owed where that is the approval of a step
// other than named and no message holds it. A message names one approval, so whatever queues or settles
// the message of the step named queues the next one in the same transaction.
func (e *Engine) CatchUpOnTheNextApproval(ctx context.Context, tx pgx.Tx, tree string, named record.DesignStep, now time.Time) error {
	_, approvals, err := e.store.UnclaimedKept(ctx, tx, tree)
	if err != nil || !slices.ContainsFunc(approvals, func(approval record.KeptApproval) bool { return approval.Step != named.OrSpec() }) {
		return err
	}
	root, err := e.store.Issue(ctx, tx, tree)
	if err != nil || root == nil {
		return err
	}
	_, kept, err := e.ParkedDecisionTask(ctx, tx, *root)
	if err != nil || kept == nil || kept.Approved == 0 {
		return err
	}
	return e.CatchUpTheTreesOwed(ctx, tx, []string{tree}, now)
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
	gates, err := ReadKeptGates(ctx, tx, e.store, root.Tree, nil, forgotten.KeptApproval)
	if err != nil {
		return err
	}
	if claim.IsTreeRoot(root.Key, root.Tree) && keptApprovalStands(gates, e.cfg.Steps, root.Tree, forgotten.KeptApproval) {
		if err := e.oweApprovalAgain(ctx, tx, *root, forgotten.KeptApproval); err != nil {
			return err
		}
	}
	owed, err := e.dropReplacedKept(ctx, tx, trees)
	if err != nil || !catchUp {
		return err
	}
	return e.CatchUpTheTreesOwed(ctx, tx, owed, now)
}

func (e *Engine) oweApprovalAgain(ctx context.Context, tx pgx.Tx, root record.Issue, approval record.KeptApproval) error {
	if err := e.store.OweApprovalAgain(ctx, tx, root.Tree, approval); err != nil {
		return err
	}
	return record.MarkApprovalsOwed(ctx, tx, e.store, root)
}

// OweRetakenApproval owes approval again, which a task of run named to the architect of tree, because the
// turn that read the task did not do it. It stays forgotten where an admission has decided on its step
// since, and where the gate of its step is open or holds another version or document approved. Run 0 is of
// a task that a task launch took over, which names no run: it counts as the present run's.
func (e *Engine) OweRetakenApproval(ctx context.Context, tx pgx.Tx, tree string, run uint64, approval record.KeptApproval) error {
	root, err := e.store.Issue(ctx, tx, tree)
	if err != nil || root == nil || !claim.IsTreeRoot(root.Key, root.Tree) {
		return err
	}
	if run == 0 {
		run = root.TreeRun()
	}
	step := approval.Step.OrSpec()
	if decided, err := record.ApprovalDecidedSince(ctx, tx, e.store, *root, step, run); err != nil || decided {
		return err
	}
	gates, err := ReadKeptGates(ctx, tx, e.store, tree, nil, approval)
	if err != nil || !keptApprovalStands(gates, e.cfg.Steps, tree, approval) || record.GateOpen(gates[tree][step]) {
		return err
	}
	return e.oweApprovalAgain(ctx, tx, *root, approval)
}

// OweUnnamedApproval gives back an approval of tree that delivery holds for token and that is not named,
// and queues a catch-up for it. The confirmation of the delivery would delete it, and nobody would hear it.
func (e *Engine) OweUnnamedApproval(ctx context.Context, tx pgx.Tx, token claim.Token, delivery, tree string, named record.KeptApproval) error {
	released, err := e.store.ReleaseUnnamedApproval(ctx, tx, token, delivery, tree, named)
	if err != nil || !released {
		return err
	}
	return e.CatchUpOnWhatTheTreeIsOwed(ctx, tx, tree)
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
