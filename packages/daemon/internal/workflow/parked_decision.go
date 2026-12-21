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

// relayParkedDecision hands a person's answer, resolution or reply on ask of key to the one rule
// for a decision nobody in its tree hears (record.RelayParkedDecision), and logs one line for what
// became of it: relayed to the project's controller, which decides whether the tree runs again;
// kept alone for the next architect start of a root that waits for its slot, whose tree already
// runs again; not relayed, for a session's write on a parked tree or on a root waiting for its
// slot, or for a lingering root someone moved back into the workflow. A decision on a tree that
// runs, which hears it itself, and an ask of an issue Legion does not record log nothing: that is
// every ordinary ask. The writes are in the event's own transaction, which ApplyFact keys by the
// Dispatch event's id, so a replay writes none of them again.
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

// RelaysDecision says whether the relay above carries a person's decision on an ask of key
// itself: the half of that question the record answers, the tree key stands in and who decided
// (record.RelayDecisionOutcome, the rule relayParkedDecision follows). An issue Legion does not
// record, and one whose tree root it does not hold, is relayed nothing — a worker's finding ask
// on the controller's report issue is such an issue — and so is a decision on a tree that runs,
// one on a lingering root someone moved back into the workflow, and one no person made. The
// other half is the ask's kind: dispatchAskClosed relays an answer or resolution only on an ask of a
// kind record.RelaysAskAnswer names, and dispatchAskReply relays a reply whatever its ask's kind.
//
// The answer loop is to ask it of the ask's own issue — the issue the relay reads, which is not the
// stopped agent's conversation issue when the agent opened its ask elsewhere — and to pass on the
// decisions it answers false for.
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

// treeRootOf is the record of the root of key's tree in store, nil when key is not recorded: key's
// own row when it is its tree's root, read once.
func treeRootOf(ctx context.Context, tx pgx.Tx, store record.Store, key string) (*record.Issue, error) {
	issue, err := store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Tree == key {
		return issue, err
	}
	return store.Issue(ctx, tx, issue.Tree)
}

// ParkedDecisionTask renders decisions the tree's architect did not hear. The caller
// claims what it names for delivery; composing does not spend an approval receipt.
func ParkedDecisionTask(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, root record.Issue) (string, *record.KeptDecisions, error) {
	decisions, approval, err := store.UnclaimedKept(ctx, tx, root.Key)
	if err != nil {
		return "", nil, err
	}
	owed := record.KeptDecisions{KeptApproval: approval}
	for _, d := range decisions {
		owed.Decisions = append(owed.Decisions, d.Mark())
	}
	gates, owed, err := ForgetSuperseded(ctx, tx, store, steps, root.Key, owed)
	if err != nil {
		return "", nil, err
	}
	task, kept := KeptDecisionsTask(gates, steps, root.Key, owed)
	if task == "" {
		return "", nil, nil
	}
	return task, &kept, nil
}

// KeptGates is the gates a list of kept decisions is asked of: those of each issue a decision was
// made on, and the tree's own for its kept approval, by issue.
type KeptGates map[string]map[record.DesignStep]record.DesignGate

func readKeptGates(ctx context.Context, tx pgx.Tx, store record.Store, tree string, owed record.KeptDecisions) (KeptGates, error) {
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

// ReadKeptDecisionsTask rechecks a queued receipt before it is sent without
// modifying the stored decisions.
func ReadKeptDecisionsTask(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, tree string,
	owed record.KeptDecisions) (string, record.KeptDecisions, error) {
	gates, kept, _, err := readKeptDecisions(ctx, tx, store, steps, tree, owed)
	if err != nil {
		return "", record.KeptDecisions{}, err
	}
	task, named := KeptDecisionsTask(gates, steps, tree, kept)
	return task, named, nil
}

// ForgetSuperseded removes replaced decisions and returns what can still be named.
// The separate approval receipt is settled by delivery, not by composing its text.
func ForgetSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, tree string,
	owed record.KeptDecisions) (KeptGates, record.KeptDecisions, error) {
	gates, kept, spent, err := readKeptDecisions(ctx, tx, store, steps, tree, owed)
	if err != nil {
		return nil, record.KeptDecisions{}, err
	}
	if len(spent.Decisions) > 0 {
		if err := store.ForgetKeptDecisions(ctx, tx, tree, spent, 0); err != nil {
			return nil, record.KeptDecisions{}, err
		}
	}
	return gates, kept, nil
}

