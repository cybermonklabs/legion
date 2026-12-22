package daemon

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// noticeSummary is the one-line message Envoy shows alongside the notice payload.
func noticeSummary(kind record.NoticeKind, issue string) string {
	return string(kind) + " on " + issue
}

// noticeOrigin is the origin every controller notice the outbox publishes carries (markedNotice).
const noticeOrigin = "daemon"

// markedNotice is a controller notice as the outbox publishes it:
// the notice, with `"origin": "daemon"`, its class (record.NoticeClass), and `key`, the outbox key
// it was published under (record.OutboxPublishKey), at the payload's top level. The class is
// `wake` or `escalation`. Alerts go to the alert route, never the controller; without a topic, they are
// logged as undelivered (controllerNotice). The controller's plugin shows the delivery to the
// session as Envoy delivered it, mark included; the mark proves nothing, since a session can write
// the same shape, and the daemon's read of a published notice (api's controllerNoticeRead) answers
// a caller that asks. The mark is added at the publish, so a row an earlier release queued is
// marked too and the stored row's shape does not move.
// packages/contracts/fixtures/daemon-notice holds the published texts, which pi-envoy's tests read.
type markedNotice struct {
	record.Notice
	Origin string             `json:"origin"`
	Class  record.NoticeClass `json:"class"`
	Key    string             `json:"key"`
}

// errNoticeUnroutable is a notice whose architect cannot be resolved from the record: its issue is
// not recorded, has no tree or no recorded root, or its keys make no claim token.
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
// and the gates after it, and a request the approval followed would read as the person's word.
// This also judges legacy parked decisions in controller-notice rows, now sent to the architect.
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

// noticeRoute is what routes a notice of a tree: the tree's project token, its root, every issue
// of the tree whose key makes a claim token, by key, and coming, which says of each architect of
// the tree whose session had ended when the route was read (record.SessionEnded) whether a start
// that brings it work was queued (architectsComing), as the owner walk weighs such a claim
// (ownerRuns).
// An issue whose key makes no claim token owns nothing, so it is left out: a walk that meets it
// ends at the root, and an earlier notice of it holds nothing back.
type noticeRoute struct {
	project string
	root    record.Issue
	issues  map[string]record.Issue
	coming  map[claim.Token]bool
}

