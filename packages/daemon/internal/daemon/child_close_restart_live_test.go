//go:build e2e

// The live proof's driver for a Dispatch child's close across a daemon restart: a child C of a
// root R, which implements in its slot, merges into verifying and closes on its checks while the
// daemon's own testing write of C has not come back, and the daemon restarts before that echo or
// that close's done write reaches C's record. The boot's listing of C, and the retry after the
// boot where the boot left C out, must keep the committed close over the daemon's own echo, and
// must apply a person's move of C, even one that comes back to the status the record last
// observed. A closed child that ran as a tree of its own keeps its close over a listing at the
// sequence its record already applied. R works on throughout: an open child holds nothing of its
// parent but its close (record.ChildOpen, the close's wait), so each case judges C's own record.
// scripts/e2e/child-close-restart.sh builds one driver binary with `-tags e2e` and gives each
// test a fresh nats-server through lib/live-daemon-proof.sh. PostgreSQL is LEGION_TEST_PG_DSN's
// server.
//
// The daemon is the whole daemon: run, the function `legion start` calls, through this package's
// whole-daemon harness (startDaemonLogging, by way of liveIssueProof's boot), so the proof exercises
// the real configuration, the real store and its migrations, the real HTTP API, the real claim
// supervision and its worker stream, the real openWorkflow, the real JetStream consumers, the real
// admission pass with its boot listing and the retry after the boot, and the real outbox lanes.
// Facts enter only as production's do: Dispatch's issue envelopes on the ENVOY_NOTIFICATIONS stream
// for the child's moves, GitHub's pull-request envelope on the same stream for the merge of the
// child's pull request, Dispatch's event log over its HTTP route for the moves no envelope
// carries, the daemon's own HTTP routes for each role's registration and readiness, and the
// daemon's worker stream for the implementer's turns. Controller observations are applied through
// the supervising hook, with the daemon's own mirror, workflow and admission handlers. Each case
// reads the child's record and its mirror row in the store, the state API and the daemon's log.
//
// What the proof stands in for lies outside the change. The broker is a native nats-server the
// script starts and names in LEGION_E2E_NATS_URL. Dispatch is the board the package's whole-daemon
// live proofs share (liveDispatch). Envoy's listener is the package's noticeListener. GitHub is the
// harness's REST stand-in (liveGitHub). The two Apps' tokens are workflowTokenRecorder's
// placeholders. No agent runs: every claim is launched by the package's fake runtime, and each
// role the proof acts as is driven over the daemon's own worker stream and HTTP routes. The root,
// its pull request, its slot, its approved design gate, its claims and the child are seeded through
// the store, as every daemon test seeds its fixture.
package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// childCloseBase is the root's base branch, the repository's default, which the child's pull
// request merges into; childCloseRootHead is the head of the root's pull request; and
// childCloseHead and childCloseMerge are the head the child's pull request merges at and its merge
// commit.
const (
	childCloseBase     = "main"
	childCloseRootHead = "pw1"
	childCloseHead     = "pw-child"
	childCloseMerge    = "pw-child-merge"
)

// heldListingLine is the line admission logs for a listed summary it holds until the Dispatch
// consumer catches up (admit's reconcile).
const heldListingLine = "admission reconcile: the stream may still hold or redeliver an event for this issue; holding it for the consumer to catch up"

// retryCommittedLine is the line a pass of the retry after the boot logs once its listing has
// committed (retryListedWritesOnce).
const retryCommittedLine = "workflow: the retry after the boot took the issues a listing left out through admission, or owes them no read, but for each it left out again"

// childCloseLive is one run of the proof: the booted daemon, the root and its child with the
// number of the child's pull request, the root's implementer and architect as their agents reach
// the daemon, the Dispatch sequence the next envelope the driver publishes carries, and the boot's
// seams. Only the child's close read and its done status write wait, at the holdOutbox and
// beforeOutboxStatusWrite hooks; no admission handler is replaced.
type childCloseLive struct {
	liveIssueProof
	child   string
	childPR int
	imp     *liveClaimant
	arch    *liveSession
	seq     int64
	// holdReads, while set, leaves the child's close read unrun in the outbox.
	holdReads atomic.Bool
	// holdDone, while set, leaves the child's done status write unrun in the outbox (holdOutbox),
	// so a daemon can stop with the close committed and its done write not made yet (restart).
	holdDone        atomic.Bool
	controllerTicks chan time.Time
	closeBlocked    chan struct{}
	releaseClose    func()
	apply           func(context.Context, string, string, intake.Fact) (intake.Result, error)
	// tune is the boot's seams, and appliers the channel its supervising seam hands each booted
	// daemon's apply on, kept so a restart boots the next daemon on the same seams.
	tune     func(*overrides)
	appliers chan func(context.Context, string, string, intake.Fact) (intake.Result, error)
	ticks    int
}

// The daemon restarts after a child's checks close commits and before Dispatch echoes the
// daemon's earlier testing write, with the close's done write not made yet. While no daemon runs,
// that echo reaches the stream, and Dispatch's listing shows the child at testing with its event
// log, which holds the echo too, run to it. The boot's listing finds the child behind that log, so
// admission holds its summary back until the Dispatch consumer reaches the stream position the
// boot measured (admit's Reconcile, applySummary with hold). The consumer then applies the echo,
// whose actor is the daemon's, and the record keeps the committed done (workflow's
// echoUnderClose), and after it the done write and the close echo. A person's reopen after both
// echoes is a move of the child's own, and it reopens the child.
func TestARestartBeforeTheLateTestingEchoKeepsTheChildsCloseLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := closeUnderTestingEcho(t)
	r.restart(func() {
		r.publishIssue(r.child, "testing", r.key, true)
		r.board.retainStatusChange(r.child, r.seq, "testing", r.key, true)
		r.board.listing()
	})
	testwait.Eventually(t, "the late testing echo to reach the child's record after the restart", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	child, mirror := r.childAndMirror(r.child)
	r.note("after the restart and the late testing echo: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Phase != phase.Done || child.Status != "done" {
		t.Fatalf("the late testing echo replaced the committed close across the restart: %+v", child)
	}
	r.releaseClose()
	r.holdDone.Store(false)
	testwait.Eventually(t, "the child's done write to reach Dispatch after the restart", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record and mirror after the restart", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done"
	})
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record and reopen it", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
}

