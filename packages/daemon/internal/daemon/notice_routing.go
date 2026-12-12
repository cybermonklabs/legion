package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// noticeSummary is the one-line message a notice is published with, "<kind> on <issue>": the
// summary the listener shows and echoes back in a role-lane exception, which parseNoticeSummary
// reads.
func noticeSummary(kind record.NoticeKind, issue string) string {
	return string(kind) + noticeSummarySeparator + issue
}

// parseNoticeSummary is the kind and issue noticeSummary wrote into summary, and whether it did.
func parseNoticeSummary(summary string) (record.NoticeKind, string, bool) {
	kind, issue, found := strings.Cut(summary, noticeSummarySeparator)
	return record.NoticeKind(kind), issue, found && kind != "" && issue != ""
}

const noticeSummarySeparator = " on "

// noticeOrigin is the origin every controller notice the outbox publishes carries (markedNotice).
const noticeOrigin = "daemon"

// markedNotice is a controller notice as the outbox publishes it:
// the notice, with `"origin": "daemon"`, its class (record.NoticeClass), and `key`, the outbox key
// it was published under (record.OutboxKey), at the payload's top level. The class is `wake` or
// `escalation`. Alerts go to the alert route, never the controller; without a topic, they are
// logged as undelivered (controllerNotice). The delivery is a hint and no proof: the
// controller's plugin reads the notice under `key` back from the daemon with its controller grant
// and shows the notice the daemon answers, never the hint's own body, so a session that copies
// this shape delivers nothing. The mark is added at the publish, so a row an earlier release
// queued is marked too and the stored row's shape does not move.
// packages/contracts/fixtures/daemon-notice holds the published texts, which pi-envoy's tests read.
type markedNotice struct {
	record.Notice
	Origin string             `json:"origin"`
	Class  record.NoticeClass `json:"class"`
	Key    string             `json:"key"`
}

// errNoticeWaits is a notice held for its architect: the architect holds no role while its claim
// can hold it again, or an earlier notice held for the same architect has not gone yet, and a later
// one must not overtake it. The row is tried again on the outbox's backoff, logged once, or,
// while the wake pacing holds its architect's launch, at that launch's turn or parkedWakeBound
// on, whichever comes first (wakeForDelivery's turn, parkedWait).
var errNoticeWaits = wait.New("the notice waits for its architect")

// errNoticeUnroutable is a notice whose architect cannot be resolved from the record: its issue is
// not recorded, has no tree or no recorded root, or its keys make no claim token. readNoticeRoute
// decides it, once, when it reads the tree. Retrying cannot change the record and the outbox has
// no dead-letter path, so the row finishes undelivered with one log line.
var errNoticeUnroutable = errors.New("the notice has no architect to go to")

// errNoticeRowGone is a notice row, or a controller notice row, deleted while the runner held its
// claim: a catch-up naming no kept decisions that a newer ready dropped
// (record.Store.DropCatchUps; a catch-up carrying kept decisions is kept while a row of its
// telling holds a claim), or a changes request, or its relay to the controller, the person's
// approval followed that a clear of its generation dropped (record.Store.DropOutboxRows).
var errNoticeRowGone = errors.New("the notice row was deleted under its lease")

// changesSuperseded is a changes request the person's approval followed: the gates stillOwed read
// record an approval of the document reviewed, at the version the request reviewed or a later
// one, given after the review (workflow.NoticeSuperseded). approved is the version approved,
// which the line that finishes the row names. Only an approval replaces a changes request, so
// the predicate's answer for one always names it (workflow.Supersession.By).
type changesSuperseded struct{ approved int }

func (s changesSuperseded) Error() string {
	return fmt.Sprintf("the person approved version %d of the document after the changes request", s.approved)
}

