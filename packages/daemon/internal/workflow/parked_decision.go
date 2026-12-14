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
	root, err := e.treeRoot(ctx, tx, key)
	if err != nil || root == nil {
		return err
	}
	outcome, err := record.RelayParkedDecision(ctx, tx, e.store, key, *root, root.Lingers(),
		decision, record.Notice{})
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
	case record.RelayReplaced:
		e.logOnCommit(ctx, "workflow: a decision older than the one its issue keeps of the same reference is not relayed", args...)
	}
	return nil
}

// treeRoot is the record of the root of key's tree, nil when key is not recorded: key's own row
// when it is its tree's root, read once.
func (e *Engine) treeRoot(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Tree == key {
		return issue, err
	}
	return e.store.Issue(ctx, tx, issue.Tree)
}

// ParkedDecisionTask is what root's architect is told at its start when the daemon kept a person's
// decision on an issue of its tree while nobody in the tree could hear it (relayParkedDecision,
// the outbox's parkDecision): each decision's ref, kind and author, newest first, so the architect
// reads what brought it back, as ResumeAwaitedRoot names an answered root's answer. Admission's
// start carries it as its task; every later launch's ready (claimReady: a relaunch, `legion claims
// retry`) adds what was kept since to its catch-up. It first forgets what is no longer the person's
// word (ForgetSuperseded), then renders what is left (KeptDecisionsTask).
//
// What it may name is what root's tree is owed now: every row whose issue stands in that tree and
// that no counting claim or hold holds (Store.UnclaimedKept). A claim or a hold an issue left
// behind in another tree counts for nothing, so a child handed over, a parked child orphaned, a
// grandchild handed over beside its parent and a queued root adopted each bring what was decided
// on them to this task with nothing moved, in whatever order their admissions run.
//
// The text names no generation: a start's task waits on its claim and is prompted whenever that
// claim is next ready, which can be generations later, and the one architect session of the root
// reads it then as what a person decided on its tree. It deletes only the rows ForgetSuperseded
// forgets: the caller enqueues the task with the record of what it named (record.KeptDecisions)
// and claims those rows for it in the same transaction (EnqueueNaming). A catch-up that published
// tells what it named (Store.ForgetKeptDecisions) and a start's task tells it at the confirmation
// of the delivery the claim queued it as; one that reached no architect hands it over
// (HandOverKept). Both results are zero when there is nothing to name.
func ParkedDecisionTask(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue) (string, *record.KeptDecisions, error) {
	decisions, err := store.UnclaimedKept(ctx, tx, root.Key)
	if err != nil {
		return "", nil, err
	}
	var owed record.KeptDecisions
	for _, d := range decisions {
		owed.Decisions = append(owed.Decisions, d.Mark())
	}
	approvals, err := ForgetSuperseded(ctx, tx, store, root.Key, owed)
	if err != nil {
		return "", nil, err
	}
	task, kept := KeptDecisionsTask(approvals, root.Key, owed)
	if task == "" {
		return "", nil, nil
	}
	return task, &kept, nil
}

// KeptApprovals is the record's approvals a list of kept decisions is asked of: those of each
// issue a decision was made on, by issue and then step (record.DesignApproval).
type KeptApprovals map[string]map[record.DesignStep]record.DesignApproval

// ReadKeptApprovals reads in tx the approvals owed is asked of (KeptApprovals), in one read
// (record.Store.Approvals), and writes nothing: a delivery's read-only transaction reads them so
// (the daemon's readNoticeTree). An issue with no approval recorded has no entry, which
// approvalOfStep reads as none.
func ReadKeptApprovals(ctx context.Context, tx pgx.Tx, store record.Store, owed record.KeptDecisions) (KeptApprovals, error) {
	var issues []string
	for _, d := range owed.Decisions {
		if !slices.Contains(issues, d.Issue) {
			issues = append(issues, d.Issue)
		}
	}
	return store.Approvals(ctx, tx, issues)
}

// ForgetSuperseded reads the approvals owed is asked of (ReadKeptApprovals) and deletes in tx the
// row of every decision of owed that is no longer the person's word (keptSuperseded,
// SupersedingApproval), and returns the approvals it read, for the caller to render the task from
// (KeptDecisionsTask). It is the write half of a kept-decisions task, and every caller that renders
// one at a start, a ready or a send calls it first; the delivery of a catch-up, whose read is
// read-only, renders from ReadKeptApprovals and deletes nothing.
//
// A decision that is no longer the person's word is forgotten: a changes request that a later
// approval followed, or an approval the record no longer holds, since a later approval took its
// place. Nothing of the decision is left to tell. A row another tree's claim still holds is not
// this tree's to delete, and it stays (Store.ForgetKeptDecisions).
func ForgetSuperseded(ctx context.Context, tx pgx.Tx, store record.Store, tree string, owed record.KeptDecisions) (KeptApprovals, error) {
	approvals, err := ReadKeptApprovals(ctx, tx, store, owed)
	if err != nil {
		return nil, err
	}
	var spent record.KeptDecisions
	for _, d := range owed.Decisions {
		if keptSuperseded(approvals[d.Issue], d) != nil {
			spent.Decisions = append(spent.Decisions, d)
		}
	}
	if len(spent.Decisions) > 0 {
		if err := store.ForgetKeptDecisions(ctx, tx, tree, spent, 0); err != nil {
			return nil, err
		}
	}
	return approvals, nil
}