func readKeptDecisions(ctx context.Context, tx pgx.Tx, store record.Store, steps []record.DesignStep, tree string,
	owed record.KeptDecisions) (KeptGates, record.KeptDecisions, record.KeptDecisions, error) {
	gates, err := readKeptGates(ctx, tx, store, tree, owed)
	kept := owed
	var spent record.KeptDecisions
	if err != nil {
		return nil, kept, spent, err
	}
	for i, d := range owed.Decisions {
		superseded, err := currentRefSuperseded(ctx, tx, store, gates[d.Issue], steps, d.Issue, d.Ref, Decision{
			Kind: d.Decision, Artifact: d.Artifact, Version: d.Version, Mark: record.EventMark{Seq: d.Seq, At: d.At},
		})
		if err != nil {
			return nil, kept, spent, err
		}
		if superseded == nil {
			if len(spent.Decisions) != 0 {
				kept.Decisions = append(kept.Decisions, d)
			}
			continue
		}
		if len(spent.Decisions) == 0 {
			kept.Decisions = append(make([]record.DecisionMark, 0, len(owed.Decisions)-1), owed.Decisions[:i]...)
		}
		spent.Decisions = append(spent.Decisions, d)
	}
	return gates, kept, spent, nil
}

// KeptDecisionsTask renders what the architect is still owed. A kept approval
// names the version a person approved, not current Dispatch approval or permission
// to start work. The returned receipt keeps its original versions for settlement.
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
	if keptApprovalStands(gates, steps, tree, owed.KeptApproval) {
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
		parts = append(parts, fmt.Sprintf("A person approved version %d of the %s of %s. The record also names version %d. "+
			"Read Dispatch for any later decisions.", kept.Approved, document, tree, latest))
	}
	return strings.Join(parts, " "), kept
}

// keptApprovalStands checks the kept version against the historical record of the
// root's own document. An ancestor's approval does not stand in for the person's own.
func keptApprovalStands(gates KeptGates, steps []record.DesignStep, tree string, owed record.KeptApproval) bool {
	step := owed.Step.OrSpec()
	return owed.Approved > 0 && record.TakesStep(steps, step) &&
		StepApprovalStands(gates[tree], step, owed.Artifact, owed.Approved, false)
}

// keptSuperseded is what took the place of the kept decision mark (SupersedingApproval), nil while
// it stands, asked of gates, the gates of the issue it was made on, under steps, the steps the
// deployment gates. It is asked of the step whose document its reference names (RefSuperseded),
// at the version reviewed, at the review's place in Dispatch's log and of the document reviewed,
// as the relay of the same decision is asked (NoticeSuperseded): an approval of a later version
// is the person's word in a changes request's place whichever of the two Dispatch marked first,
// the approval of a document the step's gate has moved to answers no review of the one it left,
// and a kept approval stands only while the gate still holds it. A row kept with no version (an
// earlier release's, or a notice's that carried none) is asked at the version its gate holds
// approved, and one kept with no document is asked of whichever document the gate holds. A
// reference that names no step's document is asked of no gate, and stands.
func keptSuperseded(gates map[record.DesignStep]record.DesignGate, steps []record.DesignStep, mark record.DecisionMark) *Supersession {
	return RefSuperseded(gates, steps, mark.Issue, mark.Ref, Decision{Kind: mark.Decision, Artifact: mark.Artifact,
		Version: mark.Version, Mark: record.EventMark{Seq: mark.Seq, At: mark.At}})
}

// ParkedDecisionTask is ParkedDecisionTask over the engine's store and gated steps.
func (e *Engine) ParkedDecisionTask(ctx context.Context, tx pgx.Tx, root record.Issue) (string, *record.KeptDecisions, error) {
	return ParkedDecisionTask(ctx, tx, e.store, e.cfg.Steps, root)
}

// EnqueueNaming claims the rendered receipts for the queued start or catch-up in
// the same transaction so another delivery cannot claim them.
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