// stillOwed reads in tx, the caller's repeatable-read snapshot, whether row's publish is still
// owed: the row is still in the outbox under its lease (errNoticeRowGone when it is not), and,
// when its payload, a notice or a controller notice, holds a person's changes request
// (record.ChangesRequest), that request is still the person's word (changesSuperseded when it is
// not), asked of the gates of row's issue as tx holds them (workflow.NoticeSuperseded). The two
// are read in one snapshot because a clear of the row's generation asks each changes request
// queued on the issues it clears while their gates stand, deletes each row the person's approval
// followed, and then deletes the gates, those of a request it found standing included, whose row
// it keeps (workflow.Engine.ClearGeneration). A snapshot taken before the clear finds the row and
// the approval both; one taken after it finds a row the approval followed gone, and asks a row
// still there of the gates as they stand then. Read apart, the row could be read before the clear
// and the gates after it, and a request the approval followed would read as the person's word. It
// is the one read the delivery of a notice (readNoticeTree) and the publish of a relay to the
// controller (controllerNotice) make before they publish.
func (r *outbox) stillOwed(ctx context.Context, tx pgx.Tx, row record.OutboxRow, payload record.OutboxPayload) error {
	leased, err := r.records.OutboxLeased(ctx, tx, row.ID, row.LeaseToken)
	if err != nil {
		return err
	}
	if !leased {
		return errNoticeRowGone
	}
	request, asks := record.ChangesRequest(payload)
	if !asks {
		return nil
	}
	gates, err := r.records.GatesOf(ctx, tx, row.Issue)
	if err != nil {
		return err
	}
	if superseded := workflow.NoticeSuperseded(gates, r.gatedSteps, row.Issue, request, record.DecisionDesignChangesRequested); superseded != nil {
		return changesSuperseded{approved: superseded.By.Version}
	}
	return nil
}

// noticeRoute is what routes a notice of a tree: the tree's project token, its root, and every
// issue of the tree whose key makes a claim token, by key. An issue whose key makes no claim token
// owns nothing, so it is left out: a walk that meets it ends at the root, and an earlier notice of
// it holds nothing back.
type noticeRoute struct {
	project string
	root    record.Issue
	issues  map[string]record.Issue
}

// treeSnapshot is one read of a notice's tree: its route, the fence, the tree's unfinished notices
// written before the row, oldest first, and whether the tree holds its work (holdsWork: the
// deployment's hold is `work` and the tree's standing design gate stands closed on the record,
// workflow.GateHoldsWork, the rule the workflow's wakes of a released owner read too).
// holdsWork is read only under `work` and where the delivery asks it (asksTheGate), and is false
// where it is not read. The owner walk, the fence, the linger check and the work hold's
// wait of a notice of the owner's acceptance all see this one state, so a reparent or a move of
// the issue committing meanwhile cannot show them half of itself.
type treeSnapshot struct {
	noticeRoute
	earlier   []record.OutboxRow
	holdsWork bool
	// phaseRead is a close-wait notice's issue as this read found it, and when; nil for a notice
	// of every other kind (closeWaitHolds).
	phaseRead *closeWaitRead
}

// heldForTheOwner is whether the work hold holds notice, of issue: the tree holds its work, and the
// notice tells issue's architect that issue waits in its own acceptance
// (workflow.TellsOwnersAcceptance, the owner-step of that acceptance among them). No architect is
// told to start its own acceptance, the owner's place, while the hold stands: the notice waits,
// and every later notice of the architect passes it (earlierNoticeFor).
func (tree treeSnapshot) heldForTheOwner(issue record.Issue, notice record.Notice) bool {
	return tree.holdsWork && workflow.TellsOwnersAcceptance(issue, notice)
}

// asksTheGate is whether the delivery of notice, of issue, reads holdsWork: the composition of a
// catch-up reads it, and leaves out the clause that asks for the architect's own acceptance while
// the gate holds work (notice.CatchUp, workflow.TreeCatchUp), and heldForTheOwner reads it of issue
// and of the issue of each earlier row (earlierNoticeFor), and is false of an issue that does not
// stand in accepting (workflow.TellsOwnersAcceptance). So the tree's gate needs no read where the
// notice is no catch-up and neither issue nor any earlier row's issue stands in accepting.
func (tree treeSnapshot) asksTheGate(issue record.Issue, notice record.Notice) bool {
	if notice.CatchUp != nil || issue.Phase == phase.Accepting {
		return true
	}
	for _, earlier := range tree.earlier {
		if tree.issues[earlier.Issue].Phase == phase.Accepting {
			return true
		}
	}
	return false
}