// KeptDecisionsTask is the text that names owed to the architect of tree, and the part of owed it
// names (kept), rendered from approvals (ReadKeptApprovals) and writing nothing. It is the one
// wording a start task and a catch-up both use (ParkedDecisionTask), the one a held task is written
// back to when the task waits to be sent (supervise's Deps.RootTask, the daemon's rootTask,
// NarrowRootTask), and the one a catch-up is written again in when it is delivered (the daemon's
// readNoticeTree): a task that names nothing is "", which is retired rather than sent.
//
// Each decision is asked in the loop that writes it whether it is still the person's word
// (SupersedingApproval), so no task can name a kept decision that nobody asked about. A kept
// decision is asked as its relay is: at the version reviewed, at its own place in Dispatch's log
// and of the document reviewed (record.DecisionMark.Version, Seq, At and Artifact, which the
// outbox's parkDecision keeps from the notice's Version, Review and Artifact).
func KeptDecisionsTask(approvals KeptApprovals, tree string, owed record.KeptDecisions) (string, record.KeptDecisions) {
	var kept record.KeptDecisions
	named := make([]string, 0, len(owed.Decisions))
	for _, d := range owed.Decisions {
		if keptSuperseded(approvals[d.Issue], d) != nil {
			continue
		}
		kept.Decisions = append(kept.Decisions, d)
		named = append(named, fmt.Sprintf("%s (%s by %s)", d.Ref, d.Decision, d.Actor))
	}
	if len(named) == 0 {
		return "", kept
	}
	return fmt.Sprintf("While nobody in %s's tree could hear it, a person decided on the tree: %s. Read each before you continue.",
		tree, strings.Join(named, "; ")), kept
}

// keptSuperseded is what took the place of the kept decision mark (SupersedingApproval), nil while
// it stands, asked of approvals, the record's approvals of the issue it was made on. It is asked of
// the step whose document its reference names (RefSuperseded), at the version reviewed, at the
// review's place in Dispatch's log and of the document reviewed, as the relay of the same decision
// is asked (NoticeSuperseded). A row kept with no version is asked at the version approved, and
// one kept with no document is asked of whichever document the record holds. A reference that
// names no step's document is asked of no record, and stands.
func keptSuperseded(approvals map[record.DesignStep]record.DesignApproval, mark record.DecisionMark) *Supersession {
	return RefSuperseded(approvals, mark.Issue, mark.Ref, Decision{Kind: mark.Decision, Artifact: mark.Artifact,
		Version: mark.Version, Mark: record.EventMark{Seq: mark.Seq, At: mark.At}})
}

// ParkedDecisionTask is ParkedDecisionTask over the engine's store.
func (e *Engine) ParkedDecisionTask(ctx context.Context, tx pgx.Tx, root record.Issue) (string, *record.KeptDecisions, error) {
	return ParkedDecisionTask(ctx, tx, e.store, root)
}

// EnqueueNaming enqueues payload for issue, due at, a root-architect start or a catch-up notice
// whose task names kept of what tree is owed (ParkedDecisionTask), and claims those rows for that
// outbox row in the same transaction (Store.ClaimKeptDecisions), so no other start or catch-up of
// that tree names them until that row settles them: a catch-up that published tells them, a start
// whose task the claim queued leaves them to that delivery's confirmation, and a row that reached
// no architect hands them over (HandOverKept). A nil kept enqueues payload as enqueueAt does.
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
// claims on (Store.MoveKeptClaims). It runs in the caller's transaction, over the engine's store.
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
		hears, err := ArchitectHears(ctx, tx, e.store, *root)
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
// for an admission slot (record.WaitsForSlot). It is the one reading of that question the daemon
// has, so the hand-over of what a row named (HandOverKept) and the hold of a root architect's task
// that names decisions (supervise's Deps.RootHears, the daemon's rootHears) never drift: a root
// that hears is told at once, and one that does not keeps what it is owed until it runs again.
func ArchitectHears(ctx context.Context, tx pgx.Tx, store record.Store, root record.Issue) (bool, error) {
	if !ArchitectHearsSlotted(root) {
		return false, nil
	}
	waits, err := record.WaitsForSlot(ctx, tx, store, root)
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

// stepRef is the Dispatch reference of a design document of issue key: the issue's spec for the
// spec step, and the slug Dispatch files the Verification document under for the criteria step. A
// person's decision is kept and relayed under it (record.ParkedDecision.Ref, the outbox's
// parkDecision), and the newest decision per reference is the one kept, so the two documents of
// one root answer to two references, or each person's decision would replace the other's.
func stepRef(key string, step record.DesignStep) string {
	if step == record.DesignStepCriteria {
		return dispatch.DocumentRef(key, false, dispatch.VerificationSlug)
	}
	return dispatch.DocumentRef(key, true, "")
}

// refStep is the design step whose document ref names on issue key, the one stepRef gives it, and
// false for a reference that names no step's document (an ask's or a comment's). It is how a
// sender that holds only a decision's reference (record.ParkedDecision.Ref, record.Notice.Ref)
// finds the step SupersedingApproval asks of (RefSuperseded).
func refStep(key, ref string) (record.DesignStep, bool) {
	for _, step := range record.DesignSteps {
		if stepRef(key, step) == ref {
			return step, true
		}
	}
	return "", false
}

// itemRef is the Dispatch reference of an ask or comment of an issue.
func itemRef(key, kind, id string) string { return "dispatch://" + key + "/" + kind + "/" + id }