// enqueueNamingID is EnqueueNaming for a caller that needs the id of the row it writes: the row
// is always written with that id kept (Store.EnqueueID), which refuses another project's key where
// Store.Enqueue skips it, and kept, where it is not nil, is claimed for that row.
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

// EnqueueNaming is EnqueueNaming over the engine's store.
func (e *Engine) EnqueueNaming(ctx context.Context, tx pgx.Tx, issue, tree string, payload record.OutboxPayload, kept *record.KeptDecisions, at time.Time) error {
	return EnqueueNaming(ctx, tx, e.store, issue, tree, payload, kept, at)
}

// HandOverKept is the one rule a release of kept decisions follows: a release never leaves a kept
// decision unclaimed while the tree it is owed to has an architect to tell. It unclaims
// everything outbox row from holds (Store.ReleaseKeptClaims) — from told no architect what it
// named — and writes a fresh catch-up to the architect of each tree the released rows are owed to
// now (CatchUpTheTreesOwed). That is read from the rows rather than from the row's own issue,
// because an issue the row named can have left for a tree of its own since the row was composed:
// the tree it stands in now is what owes the person an answer, and its architect is the one told
// at once. A row that holds nothing returns at once, so a row whose settle committed and whose
// finish did not writes no second catch-up when it runs again.
//
// Four finishes hand over, and only four: an architect start whose task reached no claim (the
// outbox's settleKept), a catch-up a newer one supersedes (catchUpSuperseded, the outbox's
// notice), a receipt timeout on a catch-up the re-hold finds superseded, which queues no copy
// to carry its claims on (the daemon's reholdNotice, through the same supersededKept), and a
// receipt timeout on a catch-up whose re-holds are spent, which queues no copy either while its
// architect still holds its launch (reholdNotice, through spentKept). Every other
// undelivered finish keeps the older rule — the row's deletion releases what it claimed, and the
// architect's next ready names every unclaimed decision in its catch-up. Each of those endings is
// one where the architect can take no notice at all now — it is unroutable, its architect stopped
// with its finished tree or will not hold its role again, its holder refused the delivery or the
// listener's grant denied it — so a fresh catch-up would reach nobody either, and what the ending
// releases waits for that architect's next launch, whose ready names every unclaimed decision. A
// receipt timeout that draws a copy neither tells nor hands over: the re-held copy carries the
// claims on (Store.MoveKeptClaims). It runs in the caller's transaction, over the engine's store
// and design-gate steps.
func (e *Engine) HandOverKept(ctx context.Context, tx pgx.Tx, from int64, now time.Time) error {
	trees, err := e.store.ReleaseKeptClaims(ctx, tx, from)
	if err != nil || len(trees) == 0 {
		return err
	}
	return e.CatchUpTheTreesOwed(ctx, tx, trees, now)
}

// CatchUpTheTreesOwed writes a fresh catch-up to the architect of each of trees that has one to
// hear it now (ArchitectHears), naming everything that tree is owed and nothing claims, for the
// launch its architect claim stands at (Store.ArchitectLaunches), so a failed forward of an older
// catch-up is not queued again behind it. A tree with no architect to hear it — no record, no
// tree root, lingering, out of the workflow, or waiting in `todo` for its slot — is written
// nothing, and what it is owed waits KEPT for its next start or ready to name, since a catch-up
// queued for nobody would only be dropped by the ready that follows. No catch-up of a hand-over
// is paced: it answers a person who is waiting, and it reaches an architect the daemon did not
// wake, so it is due at once (the zero moment QueueCatchUp reads as now). Nor does one carry the
// sentence of what a relaunch ended, which only a launch's ready knows: the prompt the claim's
// own machine sends carries that sentence whatever becomes of a catch-up. Each catch-up tells the
// owner its owed acceptance after it by the ready's one rule (tellOwedAfterCatchUp), so a
// hand-over to a session the owner-step did not reach queues one owner-step with the whole task,
// and none while an owner-step of the run is queued.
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