// treeSnapshot is one read of the notice's route and its issue's current wait.
type treeSnapshot struct {
	noticeRoute
	// phaseRead is a close-wait notice's issue as this read found it, and when; nil for a notice
	// of every other kind (closeWaitHolds).
	phaseRead *closeWaitRead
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
// setting goes off, and not by record.OnNextChange, which stays true after a person parks the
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
// still the person's word), row's issue and the tree's route (readNoticeRoute), then the fence. A
// row deleted under its lease is errNoticeRowGone, a changes request the person's approval
// followed is changesSuperseded, and a notice it cannot route is errNoticeUnroutable.
// For a close-wait notice (closeWaitHolds) it keeps whether the notice holds of row's issue as
// this read holds it, with that issue's phase and status and the runner's clock just after that
// read (treeSnapshot.phaseRead), which the delivery judges the notice on.
// For a catch-up (payload.CatchUp) the same transaction composes again what the architect of
// row's issue owns (workflow.TreeCatchUp, a pure read, for the issue the row is queued on, as
// workflow.QueueCatchUp composed it: a root's whole tree, a child's own issue and every issue
// under it, so a child's architect is never told the whole tree), and what the architect is told
// is the record at this read, the one the owner walk and the fence see, rather than at the moment
// the row was queued: a gate registered between the two reached the architect at its old version
// (dispatch://INFRA-2819). A child's catch-up claims no kept decision, so it carries no Kept and
// Decided stays empty. The reason it composes keeps the sentence of what the architect's last
// process ended that the row was queued with (record.CatchUp.Relaunch,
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
		var queued record.OutboxPayload = payload
		if row.Kind == record.OutboxKindControllerNotice {
			queued = record.ControllerNotice(payload)
		}
		if err := r.stillOwed(ctx, tx, row, queued); err != nil {
			return err
		}
		var err error
		if issue, tree.noticeRoute, err = r.readNoticeRoute(ctx, tx, row.Issue); err != nil {
			return err
		}
		// The snapshot was taken at the transaction's first statement (stillOwed's), so every write
		// it holds committed before this moment of the runner's clock.
		if holds, judged := closeWaitHolds(payload.Kind, issue); judged {
			tree.phaseRead = &closeWaitRead{holds: holds, phase: issue.Phase, status: issue.Status, at: r.now().UTC()}
		}
		if payload.CatchUp == nil {
			return nil
		}
		state, reason, err := workflow.TreeCatchUp(ctx, tx, r.records, r.gatedSteps, issue)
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
// own issue set holds it with the tree's route, the starts queued for its architects whose sessions
// ended among it (architectsComing). A notice is unroutable when its issue is not recorded, has no
// tree or no recorded root, or its keys make no claim token.
func (r *outbox) readNoticeRoute(ctx context.Context, tx pgx.Tx, key string) (record.Issue, noticeRoute, error) {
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
	if route.coming, err = r.architectsComing(ctx, tx, route.project, route.issues); err != nil {
		return record.Issue{}, noticeRoute{}, err
	}
	return route.issues[key], route, nil
}

// noticeArchitect is the architect claim notice, of issue in tree, goes to. A catch-up goes to the
// architect of its own issue and to no other: it states what that architect owns
// (workflow.QueueCatchUp, which queues it on that issue), so a child's catch-up that walked up to
// the architect above it while the child's own architect was stopped would be read there as that
// architect's own state. It waits for its architect. An owner-step goes to
// the owner of its issue's acceptance by rule (record.OwnerClaim), the issue's own architect,
// whether its claim runs or not, since the acceptance is that owner's and no architect above it
// is told it: it waits for that claim, as a catch-up does. Every other notice
// goes to the architect that owns its issue (record.OwningArchitect), by runs, the outbox's
// ownerRuns over the tree's route, from the issue's parent for a notice the architect above it must
// hear (record.NoticeStartsAtParent). project is the tree's claim project token.
func noticeArchitect(project string, tree map[string]record.Issue, issue record.Issue, notice record.Notice, runs func(claim.Token) bool) (claim.Token, error) {
	if notice.Kind == record.CoreObligationOwnerNotice {
		ownerProject, ok := notice.Claim.Project()
		_, _, valid := notice.Claim.Cut()
		if !ok || !valid || ownerProject != project {
			return "", fmt.Errorf("obligation notice has no owner claim in project %s", project)
		}
		return notice.Claim, nil
	}
	if notice.CatchUp != nil || notice.Kind == record.OwnerStepNotice {
		return claim.NewToken(project, issue.Key, claim.RoleArchitect)
	}
	return record.OwningArchitect(project, tree, issue, record.NoticeStartsAtParent(notice.Kind, notice.Role), runs)
}

// holdsRole is whether held's claim keeps its role through the decision in flight: the record's
// rule holds (supervise.HoldsRole: it has not failed), and that decision is not
// stopping its process (supervise.ClaimView's Stopping) — an end, a failure, a release. The owner
// walk reads it (ownerRuns), so no notice but a catch-up is routed to a sub-architect whose session
// is being stopped: such a notice goes on up the tree while the stop runs, since a notice published
// to the role topic of a session being stopped is lost with that session (LEGION-650). Once an end
// has left the claim queued over the session it kept, the claim holds its role again, but the owner
// walk passes over it while no start that brings it work is queued (record.WalkHolds). A catch-up
// waits for the architect of its own issue (noticeArchitect).
func holdsRole(held supervise.ClaimView) bool {
	return supervise.HoldsRole(held.State) && !held.Stopping
}

// supervisedClaim returns the supervised machine's published view, or the zero view.
// Callers that must distinguish an evicted claim use heldClaim.
func (r *outbox) supervisedClaim(token claim.Token) supervise.ClaimView {
	if r.supervisor == nil {
		return supervise.ClaimView{}
	}
	machine, ok := r.supervisor.supervisedMachine(token)
	if !ok {
		return supervise.ClaimView{}
	}
	return machine.View()
}

// heldClaim reads a supervised view, or the stored view when its machine was evicted.
func (r *outbox) heldClaim(ctx context.Context, tx pgx.Tx, token claim.Token) (supervise.ClaimView, error) {
	if r.supervisor == nil {
		return supervise.ClaimView{}, nil
	}
	if machine, ok := r.supervisor.supervisedMachine(token); ok {
		return machine.View(), nil
	}
	if r.supervisor.store == nil {
		return supervise.ClaimView{}, nil
	}
	var c supervise.Claim
	var found bool
	var err error
	if tx == nil {
		c, found, err = r.supervisor.store.ClaimOfProject(ctx, r.project, token)
	} else {
		c, found, err = r.supervisor.store.ClaimOfProjectTx(ctx, tx, r.project, token)
	}
	if err != nil {
		return supervise.ClaimView{}, fmt.Errorf("read held claim %s: %w", token, err)
	}
	if !found {
		return supervise.ClaimView{}, nil
	}
	return supervise.ClaimView{Claim: c}, nil
}

// architectsComing is record.StartsComing over tree for each architect whose session has ended
// (record.SessionEnded) as its machine's live view holds it (supervisedClaim): the starts the owner
// walk weighs such a claim by (ownerRuns), read in tx.
func (r *outbox) architectsComing(ctx context.Context, tx pgx.Tx, project string, tree map[string]record.Issue) (map[claim.Token]bool, error) {
	return record.StartsComing(ctx, r.records, tx, project, tree, func(token claim.Token) bool {
		held := r.supervisedClaim(token)
		return record.SessionEnded(held.State, held.Session)
	})
}

// ownerRuns is the outbox's runs for the owner walk (record.OwningArchitect) of a notice: whether
// token's claim holds its role as its machine's live view holds it (holdsRole), by the walk's one
// rule (record.WalkHolds) over coming, the starts read for the claims whose sessions had ended
// (architectsComing, noticeRoute.coming). A claim whose session ended after that read reads as one
// no start is coming for. A reader in a transaction weighs the claims the store records by the same
// rule (record.ArchitectRuns).
func (r *outbox) ownerRuns(coming map[claim.Token]bool) func(claim.Token) bool {
	return func(token claim.Token) bool {
		held := r.supervisedClaim(token)
		return record.WalkHolds(holdsRole(held), held.State, held.Session, coming[token])
	}
}

// liveOwnerRuns is ownerRuns as record.OwnerRuns, for a start's read of the news it carries
// (owedToClaim): the starts it weighs are read in tx (architectsComing).
func (r *outbox) liveOwnerRuns(ctx context.Context, tx pgx.Tx, project string, tree map[string]record.Issue) (func(claim.Token) bool, error) {
	coming, err := r.architectsComing(ctx, tx, project, tree)
	if err != nil {
		return nil, err
	}
	return r.ownerRuns(coming), nil
}