// The same restart, but the stream never carries the echo of the daemon's testing write: only
// Dispatch's event log holds it, as that log holds every event of the issue, and the listing shows
// the child at testing with its log run to the echo. No envelope reaches the stream while no
// daemon runs, so the Dispatch consumer stands caught up at the boot (dispatchCaughtUp) and
// admission applies the boot's listing at once (admit's Reconcile). The listing's preparation
// reads the child's log over the HTTP route, since its record holds a close committed, and the
// newest status change at or below the listing's sequence is the daemon's own (listedWrite): the
// listed testing is the echo it is, and the record keeps the committed done at the listing's
// sequence. Two further caught-up restarts show a person's title edit and same-status write,
// without a new status change: neither replaces the done. The done write and its echo keep it, and
// a person's reopen after both echoes reopens the child.
func TestACaughtUpRestartListingOfTheDaemonsTestingKeepsTheChildsCloseLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := closeUnderTestingEcho(t)
	echo := r.seq + 1
	r.closeKept("testing", echo)
	r.restart(func() {
		r.seq = echo
		r.board.retainStatusChange(r.child, echo, "testing", r.key, true)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.LastDispatchSeq != echo {
		t.Fatalf("the boot's listing at %d did not reach the child's record at the boot, with the Dispatch consumer caught up: child %+v, mirror %+v",
			echo, child, mirror)
	}
	r.note("after the caught-up restart's listing: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "testing" {
		t.Fatalf("the caught-up listing of the daemon's own testing at %d replaced the committed close across the restart: %+v", echo, child)
	}
	r.closeKept("testing", echo)
	// The old testing change stays in HTTP history, below EventsAfter's lower bound. Each new
	// update advances the listing, but changes no status and must not reuse movement authority.
	for _, changed := range [][]string{{"title"}, nil} {
		r.restart(func() {
			r.seq++
			r.board.retainIssueUpdate(r.child, r.seq, "testing", r.key, false, changed...)
			r.dispatchCaughtUp()
		})
		child, mirror := r.childAndMirror(r.child)
		if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "testing" || child.LastDispatchSeq != r.seq ||
			mirror.Status != "testing" || mirror.Seq != r.seq {
			t.Fatalf("the caught-up listing of a person's update changing %v replaced the committed close: child %+v, mirror %+v", changed, child, mirror)
		}
		r.closeKept("testing", r.seq)
	}
	r.releaseClose()
	r.holdDone.Store(false)
	testwait.Eventually(t, "the child's done write to reach Dispatch after the restart", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the close echo to reach the child's record and mirror after the restart", func() bool {
		child, mirror := r.childAndMirror(r.child)
		return child != nil && child.DispatchStatus == "done" && child.LastDispatchSeq == r.seq && mirror.Status == "done" && mirror.Seq == r.seq
	})
	r.closeKept("done", r.seq)
	r.publishIssue(r.child, "todo", r.key, false)
	testwait.Eventually(t, "the person's reopen to reach the child's record and reopen it", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq && child.Phase != phase.Done && record.InWorkflow(*child)
	})
}