// closeWaitHolds is whether a notice of kind is still true of issue (holds), and whether the
// delivery judges a notice of kind on its issue at all (judged, readNoticeTree); where a judged
// notice does not hold, the delivery finishes the row with nothing published (deliverNotice). Only
// the two close-wait notices are judged, each queued on the issue it is about to tell the owning
// architect of a wait in that issue's close (workflow's close_wait.go). close-wait-standing, which
// the workflow queues from tellEachStanding, tells what the issue still waits for in verifying, so
// it holds only while the issue is in verifying. close-wait-no-result tells that checks of the
// issue have no result, which holds while the issue is in the workflow (record.InWorkflow), an
// open next change included: the workflow queues it in verifying (closeNoResultAtRead,
// tellAtOnce) and, where no role runs the checks after the merge, on an open next change too
// (tellAtOnce, through judgeOpenChange). The delivery cannot tell those forms apart: not by the
// project's production check setting, since a check opened under a role keeps that role after the
// setting goes off, and not by record.OnNextChange, which stays true after a person closes the
// issue during a next change (workflow's endTaskWithLeave writes phase done and keeps the change).
// So that kind is judged by record.InWorkflow alone, and its verifying form is still published on
// an open next change. close-waits is not judged: its set-back form is queued on the issue of the
// architect whose done was set back (workflow's architectsDoneSetBack), so its row's issue says
// nothing of whether it still holds. For a notice that is not judged, holds is false and nothing
// reads it.
func closeWaitHolds(kind record.NoticeKind, issue record.Issue) (holds, judged bool) {
	switch kind {
	case record.CloseWaitStandingNotice:
		return issue.Phase == phase.Verifying, true
	case record.CloseWaitNoResultNotice:
		return record.InWorkflow(issue), true
	}
	return false, false
}

// closeWaitRead is a close-wait notice's issue as the delivery's read of its tree found it
// (readNoticeTree): whether the notice holds of it (closeWaitHolds), its phase, its lifecycle
// status in the daemon's record, and the moment of that read by the runner's clock. The delivery
// drops the notice where it does not hold (deliverNotice), and the line that ends the row names
// its phase, its status and that moment (fields).
type closeWaitRead struct {
	holds  bool
	phase  phase.Phase
	status string
	at     time.Time
}

func (c closeWaitRead) fields() []any {
	return []any{"phase", c.phase, "status", c.status, "phase_read_at", c.at}
}

// recomposedCatchUp is what the delivery's own read states of a catch-up in place of what the row
// was written with: the record half (workflow.TreeCatchUp), the notice's reason, and Decided.
// withheld is whether that Decided leaves out the kept approval the row claims because the told
// standing alone withholds it (workflow.KeptApprovalWithheld), which the row's payload does not
// carry and the delivery marks under the row's key before it publishes that Decided
// (withheldKept).
type recomposedCatchUp struct {
	tree     record.CatchUpTree
	reason   string
	decided  string
	withheld bool
}