// ArchitectHears says whether root has an architect to hear a person's decision now: it is its
// tree's root, it does not linger, it has not left the workflow, and it does not wait in `todo`
// for an admission slot (record.WaitsForSlot, read with steps, the design-gate steps the
// deployment gates). It is the one reading of that question the daemon
// has, so the hand-over of what a row named (HandOverKept) and the hold of a root architect's task
// that names decisions (supervise's Deps.RootHears, the daemon's rootHears) never drift: a root
// that hears is told at once, and one that does not keeps what it is owed until it runs again.
func ArchitectHears(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue, steps []record.DesignStep) (bool, error) {
	if !ArchitectHearsSlotted(root) {
		return false, nil
	}
	waits, err := record.WaitsForSlot(ctx, tx, store, root, steps)
	return !waits, err
}

// ArchitectHearsSlotted is ArchitectHears for a root the caller already knows waits for no
// admission slot, which reads nothing: record.WaitsForSlot answers false for such a root, so what
// is left is the rest of that one reading. Admission asks it of the roots its selection holds
// (admit's readSlotHolders, through architectServed): each holds a slot, stands in accepting, retro or merging
// in a tree that runs, or was released for a wait in a tree that runs, and no queued root is one
// of those.
func ArchitectHearsSlotted(root record.Issue) bool {
	return claim.IsTreeRoot(root.Key, root.Tree) && !root.Lingers() && !record.OutOfWorkflow(root.Status)
}

// GatedSteps is the design-gate steps the deployment gates, in the order it names them, which
// admission reads to decide a re-admitted root's kept approval (Admission.keepStaleApproval).
func (e *Engine) GatedSteps() []record.DesignStep { return e.cfg.Steps }

// stepRef is the Dispatch reference of the document a design-gate step reviews on issue key: the
// issue's spec for the spec step, which is the reference every design decision carried before a
// deployment could gate more than one step, and the slug Dispatch files the Verification document
// under for the criteria step. A person's decision is kept and relayed under it
// (record.ParkedDecision.Ref, the outbox's parkDecision), and the newest decision per reference is
// the one kept, so two steps of one root must answer to two references or each person's decision
// would replace the other's.
func stepRef(key string, step record.DesignStep) string {
	if step == record.DesignStepCriteria {
		return dispatch.DocumentRef(key, false, dispatch.VerificationSlug)
	}
	return dispatch.DocumentRef(key, true, "")
}

// refStep is the design-gate step whose document ref names on issue key, the one stepRef gives
// it, and false for a reference that names no step's document (an ask's or a comment's). It is
// how a sender that holds only a decision's reference (record.ParkedDecision.Ref,
// record.Notice.Ref) finds the step SupersedingApproval asks of (RefSuperseded).
func refStep(key, ref string) (record.DesignStep, bool) {
	for _, step := range record.DesignSteps {
		if stepRef(key, step) == ref {
			return step, true
		}
	}
	return "", false
}

// ChangesSuperseded says whether notice, a design-changes-requested notice on issue, is no longer
// the changes request the gate of its document records as told, issue's gates being gates: the
// gate records another (record.DesignGate.ToldChangesVersion and ToldChangesReason). The gate
// records every changes request it applies as told (applyArtifact), and tells one a newer review
// already replaced without recording it, as the person's words, when no approval followed it; so a
// notice the gate's record does not match is of a request the person has since replaced. The
// outbox's parkDecision relays no such notice to the controller: kept, it would take the place of
// the newer decision kept under the same document's ref, and of the claim a start holds on it. A
// gate that records no request, or no gate of the notice's document, says nothing against it.
// It does not decide whether the request is still the person's word, which SupersedingApproval
// decides and parkDecision asks first (NoticeSuperseded): a request a newer one replaced
// still is, and the workflow tells it. It decides only which request holds the document's place
// among what is kept and relayed.
func ChangesSuperseded(gates map[record.DesignStep]record.DesignGate, issue string, notice record.Notice) bool {
	for step, gate := range gates {
		if stepRef(issue, step) == notice.Ref {
			return gate.ToldChangesVersion != nil && (*gate.ToldChangesVersion != notice.Version || gate.ToldChangesReason != notice.Reason)
		}
	}
	return false
}

// itemRef is the Dispatch reference of an ask or comment of an issue.
func itemRef(key, kind, id string) string { return "dispatch://" + key + "/" + kind + "/" + id }