// The same caught-up restart, but a person moved the closed child to in_progress after the echo of
// the daemon's testing write, and the stream carries neither event: Dispatch's event log holds
// both, and the listing shows in_progress with the log run to the person's move. The listing's
// preparation reads the log as above, and the newest status change at or below the listing's
// sequence is the person's, so the listed fact carries no daemon author (listedWrite) though the
// daemon wrote the status before it, and the listing applies the move as the move's own event
// would: the record takes in_progress at the listing's sequence.
func TestACaughtUpRestartListingOfAPersonsMoveReopensTheChildLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := closeUnderTestingEcho(t)
	echo, moved := r.seq+1, r.seq+2
	r.closeKept("testing", echo)
	r.restart(func() {
		r.seq = moved
		r.board.retainStatusChange(r.child, echo, "testing", r.key, true)
		r.board.retainStatusChange(r.child, moved, "in_progress", r.key, false)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.LastDispatchSeq != moved {
		t.Fatalf("the boot's listing at %d did not reach the child's record at the boot, with the Dispatch consumer caught up: child %+v, mirror %+v",
			moved, child, mirror)
	}
	r.note("after the caught-up restart's listing of the person's move: record phase %s, status %s, DispatchStatus %s at %d; mirror %s at %d",
		child.Phase, child.Status, child.DispatchStatus, child.LastDispatchSeq, mirror.Status, mirror.Seq)
	if child.Status != "in_progress" || child.DispatchStatus != "in_progress" || mirror.Status != "in_progress" || mirror.Seq != moved {
		t.Fatalf("the caught-up listing hid the person's in_progress at %d behind the daemon's own testing at %d: child %+v, mirror %+v",
			moved, echo, child, mirror)
	}
}

// A testing echo is first applied through the real consumer, leaving the committed done and the
// last observed Dispatch status testing. A person then moves away and back while no daemon runs,
// with both moves retained only in HTTP history. The naturally caught-up listing must apply that
// person's testing even though its endpoint equals the record's last observed Dispatch status.
func TestACaughtUpRestartListingOfAPersonsRoundTripReopensTheChildLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := closeUnderTestingEcho(t)
	r.publishIssue(r.child, "testing", r.key, true)
	consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+r.cfg.Project+"-dispatch")
	if err != nil {
		t.Fatalf("read the Dispatch consumer before the person's round trip: %v", err)
	}
	testwait.Eventually(t, "the testing echo to be observed and acknowledged before the person's round trip", func() bool {
		child, mirror := r.childAndMirror(r.child)
		info, err := consumer.Info(t.Context())
		if err != nil {
			t.Fatalf("read the Dispatch consumer's acknowledgement of testing: %v", err)
		}
		return child != nil && child.Phase == phase.Done && child.Status == "done" && child.DispatchStatus == "testing" &&
			child.LastDispatchSeq == r.seq && mirror.Status == "testing" && mirror.Seq == r.seq && info.NumPending == 0 && info.NumAckPending == 0
	})
	observed, away, back := r.seq, r.seq+1, r.seq+2
	r.board.retainStatusChange(r.child, observed, "testing", r.key, true)
	r.closeKept("testing", observed)
	r.restart(func() {
		r.seq = back
		r.board.retainStatusChange(r.child, away, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, back, "testing", r.key, false)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.DispatchStatus != "testing" || child.LastDispatchSeq != back ||
		mirror.Status != "testing" || mirror.Seq != back {
		t.Fatalf("the caught-up listing treated the person's testing round trip at %d through %d as an edit of the committed close: child %+v, mirror %+v",
			away, back, child, mirror)
	}
	r.note("the person's history-only round trip from testing at %d through in_progress at %d to testing at %d applied: record %s at %d",
		observed, away, back, child.Status, child.LastDispatchSeq)
}

// The boot's listing of a verifying child is prepared, and held behind another issue's delivery,
// before the child's real checks close commits. Released after the close, that original snapshot
// keeps the close, and the done write and its echo follow.
func TestAHeldBootListingPreparedBeforeTheChecksCloseKeepsTheChildsCloseLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, _ := closeWithVerifyingListingHeld(t, false, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 || mirror.Status != "testing" || mirror.Seq != 2 {
		t.Errorf("the original held boot listing prepared before the checks close replaced that close: child %+v, mirror %+v", child, mirror)
	}
	r.releaseClose()
	testwait.Eventually(t, "the child's done write after the held boot listing", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the done echo after the held boot listing", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
}

// The same held listing, but the boot's history read answers HTTP 503, so the snapshot held across
// the close is the retry's after the boot.
func TestARetryListingPreparedBeforeTheChecksCloseKeepsTheChildsCloseLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, historyReads := closeWithVerifyingListingHeld(t, true, false)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 || mirror.Status != "testing" || mirror.Seq != 2 {
		t.Errorf("the original retry listing prepared before the checks close replaced that close: child %+v, mirror %+v", child, mirror)
	}
	if historyReads < 2 {
		t.Fatalf("the held snapshot did not come from the actual retry after HTTP 503: %d history reads", historyReads)
	}
	r.releaseClose()
	testwait.Eventually(t, "the child's done write after the held retry listing", func() bool { return r.board.wrote(r.child, "done") })
	r.publishIssue(r.child, "done", r.key, true)
	testwait.Eventually(t, "the done echo after the held retry listing", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
}

// The held boot listing of the verifying child carries a person's history-only round trip after
// the daemon's testing, to the same status: released after the close, it applies the person's
// testing as that person's fresh move.
func TestAHeldListingPreparedBeforeTheChecksCloseAppliesAPersonsMoveLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r, _ := closeWithVerifyingListingHeld(t, false, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "testing" || child.Generation != 1 ||
		child.ClosedOnChecksAt == nil || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 || mirror.Status != "testing" || mirror.Seq != 4 {
		t.Fatalf("the held listing hid the person's fresh testing round trip behind the checks close: child %+v, mirror %+v", child, mirror)
	}
}

// The boot leaves the verifying child out on its history read's HTTP 503 and the child's real
// checks close commits before the retry's first pass. That pass applies the person's history-only
// round trip the boot left out.
func TestARetryAfterTheChecksCloseAppliesAPersonsMoveTheBootLeftOutLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := closeBeforeTheFirstRetry(t, true)
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Status != "testing" || child.Generation != 1 || child.DispatchStatus != "testing" || child.LastDispatchSeq != 4 {
		t.Fatalf("the retry after the checks close did not apply the person's testing round trip the boot left out: child %+v, mirror %+v", child, mirror)
	}
}

// The same retry, with only the daemon's testing in the child's history: the retry keeps the
// close over the daemon's own echo.
func TestARetryAfterTheChecksCloseKeepsTheCloseOverTheDaemonsEchoTheBootLeftOutLive(t *testing.T) {
	// Not parallel: this proof owns the NATS stream and daemon log supplied by its runner.
	r := closeBeforeTheFirstRetry(t, false)
	child, mirror := r.childAndMirror(r.child)
	// The applied sequence tells a kept obligation from a dropped one, whose child stays at retro at 1.
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 {
		t.Errorf("the retry after the checks close did not keep the close over the daemon's testing the boot left out: child %+v, mirror %+v", child, mirror)
	}
}

// A completed own-tree child can still show its previously applied todo in Dispatch before the
// daemon's queued phase and close writes echo. A boot listing at that same sequence is not a new
// reopen, and the child keeps its close.
func TestAnEqualSequenceTodoListingOfAClosedOwnTreeChildKeepsItsCloseLive(t *testing.T) {
	// Not parallel: this proof owns the stream and daemon log supplied by its runner.
	r := newClosedRootChildLive(t)
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	r.imp.takeTask("")
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "done", Seq: r.seq})
	r.restart(func() {
		// Seed the closed child's last applied observation as todo, with the legion label still
		// present. This is a fixture snapshot, not a simulated status-change event or move proof.
		r.write("the closed own-tree child whose last applied observation is still todo", func(tx pgx.Tx) error {
			child, err := r.records.Issue(context.Background(), tx, r.child)
			if err != nil {
				return err
			}
			if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.LastDispatchSeq != 1 {
				t.Fatalf("invalid closed own-tree fixture before boot: %+v", child)
			}
			child.DispatchStatus, child.HandedOver = "todo", true
			return recordtest.WriteIssue(context.Background(), tx, r.records, *child)
		})
		r.board.place(r.child, "todo", r.key, true)
		r.board.listing()
		r.dispatchCaughtUp()
	})
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.LastDispatchSeq != 1 {
		t.Fatalf("equal-sequence todo listing re-admitted the committed close of own-tree child %s: got %+v", r.child, child)
	}
}

