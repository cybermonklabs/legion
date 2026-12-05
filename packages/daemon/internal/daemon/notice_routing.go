package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

// errNoticeWaits is a notice held for its architect: the architect holds no role while its claim
// can hold it again, an earlier notice held for the same architect has not gone yet, and a later
// one must not overtake it, or the owner walk met a Dispatch chain the copy cannot show to its top
// (record.ErrChainUnknown), whose architect is known once the daemon has read Dispatch again. The
// row is tried again on the outbox's backoff, logged once, or, while the wake pacing holds its
// architect's launch, at that launch's turn or parkedWakeBound on, whichever comes first
// (wakeForDelivery's turn, parkedWait).
var errNoticeWaits = wait.New("the notice waits for its architect")

// errNoticeUnroutable is a notice whose architect cannot be resolved from the record: its issue is
// not recorded, or its keys make no claim token, which readNoticeTree decides, once, when it reads
// the route; or it is a child's close or status change whose owner walk ends at its own issue
// (record.ErrNoArchitectAbove), which noticeArchitect decides. The outbox has no dead-letter path,
// so the row finishes undelivered with one log line.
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

// noticeRoute is what routes the notices of one read: the project's claim token, and the Dispatch
// chains of their issues as one read of the copy holds them (record.Chains), over which the owner
// walk runs (R18 of dispatch://INFRA-3320). Nothing of the stored tree is read, so a notice of an
// issue whose parent moved goes to the architects of the chain it stands on now.
type noticeRoute struct {
	project string
	chains  *record.Chains
}

// noticeSnapshot is one read of a notice's route: the route, the gate root of the notice's issue
// (record.Chains.StateTree), for which a person's spec decision nobody will hear is kept
// (parkDecision), and the fence, the project's unfinished notices written before the row, oldest
// first. The owner walk and the fence see this one state, so a change of parent committing
// meanwhile cannot show them half of itself.
type noticeSnapshot struct {
	noticeRoute
	root    string
	earlier []record.OutboxRow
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

// readNoticeTree reads row's route in one repeatable-read transaction: whether the row's publish
// is still owed (stillOwed: the row is still in the outbox under its lease, and a changes request
// is still the person's word), the record of row's issue, the fence, and the chains of row's
// issue and of every issue the fence names, in one read (readNoticeRoute). A row deleted under
// its lease is errNoticeRowGone, a changes request the person's approval followed is
// changesSuperseded, and a notice it cannot route is errNoticeUnroutable.
// For a catch-up (payload.CatchUp) the same transaction composes again what the architect of
// row's issue owns (workflow.TreeCatchUp, a pure read, for the issue the row is queued on, as
// workflow.QueueCatchUp composed it: the issue and every issue under it on the Dispatch chain as
// this read shows it, so a child's architect is never told more than its own), and what the
// architect is told is the record at this read, the one the owner walk and the fence see, rather
// than at the moment the row was queued: a gate registered between the two reached the architect
// at its old version (dispatch://INFRA-2819). A child's catch-up claims no kept decision, so it
// carries no Kept and Decided stays empty. The reason it composes keeps the sentence of what the
// architect's last process ended that the row was queued with (record.CatchUp.Relaunch,
// workflow.CatchUpReason): that sentence is of what ended before the launch, which this read does
// not restate. It writes Decided again from the decisions the row claimed (Kept), each asked of the
// gates this read holds (workflow.ReadKeptGates, workflow.KeptDecisionsTask), over the row's own
// issue, the key QueueCatchUp composed them over, so a kept decision that stopped being the
// person's word while the row waited (workflow.SupersedingApproval) drops from the text. It
// deletes nothing: the row's queueing claimed those decisions, and its settling stays keyed to the
// whole of Kept, so the publish forgets a dropped decision with the rest, but for one row. A kept
// approval that the told standing alone withholds from the text (workflow.KeptApprovalWithheld)
// has a row that nothing has ended, and the settling keeps it (settleTold). Whether Decided
// withheld it so is answered here, of the gates Decided is written from and in the same snapshot,
// so the answer is this attempt's text's own, and the delivery marks it before that text is
// published (withheldKept, which says why the mark cannot wait for the answer). A catch-up an
// earlier release queued with Decided and no Kept is told as its row holds it. It is nil for
// every other notice, and for a catch-up whose issue is out of Legion's work
// (record.InLegionsWork), which deliverNotice finishes undelivered without reading it. The
// transaction stays read-only.
func (r *outbox) readNoticeTree(ctx context.Context, row record.OutboxRow, payload record.Notice) (record.Issue, noticeSnapshot, *recomposedCatchUp, error) {
	var issue record.Issue
	var snapshot noticeSnapshot
	var recomposed *recomposedCatchUp
	if err := store.TransactWith(ctx, r.pool, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		if err := r.stillOwed(ctx, tx, row, payload); err != nil {
			return err
		}
		if !claim.IsIssueKey(row.Issue) {
			return fmt.Errorf("%w: %q is not an issue key", errNoticeUnroutable, row.Issue)
		}
		recorded, err := r.records.Issue(ctx, tx, row.Issue)
		if err != nil {
			return err
		}
		if recorded == nil {
			return fmt.Errorf("%w: workflow issue %s is not recorded", errNoticeUnroutable, row.Issue)
		}
		if snapshot.earlier, err = r.records.EarlierNotices(ctx, tx, recorded.Project, row.ID); err != nil {
			return err
		}
		keys := make([]string, 0, len(snapshot.earlier)+1)
		keys = append(keys, row.Issue)
		for _, other := range snapshot.earlier {
			keys = append(keys, other.Issue)
		}
		if snapshot.noticeRoute, err = r.readNoticeRoute(ctx, tx, recorded.Project, keys); err != nil {
			return err
		}
		if issue, err = snapshot.issue(row.Issue); err != nil {
			return err
		}
		snapshot.root = snapshot.chains.StateTree(row.Issue)
		if payload.CatchUp == nil || !record.InLegionsWork(issue) {
			return nil
		}
		state, reason, err := workflow.TreeCatchUp(ctx, tx, r.records, r.gatedSteps, issue)
		if err != nil {
			return err
		}
		recomposed = &recomposedCatchUp{tree: state, reason: workflow.CatchUpReason(payload.CatchUp.Relaunch, reason),
			decided: payload.CatchUp.Decided}
		if kept := payload.CatchUp.Kept; kept != nil {
			gates, err := workflow.ReadKeptGates(ctx, tx, r.records, issue.Key, *kept)
			if err != nil {
				return err
			}
			recomposed.decided, _ = workflow.KeptDecisionsTask(gates, r.gatedSteps, issue.Key, *kept)
			recomposed.withheld = workflow.KeptApprovalWithheld(gates, r.gatedSteps, issue.Key, kept.KeptApproval)
		}
		return nil
	}); err != nil {
		return record.Issue{}, noticeSnapshot{}, nil, fmt.Errorf("read the route of notice row %d: %w", row.ID, err)
	}
	return issue, snapshot, recomposed, nil
}