// readNoticeTree reads row's tree in one repeatable-read transaction: whether the row's publish is
// still owed (stillOwed: the row is still in the outbox under its lease, and a changes request is
// still the person's word), row's issue and the tree's route (readNoticeRoute), the fence, and,
// under `work` and where the delivery reads it (asksTheGate), the tree's standing design gate, the
// live gate every fence of the hold reads (treeGate), read here in the same snapshot as the issue
// whose phase the hold's wait reads. A row deleted under its lease is errNoticeRowGone, a changes
// request the person's approval followed is changesSuperseded, and a notice it cannot route is
// errNoticeUnroutable.
// For a close-wait notice (closeWaitHolds) it keeps whether the notice holds of row's issue as
// this read holds it, with that issue's phase and status and the runner's clock just after that
// read (treeSnapshot.phaseRead), which the delivery judges the notice on.
// For a catch-up (payload.CatchUp) the same transaction composes again what the architect of
// row's issue owns (workflow.TreeCatchUp, a pure read, for the issue the row is queued on, as
// workflow.QueueCatchUp composed it: a root's whole tree, a child's own issue and every issue
// under it, so a child's architect is never told the whole tree), and what the architect is told
// is the record at this read, the one the owner walk and the fence see, rather than at the moment
// the row was queued: a gate registered between the two reached the architect at its old version
// (dispatch://INFRA-2819). The composition is told the gate this read holds (holdsWork), so the
// reason names no issue waiting for the architect's own acceptance while the tree holds its work,
// whether or not the record's hold stands yet. A child's catch-up claims no kept decision, so it
// carries no Kept and Decided stays empty. The reason it composes keeps the sentence of what the
// architect's last process ended that the row was queued with (record.CatchUp.Relaunch,
// workflow.CatchUpReason): that sentence is of what ended before the launch, which this read does
// not restate. It writes Decided again from the decisions the row claimed (Kept), each asked of the
// gates this read holds (workflow.ReadKeptGates, workflow.KeptDecisionsTask), so a kept decision
// that stopped being the person's word while the row waited (workflow.SupersedingApproval) drops
// from the text. It deletes nothing: the row's queueing claimed those decisions, and its settling
// stays keyed to the whole of Kept, so the publish forgets a dropped decision with the rest, but
// for one row. A kept approval that the told standing alone withholds from the text
// (workflow.KeptApprovalWithheld) has a row that nothing has ended, and the settling keeps it
// (settleTold). Whether Decided withheld it so is answered here, of the gates Decided is written
// from and in the same snapshot, so the answer is this attempt's text's own, and the delivery
// marks it before that text is published (withheldKept, which says why the mark cannot wait for
// the answer). A catch-up an earlier release queued with Decided and no Kept is told as its row
// holds it. It is nil for every other notice. The transaction stays read-only.
func (r *outbox) readNoticeTree(ctx context.Context, row record.OutboxRow, payload record.Notice) (record.Issue, treeSnapshot, *recomposedCatchUp, error) {
	var issue record.Issue
	var tree treeSnapshot
	var recomposed *recomposedCatchUp
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.stillOwed(ctx, tx, row, payload); err != nil {
			return err
		}
		var err error
		if issue, tree.noticeRoute, err = r.readNoticeRoute(ctx, tx, row.Issue, map[string]noticeRoute{}); err != nil {
			return err
		}
		// The snapshot was taken at the transaction's first statement (stillOwed's), so every write
		// it holds committed before this moment of the runner's clock.
		if holds, judged := closeWaitHolds(payload.Kind, issue); judged {
			tree.phaseRead = &closeWaitRead{holds: holds, phase: issue.Phase, status: issue.Status, at: r.now().UTC()}
		}
		if tree.earlier, err = r.records.EarlierNotices(ctx, tx, tree.root.Key, row.ID); err != nil {
			return err
		}
		if r.holdIsWork() && tree.asksTheGate(issue, payload) {
			gate, err := r.treeGateTx(ctx, tx, tree.root.Key)
			if err != nil {
				return err
			}
			_, tree.holdsWork = workflow.GateHoldsWork(r.gateHold, gate)
		}
		if payload.CatchUp == nil {
			return nil
		}
		state, reason, err := workflow.TreeCatchUp(ctx, tx, r.records, r.gatedSteps, issue, tree.holdsWork)
		if err != nil {
			return err
		}
		recomposed = &recomposedCatchUp{tree: state, reason: workflow.CatchUpReason(payload.CatchUp.Relaunch, reason),
			decided: payload.CatchUp.Decided}
		if kept := payload.CatchUp.Kept; kept != nil {
			gates, err := workflow.ReadKeptGates(ctx, tx, r.records, tree.root.Key, *kept)
			if err != nil {
				return err
			}
			recomposed.decided, _ = workflow.KeptDecisionsTask(gates, r.gatedSteps, tree.root.Key, *kept)
			recomposed.withheld = workflow.KeptApprovalWithheld(gates, r.gatedSteps, tree.root.Key, kept.KeptApproval)
		}
		return nil
	}); err != nil {
		return record.Issue{}, treeSnapshot{}, nil, fmt.Errorf("read the tree of notice row %d: %w", row.ID, err)
	}
	return issue, tree, recomposed, nil
}