// newChildCloseLive boots the daemon over the root seed records, implementing in its slot, and
// the child seeded at merging under it with its merger's phases row, an open pull request at
// childCloseHead into childCloseBase and its slot.
func newChildCloseLive(t *testing.T) *childCloseLive {
	t.Helper()
	r := &childCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/child-close-restart.sh", childCloseBase, "the root whose child closes across a restart")}
	r.child, r.childPR, r.seq = r.cfg.Project+"-2", r.number+1, 1
	r.serveGitHub(&liveGitHub{sha: childCloseRootHead, also: map[string]any{}})
	r.seed()
	// The merge advances the stored task and run, not an issue's phase copy.
	ctx := context.Background()
	var mergeRun record.Run
	var childPull *record.PullRequest
	r.board.place(r.child, "retro", r.key, false)
	r.write("the child merging with its merger row, open pull request and slot", func(tx pgx.Tx) error {
		child, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.child, Repo: liveRepo, DefaultBranch: childCloseBase, GitHubRepo: liveRepo,
			Tree: r.key, Parent: record.ParentOf(r.key), Project: r.cfg.Project, Title: r.child,
			Phase: phase.Merging, Generation: 1, Status: "retro", DispatchStatus: "retro", Rank: "V", LastDispatchSeq: 1,
		}, phase.Merging)
		if err != nil {
			return err
		}
		runs, err := r.records.OpenRuns(ctx, tx, []string{child.Key})
		if err != nil {
			return err
		}
		var found bool
		mergeRun, found = recordtest.RunOfRole(runs, child.Key, claim.RoleMerger)
		if !found || mergeRun.Ref.Generation() != child.Generation || mergeRun.Ref.Kind() != record.PlaceMerge {
			return fmt.Errorf("the merging child has no current merger run: %+v", mergeRun)
		}
		if err := r.records.PutPhase(ctx, tx, record.PhaseRow{
			Issue: child.Key, Role: claim.RoleMerger, Claim: mergeRun.Claim, HandoffCommit: childCloseHead,
			StepTask: mergeRun.Ref.Task().String(), StepPlace: mergeRun.Ref.Position(),
		}); err != nil {
			return err
		}
		if err := r.records.PutPullRequest(ctx, tx, record.PullRequest{
			State: record.PullRequestOpen, Issue: child.Key, Repo: liveRepo, Number: r.childPR,
			Branch: mergeRun.Branch, HeadSHA: childCloseHead, Base: childCloseBase, Failing: []string{},
		}); err != nil {
			return err
		}
		childPull, err = r.records.PullRequestOfRun(ctx, tx, mergeRun.Ref)
		if err != nil {
			return err
		}
		if childPull == nil || childPull.Number != r.childPR || childPull.Task != mergeRun.Ref.Task().String() {
			return fmt.Errorf("the child's merger run names pull request %+v, want its task's pull request #%d", childPull, r.childPR)
		}
		return r.admit(ctx, tx, child.Key)
	})
	r.github.mu.Lock()
	path := fmt.Sprintf("/pulls/%d", childPull.Number)
	r.github.also[path] = map[string]any{
		"number": childPull.Number, "state": "open", "mergeable": true,
		"base": map[string]string{"ref": childPull.Base, "sha": liveBaseSHA},
		"head": map[string]string{"ref": childPull.Branch, "sha": childPull.HeadSHA},
	}
	r.github.also["/git/ref/heads/"+childPull.Branch] = map[string]any{
		"ref": "refs/heads/" + childPull.Branch, "object": map[string]string{"sha": childPull.HeadSHA},
	}
	r.github.mu.Unlock()
	writePrompt(t, r.cfg, mergeRun.Claim)
	r.note("seeded: %s merging on open pull request #%d at %s under %s; no close result is seeded",
		r.child, r.childPR, childCloseHead, r.key)
	r.closeBlocked, r.controllerTicks = make(chan struct{}, 1), make(chan time.Time)
	r.holdReads.Store(true)
	release := make(chan struct{})
	r.releaseClose = sync.OnceFunc(func() { close(release) })
	r.appliers = make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	recordOutboxWrites(t, r.st.Pool())
	r.tune = func(o *overrides) {
		// No timer races the deliberately withheld echo.
		o.controllerTicks = r.controllerTicks
		o.holdOutbox = func(row record.OutboxRow) bool {
			if row.Issue != r.child {
				return false
			}
			if row.Kind == record.OutboxKindCloseRead && r.holdReads.Load() {
				return true
			}
			write, ok := statusWriteOf(row)
			return ok && r.holdDone.Load() && write.Status == "done"
		}
		o.beforeOutboxStatusWrite = func(row record.OutboxRow) {
			write, ok := statusWriteOf(row)
			if row.Issue != r.child || !ok || write.Status != "done" {
				return
			}
			select {
			case r.closeBlocked <- struct{}{}:
			default:
			}
			<-release
		}
		o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			r.appliers <- apply
		}
	}
	r.boot(r.tune)
	// Run before the daemon's cleanup, including when an assertion fails with the row held.
	t.Cleanup(r.releaseClose)
	r.apply = <-r.appliers
	return r
}

// newClosedRootChildLive boots the daemon over the root seed records, implementing in its slot,
// with a closed Dispatch child of it that ran as the root of a tree of its own: recorded done
// under its own key, and done in Dispatch at the first sequence.
func newClosedRootChildLive(t *testing.T) *childCloseLive {
	t.Helper()
	r := &childCloseLive{liveIssueProof: newLiveIssueProof(t, "scripts/e2e/child-close-restart.sh", childCloseBase, "the root of a closed child that ran as a tree of its own")}
	r.child, r.childPR, r.seq = r.cfg.Project+"-2", r.number+1, 1
	r.serveGitHub(&liveGitHub{sha: childCloseRootHead})
	r.seed()
	ctx := context.Background()
	r.board.place(r.child, "done", r.key, false)
	r.write("the closed child that ran as a tree of its own", func(tx pgx.Tx) error {
		_, err := seedIssueAt(ctx, tx, r.records, record.Issue{
			Key: r.child, Repo: liveRepo, DefaultBranch: childCloseBase, GitHubRepo: liveRepo,
			Tree: r.child, Parent: record.ParentOf(r.key), Project: r.cfg.Project, Title: r.child,
			Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V", LastDispatchSeq: 1,
		}, phase.Done)
		return err
	})
	r.note("seeded: %s done as the root of its own tree, under %s, done in Dispatch at sequence 1", r.child, r.key)
	r.closeBlocked, r.releaseClose = make(chan struct{}, 1), func() {}
	r.appliers = make(chan func(context.Context, string, string, intake.Fact) (intake.Result, error), 1)
	recordOutboxWrites(t, r.st.Pool())
	r.tune = func(o *overrides) {
		o.controllerTicks = make(chan time.Time)
		o.supervising = func(_ *supervisor, apply func(context.Context, string, string, intake.Fact) (intake.Result, error)) {
			r.appliers <- apply
		}
	}
	r.boot(r.tune)
	r.apply = <-r.appliers
	return r
}