// readNoticeRoute reads in tx the route of the notices of the issues keys names, all of
// dispatchProject: the project's claim token and the Dispatch chains of every key, in one read
// (record.ReadChainsOf, which walks the keys' own chains), so a caller routing many notices reads
// the copy a fixed number of times however many there are. A project that makes no claim token
// routes nothing (errNoticeUnroutable).
func (r *outbox) readNoticeRoute(ctx context.Context, tx pgx.Tx, dispatchProject string, keys []string) (noticeRoute, error) {
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		return noticeRoute{}, fmt.Errorf("%w: %w", errNoticeUnroutable, err)
	}
	chains, err := record.ReadChainsOf(ctx, tx, r.records, dispatchProject, keys)
	if err != nil {
		return noticeRoute{}, err
	}
	return noticeRoute{project: project, chains: chains}, nil
}

// issue is key's record as the route's read holds it: errNoticeUnroutable where key is no issue
// key or the daemon records no such issue, which has no architect to hear its notices.
func (n noticeRoute) issue(key string) (record.Issue, error) {
	if !claim.IsIssueKey(key) {
		return record.Issue{}, fmt.Errorf("%w: %q is not an issue key", errNoticeUnroutable, key)
	}
	issue, recorded := n.chains.Record(key)
	if !recorded {
		return record.Issue{}, fmt.Errorf("%w: workflow issue %s is not recorded", errNoticeUnroutable, key)
	}
	return issue, nil
}

// earlierNoticeFor is the oldest of the snapshot's earlier notices that goes to architect as the
// claims run now — its id, the moment it is due, and whether it is a catch-up the wake pacing
// still holds in its queue — or 0, the zero moment and false when there is none. Each earlier
// notice's architect is resolved again rather than recorded when it was held, since a
// sub-architect can start or end, and a parent change, while it waits, and by the rule its own
// publish follows (noticeArchitect). An earlier row whose architect cannot be resolved, or whose
// walk meets an unknown chain, is no architect's yet, so it holds back no later notice; it
// finishes, or waits, on its own attempt (notice).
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
func earlierNoticeFor(snapshot noticeSnapshot, architect claim.Token, runs func(claim.Token) bool) (earlier int64, due time.Time, held bool) {
	for _, other := range snapshot.earlier {
		payload, err := record.DecodeOutboxPayload(other)
		if err != nil {
			continue
		}
		notice, ok := payload.(record.Notice)
		if !ok {
			continue
		}
		issue, err := snapshot.issue(other.Issue)
		if err != nil {
			continue
		}
		if owner, err := noticeArchitect(snapshot.noticeRoute, issue, notice, runs); err == nil && owner == architect {
			if record.CatchUpIsHeld(other.NextAt) {
				return other.ID, time.Time{}, true
			}
			return other.ID, other.NextAt, false
		}
	}
	return 0, time.Time{}, false
}