// readNoticeRoute reads in tx the tree of the issue key names, and returns the issue as the tree's
// own issue set holds it with the tree's route. routes holds the routes already read by tree root
// and keeps the ones read here, so a caller routing several notices in one transaction reads each
// tree once. A notice is unroutable when its issue is not recorded, has no
// tree or no recorded root, or its keys make no claim token.
func (r *outbox) readNoticeRoute(ctx context.Context, tx pgx.Tx, key string, routes map[string]noticeRoute) (record.Issue, noticeRoute, error) {
	if !claim.IsIssueKey(key) {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: %q is not an issue key", errNoticeUnroutable, key)
	}
	recorded, err := r.records.Issue(ctx, tx, key)
	if err != nil {
		return record.Issue{}, noticeRoute{}, err
	}
	if recorded == nil {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: workflow issue %s is not recorded", errNoticeUnroutable, key)
	}
	if recorded.Tree == "" {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: issue %s has no tree root", errNoticeUnroutable, key)
	}
	if route, ok := routes[recorded.Tree]; ok {
		return route.issues[key], route, nil
	}
	var route noticeRoute
	if route.project, err = claim.ProjectToken(recorded.Project); err != nil {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: %w", errNoticeUnroutable, err)
	}
	members, err := r.records.TreeIssues(ctx, tx, recorded.Tree)
	if err != nil {
		return record.Issue{}, noticeRoute{}, err
	}
	route.issues = record.TreeByKey(members)
	var ok bool
	if route.root, ok = route.issues[recorded.Tree]; !ok {
		return record.Issue{}, noticeRoute{}, fmt.Errorf("%w: the root %s of %s is not recorded", errNoticeUnroutable, recorded.Tree, key)
	}
	routes[recorded.Tree] = route
	return route.issues[key], route, nil
}

// earlierNoticeFor is the oldest of tree's earlier notices that goes to architect as the claims
// run now — its id, the moment it is due, and whether it is a catch-up the wake pacing still
// holds in its queue — or 0, the zero moment and false when there is none. Each earlier notice's
// architect is resolved again rather than recorded when it was held, since a sub-architect can
// start or end while it waits, and by the rule its own publish follows (noticeArchitect). An
// earlier row whose architect cannot be resolved is no architect's, so it holds back no later
// notice; it finishes on its own attempt (notice). Nor does an earlier row the work hold holds
// (heldForTheOwner): it waits for the gate's opening, which can be days, and every other notice
// of its architect goes meanwhile.
//
// The moment is what the row behind it waits for: an earlier row the wake pacing holds is due
// minutes out — at the moment the pacing reserved for a catch-up (record.Notice.PacedAt), or, for
// a row waiting out its architect's parked launch, at that launch's turn or parkedWakeBound on,
// whichever comes first (parkedWait) — and the row behind it runs once, then (deliverNotice's
// wait.Until), rather than climbing its backoff to it. So a park that ends before its turn holds
// the row behind it for at most the bound as well. A catch-up the pacing still holds in its
// queue is due at no moment until the pacer lets its place out (record.CatchUpIsHeld): held is
// true for it and the moment is the zero time, and the row behind it waits for the pacer's
// estimate of that place instead (deliverNotice).
func earlierNoticeFor(tree treeSnapshot, architect claim.Token, runs func(claim.Token) bool) (earlier int64, due time.Time, held bool) {
	for _, other := range tree.earlier {
		payload, err := record.DecodeOutboxPayload(other)
		if err != nil {
			continue
		}
		notice, ok := payload.(record.Notice)
		if !ok {
			continue
		}
		issue, ok := tree.issues[other.Issue]
		if !ok || tree.heldForTheOwner(issue, notice) {
			continue
		}
		if owner, err := noticeArchitect(tree.project, tree.issues, issue, notice, runs); err == nil && owner == architect {
			if record.CatchUpIsHeld(other.NextAt) {
				return other.ID, time.Time{}, true
			}
			return other.ID, other.NextAt, false
		}
	}
	return 0, time.Time{}, false
}