// seed records the root through seedGatedRoot on an open pull request at childCloseRootHead, with
// its implementer serving run 1 and its architect's claim mid-launch for the boot to relaunch, and
// its design gate approved. seed places no child: each run's constructor seeds the child its case
// needs.
func (r *childCloseLive) seed() {
	r.t.Helper()
	r.seedGatedRoot(childCloseRootHead)
	r.note("seeded: %s implementing on pull request #%d at %s, base %s, holding its slot, its design gate approved, its implementer mid-launch serving run 1 and its architect mid-launch",
		r.key, r.number, childCloseRootHead, childCloseBase)
}

// publishIssue publishes Dispatch's own issue.updated event of key at status under parent, which
// the daemon's consumer reads as it reads any issue event: the echo of the daemon's own write
// (daemon true, the daemon's session its actor) or a person's move (daemon false). The board moves
// with it, as Dispatch's board moves, and stores the event (publishDispatch), and each event
// carries the next sequence.
func (r *childCloseLive) publishIssue(key, status, parent string, daemon bool) {
	r.t.Helper()
	r.board.place(key, status, parent, false)
	r.seq++
	actor := map[string]string{"kind": "user", "id": "operator"}
	if daemon {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}
	}
	r.publishDispatch("notifications.dispatch.issue."+key+".issue.updated", map[string]any{
		"issue_key": key, "project": r.cfg.Project, "seq": r.seq, "type": "issue.updated",
		"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano),
		"payload": map[string]any{
			"key": key, "status": status, "title": key, "parent": parent, "rank": "M",
			"labels": liveDispatchLabels(false), "last_seq": r.seq, "project": r.cfg.Project, "resolved_repo": liveRepo,
		},
	})
	r.note("drove Dispatch's issue.updated envelope of %s: %s under %s, actor %s %s, sequence %d", key, status, parent, actor["kind"], actor["id"], r.seq)
}

// quoted is GET /legion/v1/state now, with its `admission` member printed under the case as the
// route served it and one line for the root and one for the child naming the fields the cases
// turn on, so what the run prints is the answer the case was judged on.
func (r *childCloseLive) quoted(what string) api.State {
	t := r.t
	t.Helper()
	status, body := r.d.request(http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d %s, want 200", status, body)
	}
	var served struct {
		Admission json.RawMessage `json:"admission"`
	}
	var state api.State
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	r.note("%s: admission %s", what, served.Admission)
	for _, key := range []string{r.key, r.child} {
		issue, recorded := state.Issues[key]
		if !recorded {
			r.note("   issues.%s: the state records no such issue", key)
			continue
		}
		implementer := "none"
		if worker, ok := issue.Workers[claim.RoleImplementer]; ok {
			implementer = fmt.Sprintf("%s (session %s)", worker.Claim.State, worker.Claim.Session)
		}
		r.note("   issues.%s: phase %s, status %s, tree %s, slot %s, implementer %s, phaseEntry %d, givenEntry %d",
			key, issue.Phase, issue.Status, issue.Tree, slotOf(issue), implementer, issue.PhaseEntry, issue.GivenEntry)
	}
	return state
}

// waitForState polls GET /legion/v1/state until want holds of it, then prints and returns that
// answer. A wait that gives up prints the answer it last had.
func (r *childCloseLive) waitForState(what string, want func(api.State) bool) api.State {
	r.t.Helper()
	held := false
	defer func() {
		if !held {
			r.quoted("the last answer before the wait for " + what + " gave up")
		}
	}()
	testwait.Eventually(r.t, what, func() bool { return want(r.d.state()) })
	held = true
	return r.quoted(what)
}

// publishChildPullRequest publishes GitHub's event of action on the child's pull request, from its
// issue branch into the default branch (publishPullRequest): "closed", carrying the merge commit,
// is its merge.
func (r *childCloseLive) publishChildPullRequest(action string) {
	r.t.Helper()
	event := livePullRequestEvent{action: action, number: r.childPR, issue: r.child, head: childCloseHead,
		base: childCloseBase, title: r.child, updated: time.Now().UTC()}
	if action == "closed" {
		event.merge = childCloseMerge
	}
	r.publishPullRequest(event, fmt.Sprintf("pr-%d-%s", r.childPR, action))
	r.note("drove GitHub's %s envelope of %s's pull request #%d, %s into %s at %s", action, r.child, r.childPR,
		claim.IssueBranch(r.child), childCloseBase, childCloseHead)
}

// childAndMirror is key's record and its row of the daemon's copy of Dispatch.
func (r *childCloseLive) childAndMirror(key string) (*record.Issue, record.DispatchIssueRow) {
	r.t.Helper()
	var issue *record.Issue
	var mirror record.DispatchIssueRow
	if err := store.Transact(context.Background(), r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		if issue, err = r.records.Issue(ctx, tx, key); err != nil {
			return err
		}
		// The read also returns the rows key waits on, so the loop picks key's own row.
		rows, err := r.records.DispatchIssuesOf(ctx, tx, []string{key})
		if err != nil {
			return err
		}
		for _, row := range rows {
			if row.Key == key {
				mirror = row
			}
		}
		return nil
	}); err != nil {
		r.t.Fatalf("read %s and its mirror: %v", key, err)
	}
	return issue, mirror
}

// tick runs the real mirror, workflow and admission handlers in their ordinary transaction.
// A controller observation can precede the corresponding issue event in production too.
func (r *childCloseLive) tick(observed ...intake.IssueStatus) {
	r.t.Helper()
	r.ticks++
	id := fmt.Sprintf("%s-close-echo-tick-%d", r.cfg.Project, r.ticks)
	result, err := r.apply(context.Background(), "controller", id, intake.ControllerTick{Observed: observed})
	if err != nil || result.Refusal != nil {
		r.t.Fatalf("apply the real controller/admission pass %s: %+v, %v", id, result, err)
	}
	r.note("applied real controller/admission pass %s with %d Dispatch observations", id, len(observed))
}

// closeKept runs three real admission passes and fails unless the child's record holds its close
// after each, with its mirror row at status and seq.
func (r *childCloseLive) closeKept(status string, seq int64) {
	r.t.Helper()
	for range 3 {
		r.tick()
		child, mirror := r.childAndMirror(r.child)
		if child == nil || child.Status != "done" || mirror.Status != status || mirror.Seq != seq {
			r.t.Fatalf("an admission pass after the close: child %+v, mirror %+v; want done recorded and mirror %s at %d", child, mirror, status, seq)
		}
	}
}