// noticeArchitect is the architect claim notice, of issue, goes to. A catch-up goes to the
// architect of its own issue and to no other: it states what that architect acts on
// (workflow.QueueCatchUp, which queues it on that issue), so a child's catch-up that walked up to
// the architect above it while the child's own architect was stopped would be read there as that
// architect's own state. An owner-step goes to the owner of its issue's acceptance by rule
// (record.OwnerClaim), the issue's own architect, whether its claim runs or not, since the
// acceptance is that owner's and no architect above it is told it. A notice of a change of parent
// names the architect it tells (record.Notice.To, R18 of dispatch://INFRA-3320's three
// architects), and goes to that one alone. Each of those waits for its architect, and finishes
// undelivered once that claim will not hold its role again or, for a catch-up, once its issue is
// out of the workflow by its status or its phase (deliverNotice's record.InLegionsWork), since a
// stop leaves that claim suspended rather than ended. Every other notice goes to the architect
// that owns its issue on the Dispatch chain (record.NoticeArchitect, the owner walk
// record.OwningArchitect), by runs, from the issue above it for a notice the architect above it
// must hear (record.NoticeStartsAtParent), and waits (errNoticeWaits) while that walk meets a
// chain the copy cannot show to its top. A child's close or status change whose walk ends at its
// own issue — nothing above it in Legion's work, and no recorded gate root above it — goes to no
// architect (errNoticeUnroutable, record.ErrNoArchitectAbove): it is for the architect above the
// issue alone, while a worker-died or worker-stalled about a root's own architect still reaches
// that architect. The publish (deliverNotice), the fence (earlierNoticeFor) and a ready's release
// (releaseWaiting) all ask this, so each finds a notice the same architect.
func noticeArchitect(route noticeRoute, issue record.Issue, notice record.Notice, runs func(claim.Token) bool) (claim.Token, error) {
	switch {
	case notice.CatchUp != nil || notice.Kind == record.OwnerStepNotice:
		return claim.NewToken(route.project, issue.Key, claim.RoleArchitect)
	case notice.To != "":
		return claim.NewToken(route.project, notice.To, claim.RoleArchitect)
	}
	architect, err := record.NoticeArchitect(route.project, route.chains, issue.Key, notice.Kind, notice.Role, runs)
	switch {
	case errors.Is(err, record.ErrChainUnknown):
		return "", fmt.Errorf("%w: %w", errNoticeWaits, err)
	case errors.Is(err, record.ErrNoArchitectAbove):
		return "", fmt.Errorf("%w: %w", errNoticeUnroutable, err)
	}
	return architect, err
}

// holdsRole is whether held's claim keeps its role through the decision in flight: the record's
// rule holds (supervise.HoldsRole: it has not ended, and it is not suspended unless the idle
// release suspended it), and that decision is not stopping its process for good
// (supervise.ClaimView's Stopping) — a suspension, a failure, a release. The owner walk reads it,
// so no notice but a catch-up is routed to a sub-architect whose session is being stopped: such a
// notice goes on up the chain while the stop runs. It goes on up after the stop too, unless the
// stop is the idle release's, whose released claim holds its role again (supervise.HoldsRole). A
// catch-up waits for the architect of its own issue (noticeArchitect).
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

// architectComing says whether the owning architect named by token, whose claim has ended at
// state (record.ClaimEnded: this daemon supervises none, or it failed or retired), is coming all
// the same: a start of it that brings work is still queued (workflow.ArchitectStartPending, read
// with no claim, which asks the same question of the sweep: is the addressee coming, not is it
// here). A failed child architect is such a case: its child's next phase start brings it back
// (workflow's reviveArchitect). For a claim this daemon supervises none of, it is coming too once
// it has made its claim since the caller read none. A notice for such an architect is held until
// it comes (noticeAnswered): finished, it would be recorded as delivered to nobody, and a record
// that tells once a generation (the branch-refused notice) would then silence every later row. The
// architect's issue is the notice's issue or the issue above it on the route's Dispatch chain that
// token names (record.Chains.Above, Record); a token that names none of them is not coming.
//
// state is the claim the caller read once, for its record.ClaimEnded too, so both checks read one
// claim: a start that made its claim between two reads would be gone to the first check and here
// to the second, and the notice would finish undelivered to an architect that had just come. For
// a claim this daemon supervises none of, the claim is read again after the start rows, the order
// a role run is read in (record.Postgres.RoleRuns): a start makes its claim (supervisor.Create)
// before the outbox finishes its row, so a start the rows no longer show has its claim by the
// second read. Read before the rows alone, a start that ran between the two reads would show in
// neither, and the notice would finish undelivered to an architect that had just come. A failed or
// retired claim is read no second time: it is never empty, so the second read would hold the
// notice for ever; it is coming only while a start that brings it work is queued.
func (r *outbox) architectComing(ctx context.Context, route noticeRoute, key string, token claim.Token, state supervise.ClaimState) (bool, error) {
	if !record.ClaimEnded(state) || r.pool == nil || r.records == nil || route.chains == nil {
		return false, nil
	}
	for _, at := range append([]string{key}, route.chains.Above(key)...) {
		owner, err := claim.NewToken(route.project, at, claim.RoleArchitect)
		if err != nil || owner != token {
			continue
		}
		issue, recorded := route.chains.Record(at)
		if !recorded {
			return false, nil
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