// noticeArchitect is the architect claim notice, of issue in tree, goes to. A catch-up goes to the
// architect of its own issue and to no other: it states what that architect owns
// (workflow.QueueCatchUp, which queues it on that issue), so a child's catch-up that walked up to
// the architect above it while the child's own architect was stopped would be read there as that
// architect's own state. It waits for its architect, and finishes undelivered once that claim
// will not hold its role again or, for a child's catch-up, once the child is out of the workflow
// by its status or its phase (deliverNotice's record.InWorkflow), since a park leaves that claim
// suspended rather than ended. A root's catch-up gets no such check: besides the endings every
// notice has, catchUpSuperseded, stoppedWithTree and architectEnded end it. An owner-step goes to
// the owner of its issue's acceptance by rule (record.OwnerClaim), the issue's own architect,
// whether its claim runs or not, since the acceptance is that owner's and no architect above it
// is told it: it waits for that claim, as a catch-up does. Every other notice
// goes to the architect that owns its issue (record.OwningArchitect), by runs, from the issue's
// parent for a notice the architect above it must hear (record.NoticeStartsAtParent). The
// publish (deliverNotice), the fence (earlierNoticeFor) and a ready's release (releaseWaiting)
// all ask this, so each finds a notice the same architect. project is the tree's claim project
// token.
func noticeArchitect(project string, tree map[string]record.Issue, issue record.Issue, notice record.Notice, runs func(claim.Token) bool) (claim.Token, error) {
	if notice.CatchUp != nil || notice.Kind == record.OwnerStepNotice {
		return claim.NewToken(project, issue.Key, claim.RoleArchitect)
	}
	return record.OwningArchitect(project, tree, issue, record.NoticeStartsAtParent(notice.Kind, notice.Role), runs)
}

// holdsRole is whether held's claim keeps its role through the decision in flight: the record's
// rule holds (supervise.HoldsRole: it has not ended, and it is not suspended unless the idle
// release or the work hold suspended it), and that decision is not stopping its process for good
// (supervise.ClaimView's Stopping) — a suspension, a failure, a release. The owner walk reads it,
// so no notice but a catch-up is routed to a sub-architect whose session is being stopped: such a
// notice goes on up the tree while the stop runs. It goes on up after the stop too, unless the
// stop is the idle release's, whose released claim holds its role again (supervise.HoldsRole); the
// work hold stops no architect. A catch-up waits for the architect of its own issue
// (noticeArchitect).
func holdsRole(held supervise.ClaimView) bool {
	return supervise.HoldsRole(held.State, held.SuspendedBy) && !held.Stopping
}

// supervisedClaim is token's claim as this daemon supervises it, or the zero view, whose state is
// "", when it does not supervise it. It is the machine's View, which never waits on a decision in
// flight: the outbox runs one row at a time, and an architect's relaunch can hold its machine for
// minutes while the runtime waits out its pods. It finds the machine without the supervisor's lock
// (supervisor.supervisedMachine), so it never waits on a supervisor.Create either, which holds that
// lock while its admission waits on the fact lock (intake.SerializeFacts). Two of its readers hold
// the fact lock, and would wait on such a Create until PostgreSQL ended their transaction: the end
// of a conflict notice (conflictRoleMessage) and the end of a merge-forward ask
// (endMergeForwardAsk). Its other readers hold no fact lock, and would wait out the Create's store
// write.
func (r *outbox) supervisedClaim(token claim.Token) supervise.ClaimView {
	machine, ok := r.supervisor.supervisedMachine(token)
	if !ok {
		return supervise.ClaimView{}
	}
	return machine.View()
}