// mergeChildToVerifying registers the root's architect and implementer, and the implementer takes
// the phase task its ready is given (workflow's readyWorkerTask) and stays in that turn. A
// controller observation puts the child's retro in the mirror, GitHub's merge envelope takes the
// child to verifying, and it returns once Dispatch has accepted the daemon's testing write of the
// child, with the root still implementing in its slot.
func (r *childCloseLive) mergeChildToVerifying() {
	r.t.Helper()
	r.arch = r.register(claim.RoleArchitect, "ses_architect")
	r.arch.ready()
	r.imp = r.claimant(claim.RoleImplementer, "ses_implementer")
	initial := r.imp.takeTask("")
	r.note("the implementer took the task its ready was given, delivery %s (%s)", initial.DeliveryID, firstLine(initial.Message))
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "retro", Seq: 1})
	r.publishChildPullRequest("closed")
	r.waitForState("the merged child verifying and the root implementing in its slot", func(state api.State) bool {
		root := state.Issues[r.key]
		return state.Issues[r.child].Phase == phase.Verifying && root.Phase == phase.Implementing && root.Slot != nil
	})
	testwait.Eventually(r.t, "the child's testing write to reach Dispatch", func() bool { return r.board.wrote(r.child, "testing") })
}

// closeUnderTestingEcho brings the child through its merge to verifying (mergeChildToVerifying)
// and commits its checks close before its record applies the echo of the daemon's testing write,
// which a controller listing has already put in the mirror. The close's done write stays unrun in
// the outbox (holdDone), so no write of the daemon's is under way when a case stops it (restart).
func closeUnderTestingEcho(t *testing.T) *childCloseLive {
	t.Helper()
	r := newChildCloseLive(t)
	r.mergeChildToVerifying()
	// A controller listing can observe testing before its issue event reaches the child's record.
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "testing", Seq: r.seq + 1})
	child, mirror := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.DispatchStatus != "retro" || child.LastDispatchSeq != r.seq ||
		mirror.Status != "testing" || mirror.Seq != r.seq+1 {
		t.Fatalf("the delayed-testing-echo ordering was not established: child %+v, mirror %+v", child, mirror)
	}
	r.holdDone.Store(true)
	r.holdReads.Store(false)
	testwait.Eventually(t, "the checks close to commit with its done write held", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.Phase == phase.Done && child.Status == "done"
	})
	if r.board.wrote(r.child, "done") {
		t.Fatalf("the held done write of %s reached Dispatch: %+v", r.child, r.board.writes())
	}
	child, mirror = r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != "done" || child.DispatchStatus != "retro" ||
		mirror.Status != "testing" || !child.Behind(mirror.Seq) {
		t.Fatalf("the close did not precede its testing echo: child %+v, mirror %+v", child, mirror)
	}
	r.note("the checks close committed before the testing echo: record done, DispatchStatus retro at %d, mirror testing at %d",
		child.LastDispatchSeq, mirror.Seq)
	return r
}

// verifyingChild is the start the held-listing and retry orderings share: the child's real merge
// has taken it to verifying, and the daemon's real testing write of it has reached Dispatch at 2
// but its event never reaches NATS or the record.
func verifyingChild(t *testing.T) *childCloseLive {
	t.Helper()
	r := newChildCloseLive(t)
	r.mergeChildToVerifying()
	r.tick(intake.IssueStatus{Key: r.child, Project: r.cfg.Project, Parent: r.key, Status: "testing", Seq: 2})
	return r
}

// closeWithVerifyingListingHeld restarts on the verifying child with the boot's listing held by
// admission behind another issue's delivery, not by a replacement handler, and commits the child's
// real checks close while that listing is held. retry makes the boot's first history read answer
// HTTP 503 so the retry after the boot prepares the held snapshot instead. personRoundTrip retains
// a person's moves after the daemon's testing, back to the same status. It answers the run and how
// many history reads of the child Dispatch answered.
func closeWithVerifyingListingHeld(t *testing.T, retry, personRoundTrip bool) (*childCloseLive, int64) {
	t.Helper()
	r := verifyingChild(t)
	blocker := r.cfg.Project + "-3"
	deliveryBlocked, deliveryRelease := make(chan struct{}, 1), make(chan struct{})
	releaseDelivery := sync.OnceFunc(func() { close(deliveryRelease) })
	// Defers run before daemon/database cleanups even if restart or an assertion fails.
	defer releaseDelivery()
	var historyReads atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+blocker+"/events" && !req.URL.Query().Has("ids") {
			// The unrecorded labelled triage root's label-setter read is in preparation,
			// outside ApplyFact and its advisory lock. It cannot prevent the independent close.
			// The intake's read-back of the event by its id comes before it and passes.
			select {
			case deliveryBlocked <- struct{}{}:
			default:
			}
			select {
			case <-deliveryRelease:
			case <-req.Context().Done():
				return
			}
		}
		if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+r.child+"/events" && req.URL.Query().Get("after") == "1" {
			if historyReads.Add(1) == 1 && retry {
				answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the boot's history read is unavailable")
				return
			}
		}
		r.board.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	consumerName := "legion-go-" + r.cfg.Project + "-dispatch"
	var target uint64
	r.restart(func() {
		r.listVerifyingChild(personRoundTrip, server.URL)
		// This is a different root, absent from the project listing. Its real envelope keeps
		// the consumer behind the target without delivering the child's history-only change.
		subject := "notifications.dispatch.issue." + blocker + ".issue.updated"
		r.publishDispatch(subject, map[string]any{
			"issue_key": blocker, "project": r.cfg.Project, "seq": 1, "type": "issue.updated",
			"actor": map[string]string{"kind": "session", "id": "unrelated-session"}, "notify": true,
			"payload": map[string]any{"key": blocker, "status": "triage", "title": blocker, "rank": "Z",
				"labels": []string{"legion"}, "resolved_repo": liveRepo, "changed": []string{"labels"}},
		})
		stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
		if err != nil {
			t.Fatal(err)
		}
		message, err := stream.GetLastMsgForSubject(t.Context(), subject)
		if err != nil {
			t.Fatal(err)
		}
		target = message.Sequence
	})
	// This cleanup precedes the restarted daemon's stop, even on an assertion failure.
	t.Cleanup(r.releaseClose)
	testwait.Receive(t, "the unrelated event's preparation to hold delivery outside the fact transaction", deliveryBlocked)
	held := []string{"issue=" + r.child, "status=testing", fmt.Sprintf("dispatch=%d", r.seq)}
	testwait.Eventually(t, "admission to retain the original prepared listing behind the consumer", func() bool {
		logged := daemonLogged(t)
		// A gate that skips the history read must still reach the outcome assertion. Once the
		// boot really fails that read, the retry's post-commit line proves its hold committed.
		if retry && historyReads.Load() > 0 && matchingLogLine(logged, retryCommittedLine) == "" {
			return false
		}
		return logLineWithFields(logged, heldListingLine, held...) != ""
	})
	r.holdReads.Store(false)
	testwait.Receive(t, "the real checks close to commit while the original listing remains held", r.closeBlocked)
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 || r.board.wrote(r.child, "done") {
		t.Fatalf("the real close did not outlive the original held listing before its done write: child %+v, writes %+v", child, r.board.writes())
	}
	consumer, err := r.js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", consumerName)
	if err != nil {
		t.Fatal(err)
	}
	info, err := consumer.Info(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if info.AckFloor.Stream >= target || info.NumPending+uint64(info.NumAckPending) == 0 {
		t.Fatalf("delivery ceased to hold the original snapshot before the checks close: target %d, consumer %+v", target, info)
	}
	r.note("original listing testing at %d held across the real checks close: child done, generation %d, retro at 1; consumer ack floor %d below target %d",
		r.seq, child.Generation, info.AckFloor.Stream, target)
	releaseDelivery()
	testwait.Eventually(t, "the unrelated delivery to reach the measured target", func() bool {
		info, err := consumer.Info(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		return info.AckFloor.Stream >= target
	})
	// Wait for observation, not for the correct status: a mutation of the read gate or of close
	// preservation must reach the caller's outcome assertion rather than hang on its wrong state.
	testwait.Eventually(t, "the original held listing's sequence to reach the child's record", func() bool {
		child, _ := r.childAndMirror(r.child)
		return child != nil && child.LastDispatchSeq == r.seq
	})
	return r, historyReads.Load()
}

// listVerifyingChild sets, while no daemon runs, what the restart of a verifying child boots on:
// its record still verifying with testing and retro at 1, and the stopped Dispatch consumer caught
// up (dispatchCaughtUp); the daemon's testing at 2 in Dispatch's event log alone, and after it,
// where personRoundTrip is set, a person's in_progress at 3 and testing at 4; the listing of every
// issue the board holds, the child at the last of those sequences; and the next daemon's Dispatch
// at dispatchURL.
func (r *childCloseLive) listVerifyingChild(personRoundTrip bool, dispatchURL string) {
	r.t.Helper()
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Verifying || child.Status != "testing" || child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 {
		r.t.Fatalf("the listing must be prepared from verifying/testing with retro at 1: %+v", child)
	}
	r.dispatchCaughtUp()
	r.seq = 2
	r.board.retainStatusChange(r.child, 2, "testing", r.key, true)
	if personRoundTrip {
		r.board.retainStatusChange(r.child, 3, "in_progress", r.key, false)
		r.board.retainStatusChange(r.child, 4, "testing", r.key, false)
		r.seq = 4
	}
	r.board.listing()
	r.cfg.DispatchURL = dispatchURL
}

// closeBeforeTheFirstRetry restarts on a verifying child whose history read Dispatch answers with
// HTTP 503, so the boot leaves it out of admission and owes it the retry after the boot, and
// commits its real checks close before that retry's first pass, which runs 30 s after the
// refresher starts (productionRepositoryReads). No unrelated delivery is held and the stopped
// consumer is caught up, so the retry's listing applies rather than waiting for the consumer. Once
// the close has committed, the read answers again, and the helper returns at the first retry
// pass's post-commit line, waiting for no outcome, so a retry that drops the child reaches the
// caller's outcome assertion.
func closeBeforeTheFirstRetry(t *testing.T, personRoundTrip bool) *childCloseLive {
	t.Helper()
	r := verifyingChild(t)
	var refusing atomic.Bool
	refusing.Store(true)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if refusing.Load() && req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues/"+r.child+"/events" && req.URL.Query().Get("after") == "1" {
			answerRefusal(w, http.StatusServiceUnavailable, "DATABASE_UNAVAILABLE", "the child's history read is unavailable")
			return
		}
		r.board.ServeHTTP(w, req)
	}))
	t.Cleanup(server.Close)
	r.restart(func() { r.listVerifyingChild(personRoundTrip, server.URL) })
	// This cleanup precedes the restarted daemon's stop, even on an assertion failure.
	t.Cleanup(r.releaseClose)
	testwait.Eventually(t, "the boot to leave the child out of admission on its history read's HTTP 503", func() bool {
		return logLineWithFields(daemonLogged(t), serverErrorLine, "issue="+r.child) != ""
	})
	r.holdReads.Store(false)
	testwait.Receive(t, "the real checks close to commit before the first retry pass", r.closeBlocked)
	if line := matchingLogLine(daemonLogged(t), retryCommittedLine); line != "" {
		t.Fatalf("the first retry pass committed before the real checks close: %s", line)
	}
	child, _ := r.childAndMirror(r.child)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.Generation != 1 || child.ClosedOnChecksAt == nil ||
		child.DispatchStatus != "retro" || child.LastDispatchSeq != 1 || r.board.wrote(r.child, "done") {
		t.Fatalf("the real checks close did not commit before its done write while the boot left the child out: child %+v, writes %+v",
			child, r.board.writes())
	}
	r.note("the boot left %s out on HTTP 503, and its real checks close committed before the first retry pass: done, generation %d, retro at 1",
		r.child, child.Generation)
	refusing.Store(false)
	// The done write stays held until cleanup: landed before the retry's read, it would list the child done at r.seq.
	testwait.Eventually(t, "the first retry pass after the checks close to commit", func() bool {
		return matchingLogLine(daemonLogged(t), retryCommittedLine) != ""
	})
	return r
}