// claimState is the state of token's claim, or "" when this daemon does not supervise it.
func (r *outbox) claimState(token claim.Token) supervise.ClaimState {
	return r.supervisedClaim(token).State
}

// holdsItsRole is holdsRole for token's claim: the outbox's runs for the owner walk
// (record.OwningArchitect).
func (r *outbox) holdsItsRole(token claim.Token) bool {
	return holdsRole(r.supervisedClaim(token))
}

// architectEnded says why the owning architect's claim, in state, has ended for a notice of tree,
// or "" when its claim can hold the role again: a lingering tree's architects are suspended, and a
// closed tree's retired, until re-admission, which starts each with the tree's record rather than
// the notices of its close. The caller then asks architectComing whether the architect is coming
// all the same.
func architectEnded(tree treeSnapshot, state supervise.ClaimState) string {
	if tree.root.Lingers() {
		return "its tree lingers or has closed"
	}
	if record.ClaimEnded(state) {
		return "its claim has failed, retired, or is not supervised"
	}
	return ""
}

// architectComing says whether the owning architect named by token, whose claim has ended at
// state (record.ClaimEnded: this daemon supervises none, or it failed or retired), is coming all
// the same: its tree does not linger, and a start of it that brings work is still queued
// (workflow.ArchitectStartPending, read with no claim, which asks the same question of the sweep:
// is the addressee coming, not is it here). A failed child architect is such a case: its child's
// next phase start brings it back (workflow's reviveArchitect). For a claim this daemon supervises
// none of, it is coming too once it has made its claim since the caller read none. A notice for
// such an architect is held until it comes (noticeAnswered): finished, it would be recorded as
// delivered to nobody, and a record that tells once a generation (the branch-refused notice) would
// then silence every later row. The architect's issue is the tree issue token names; a token that
// names none of them is not coming.
//
// state is the claim the caller read once, for architectEnded too, so both checks read one claim:
// a start that made its claim between two reads would be gone to architectEnded and here to the
// first check, and the notice would finish undelivered to an architect that had just come. For a
// claim this daemon supervises none of, the claim is read again after the start rows, the order a
// role run is read in (record.Postgres.RoleRuns): a start makes its claim (supervisor.Create)
// before the outbox finishes its row, so a start the rows no longer show has its claim by the
// second read. Read before the rows alone, a start that ran between the two reads would show in
// neither, and the notice would finish undelivered to an architect that had just come. A failed or
// retired claim is read no second time: it is never empty, so the second read would hold the
// notice for ever; it is coming only while a start that brings it work is queued.
func (r *outbox) architectComing(ctx context.Context, tree treeSnapshot, token claim.Token, state supervise.ClaimState) (bool, error) {
	if tree.root.Lingers() || !record.ClaimEnded(state) || r.pool == nil || r.records == nil {
		return false, nil
	}
	for _, issue := range tree.issues {
		owner, err := claim.NewToken(tree.project, issue.Key, claim.RoleArchitect)
		if err != nil || owner != token {
			continue
		}
		var coming bool
		err = store.TransactWith(ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			run, err := r.records.RoleRun(ctx, tx, token, issue, claim.RoleArchitect)
			if err != nil {
				return err
			}
			run.Claim = nil
			_, coming = workflow.ArchitectStartPending(issue, 0, run)
			return nil
		})
		if err != nil {
			return false, err
		}
		return coming || (state == "" && r.claimState(token) != ""), nil
	}
	return false, nil
}

// stoppedWithTree says whether the owning architect of a notice, its claim held, has stopped with
// its finished tree: the tree lingers or has closed (lingers), and the claim holds its role no
// longer (holdsRole), as the close suspended it, or is suspending it now, or it failed or retired.
// Nothing more is sent to such an architect, not even through the Envoy registration its stopped
// session left behind: re-admission starts it with the tree's record rather than the notices of its
// close.
func stoppedWithTree(lingers bool, held supervise.ClaimView) bool {
	return lingers && !holdsRole(held)
}