// dispatchCaughtUp fails unless the stopped daemon's Dispatch consumer stands caught up as the next
// boot's reconcile reads it, and the child's new moves are in Dispatch's event log alone: the
// consumer has no message waiting to be delivered and none awaiting its acknowledgement, and the
// stream holds no child issue.updated envelope newer than the record's applied issue sequence.
// An older, already acknowledged testing echo may remain stored. The reconcile then reads the
// consumer idle (intake.Consumers.ReconcilePosition: nothing pending or awaiting an acknowledgement,
// and no message stored after the consumer's delivered sequence on its subjects), its position has
// reached every target (intake.DispatchConsumerPosition.Reached), and admission applies the boot's
// listing at once rather than holding the child's summary for the consumer (admit's Reconcile).
// It reads JetStream and the record alone, setting nothing in the daemon to force catch-up.
func (r *childCloseLive) dispatchCaughtUp() {
	r.t.Helper()
	ctx := r.t.Context()
	name := "legion-go-" + r.cfg.Project + "-dispatch"
	consumer, err := r.js.Consumer(ctx, "ENVOY_NOTIFICATIONS", name)
	if err != nil {
		r.t.Fatalf("read the Dispatch consumer %s of the stopped daemon: %v", name, err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		r.t.Fatalf("read the position of the Dispatch consumer %s: %v", name, err)
	}
	if info.NumPending != 0 || info.NumAckPending != 0 {
		r.t.Fatalf("the Dispatch consumer %s of the stopped daemon has %d messages waiting and %d awaiting acknowledgement, want it caught up",
			name, info.NumPending, info.NumAckPending)
	}
	stream, err := r.js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		r.t.Fatalf("read the notification stream: %v", err)
	}
	subject := "notifications.dispatch.issue." + r.child + ".issue.updated"
	if message, err := stream.GetLastMsgForSubject(ctx, subject); err == nil {
		var envelope struct {
			Payload string `json:"payload"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			r.t.Fatalf("decode the stored envelope on %s: %v", subject, err)
		}
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &event); err != nil || event.Seq <= 0 {
			r.t.Fatalf("read the issue sequence of the stored envelope on %s: seq %d, %v", subject, event.Seq, err)
		}
		child, _ := r.childAndMirror(r.child)
		if child == nil || event.Seq > child.LastDispatchSeq || message.Sequence > info.AckFloor.Stream {
			r.t.Fatalf("the stream holds an unapplied or unacknowledged envelope on %s at issue sequence %d, stream sequence %d: child %+v, ack floor %d",
				subject, event.Seq, message.Sequence, child, info.AckFloor.Stream)
		}
		r.note("the last stored envelope on %s at issue sequence %d is already applied and acknowledged; the new moves are in HTTP history alone", subject, event.Seq)
	} else if !errors.Is(err, jetstream.ErrMsgNotFound) {
		r.t.Fatalf("read the last envelope on %s: %v", subject, err)
	}
	r.note("the Dispatch consumer %s of the stopped daemon has nothing waiting or awaiting acknowledgement, at stream sequence %d, and the stream holds no new envelope on %s",
		name, info.AckFloor.Stream, subject)
}

// restart stops the daemon, runs between while none runs, and boots the next daemon on the same
// store, broker, board and seams (tune), as a deploy restarts it. The root's architect and
// implementer reconnect with the boot tokens of their launches, as their panes' shims do, the
// implementer still in the turn of its confirmed task. restart returns once the daemon holds the
// implementer's claim working again.
func (r *childCloseLive) restart(between func()) {
	r.t.Helper()
	r.d.stop()
	r.note("stopped the daemon")
	between()
	rebindHeldPorts(r.t, &r.cfg)
	r.boot(r.tune)
	r.apply = <-r.appliers
	r.note("booted the daemon again on the same store, broker and Dispatch board")
	r.arch.reconnect(false)
	r.imp.reconnect(true)
	testwait.Eventually(r.t, "the implementer's claim working again after the restart", func() bool {
		return r.d.claim(r.imp.token).State == string(supervise.StateWorking)
	})
}

// reconnect dials the daemon that runs now with the boot token of this claim's latest launch, as
// the pane's shim does after a daemon restart, and answers the daemon's negotiation and state
// questions on the new connection from then on, streaming while inTurn. A prompt on it is
// acknowledged and logged: each case judges the child's record in the store, not what reached the
// connection.
func (c *liveSession) reconnect(inTurn bool) {
	t := c.p.t
	t.Helper()
	c.p.built.mu.Lock()
	address := c.p.built.address
	c.p.built.mu.Unlock()
	sh := dialShimUntilAcked(t, address, lastLaunch(t, c.p.rt, c.token).BootToken)
	sh.inTurn.Store(inTurn)
	c.sh = sh
	role := c.role
	sh.serve(func() {
		for {
			line, err := sh.lines.ReadBytes('\n')
			if err != nil {
				return
			}
			frame, err := shimwire.Decode(line)
			if err != nil {
				continue
			}
			switch got := frame.(type) {
			case shimwire.NegotiateProtocol:
				_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
			case shimwire.GetState:
				streaming := sh.inTurn.Load()
				data, _ := json.Marshal(shimwire.StateData{IsStreaming: &streaming})
				_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypeGetState, Success: true, Data: data})
			case shimwire.Prompt:
				message := got.Message
				if len(message) > 200 {
					message = message[:200]
				}
				t.Logf("the %s was prompted after the restart: %q", role, message)
				_ = sh.writer.WriteFrame(shimwire.Response{ID: got.ID, Command: shimwire.TypePrompt, Success: true})
			}
		}
	})
}

// daemonLogged is what the run's daemons have logged so far, in the file liveDaemonLogEnv names.
func daemonLogged(t *testing.T) string {
	t.Helper()
	path := os.Getenv(liveDaemonLogEnv)
	if path == "" {
		t.Fatal("the held-listing cases need their runner's daemon log")
	}
	logged, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(logged)
}

// logLineWithFields is the first line of text that contains message and has each of fields as
// one of its whitespace-separated fields, or "" where no line does.
func logLineWithFields(text, message string, fields ...string) string {
	for line := range strings.SplitSeq(text, "\n") {
		if !strings.Contains(line, message) {
			continue
		}
		words := strings.Fields(line)
		if !slices.ContainsFunc(fields, func(field string) bool { return !slices.Contains(words, field) }) {
			return line
		}
	}
	return ""
}
