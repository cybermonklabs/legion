package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The bound is ten minutes on both bases; only the newer base exports it as
// workflow.NoTurnBound.
const ownRecoveryStallBound = 10 * time.Minute

func TestAStalledArchitectIsCompactedOnceThenFreshOnceAndNeverAgain(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(910), phase.Admitted)
	c := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	const entry = 2
	c.LastReady, c.GivenEntry = r.clock.Now(), entry
	c.Pending = &supervise.Delivery{ID: "outbox:31", Task: "Take the tree up.", QueuedAt: c.LastReady, Generation: 1, Entry: entry}
	r.seed(root, c)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: c.Role, Claim: c.Token,
			Entry: entry, EntryTask: c.Pending.Task, EntryRaisedAt: c.LastReady})
	}); err != nil {
		t.Fatalf("seed the work of the architect's entry: %v", err)
	}
	r.boot()
	sh := r.dialShim(pauseRigBootToken(c.Token))
	r.awaitState(c.Token, supervise.StateIdle, "the seeded architect is idle, with its entry still untaken")
	r.clock.advance(ownRecoveryStallBound + time.Minute)

	r.arm(root.Key, record.ArchitectTookNothing, "pass 1")
	r.pass("stall-1")
	beforeCompact := r.stored(c.Token)
	compact := r.effects(root.Key).wantStep(t, "pass 1", "compact", "took-nothing", 1)
	r.pass("stall-while-compaction-queued")
	r.effects(root.Key).want(t, "another pass while the compaction is queued", []string{"compact"}, nil)
	r.answerCompaction(sh, compact, true)
	afterCompact := r.stored(c.Token)
	if beforeCompact.Session != c.Session || afterCompact.Session != c.Session || afterCompact.Generation != c.Generation {
		t.Fatalf("pass 1: compaction moved the session/launch from %q/%d to %q/%d, want %q/%d throughout",
			beforeCompact.Session, beforeCompact.Generation, afterCompact.Session, afterCompact.Generation, c.Session, c.Generation)
	}
	first := r.wantMark(c.Token, "took-nothing", 1, "compact", "ran")

	r.clock.advanceTo(first.ended.Add(ownRecoveryStallBound + time.Minute))
	r.arm(root.Key, record.ArchitectTookNothing, "pass 2")
	r.pass("stall-2")
	rows := r.effects(root.Key)
	rows.want(t, "pass 2", []string{"compact", "fresh_session"}, nil)
	fresh := rows.steps[1]
	fresh.wantRef(t, "pass 2", "took-nothing", 2)
	launches := len(r.rt.launchesOf(c.Token))
	newSession := r.fresh(c, fresh, launches)
	second := r.wantMark(c.Token, "took-nothing", 2, "fresh_session", "ran")
	// A fresh claim can owe the entry again. Give the ordinary start a chance to
	// deliver it, and do not acknowledge a turn on either session.
	r.pass("offer-entry-to-new-session")
	r.makeDue(record.OutboxKindSupervise, root.Key)
	r.eventually("the relaunched architect to hold its entry, unconfirmed", func() bool {
		pending := r.stored(c.Token).Pending
		return pending != nil && pending.Entry == entry && pending.ConfirmedAt.IsZero()
	})
	newSession = r.stored(c.Token)
	if newSession.Pending == nil {
		t.Fatal("UNKNOWN: the relaunched architect's entry stopped being pending before the next pass")
	}
	r.clock.advanceTo(newSession.LastReady.Add(ownRecoveryStallBound + time.Minute))
	r.clock.advanceTo(newSession.Pending.QueuedAt.Add(ownRecoveryStallBound + time.Minute))
	r.clock.advanceTo(second.ended.Add(ownRecoveryStallBound + time.Minute))

	r.arm(root.Key, record.ArchitectTookNothing, "pass 3")
	r.pass("stall-3")
	r.sameSessionAndLaunches(newSession, launches+1, "pass 3")
	rows = r.effects(root.Key)
	rows.want(t, "pass 3, no controller registered", []string{"compact", "fresh_session"}, nil)
	if rows.controllerRows != 0 {
		t.Fatalf("pass 3: wrote %d controller notices without a registered controller, want none", rows.controllerRows)
	}
	r.wantMark(c.Token, "took-nothing", 2, "fresh_session", "ran")

	registerProjectController(t, r.pool, r.cfg.Project)
	r.arm(root.Key, record.ArchitectTookNothing, "pass 4")
	r.pass("stall-4")
	r.sameSessionAndLaunches(newSession, launches+1, "pass 4")
	rows = r.effects(root.Key)
	rows.want(t, "pass 4, controller registered", []string{"compact", "fresh_session"}, []string{"controller_notice/architect-stalled"})
	if rows.controllerRows != 1 {
		t.Fatalf("pass 4: wrote %d controller notices, want exactly the one architect-stalled", rows.controllerRows)
	}
	wantRecoveryReason(t, rows.notices[0].reason, "compact", "fresh session")
	r.wantMark(c.Token, "took-nothing", 2, "fresh_session", "spent")
}

func TestTheDaemonRunsItsOwnRecovery(t *testing.T) {
	t.Parallel()
	t.Run("a skipped recovery did not tell the controller", TestARecoveryStoppedWithoutNoticeDoesNotHideAnotherClaimsOutage)
	t.Run("recovery refused", testOwnWorkerRecoveryRefused)
	t.Run("a root that is no stop", func(t *testing.T) {
		t.Parallel()
		t.Run("a legacy linger on the root", testOwnRecoveryUnderALegacyLinger)
	})
	t.Run("a root that waits on a person", testOwnRecoveryPersonWait)
	for _, tc := range []struct {
		name       string
		controller bool
		compactOK  bool
		cleanTurn  bool
	}{
		{name: "six provider errors, one more, then a new run of six", controller: true, compactOK: true},
		{name: "a refused summary still takes the next step", controller: true},
		{name: "a clean turn requires a new run of six", controller: true, compactOK: true, cleanTurn: true},
		{name: "no controller registered when a provider-errors notice is due", compactOK: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnRecoveryRig(t)
			root := r.root(r.issue(911), phase.Implementing)
			c := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
			trace := &ownRecoveryDecisions{token: c.Token}
			r.o.storeTracer = trace
			r.seed(root, c)
			r.boot()
			sh := r.dialShim(pauseRigBootToken(c.Token))
			if tc.controller {
				registerProjectController(t, r.pool, r.cfg.Project)
			}
			for seq := uint64(1); seq <= 6; seq++ {
				r.providerError(c.Token, c.Generation, seq, 529)
			}
			r.awaitEffect(root.Key, "compact", "provider-errors")
			if got := r.stored(c.Token); got.Session != c.Session || got.ProviderErrorRun != 6 {
				t.Fatalf("after six provider errors: session %q, run %d; want %q and 6", got.Session, got.ProviderErrorRun, c.Session)
			}
			compact := r.effects(root.Key).wantStep(t, "the sixth provider error", "compact", "provider-errors", 1)
			r.answerCompaction(sh, compact, tc.compactOK)
			if got := r.stored(c.Token); got.Session != c.Session || got.Generation != c.Generation {
				t.Fatalf("compaction moved %q/%d to %q/%d", c.Session, c.Generation, got.Session, got.Generation)
			}
			outcome := "refused"
			if tc.compactOK {
				outcome = "ran"
			}
			mark := r.wantMark(c.Token, "provider-errors", 1, "compact", outcome)
			r.clock.advanceTo(mark.ended.Add(time.Second))

			if tc.cleanTurn {
				r.clock.advance(time.Millisecond)
				r.handle(c.Token, supervise.RequestTurnOutcome{Claim: c.Token, Generation: c.Generation, Sequence: 7, Unprompted: true})
				before := trace.finished()
				r.providerError(c.Token, c.Generation, 8, 529)
				r.awaitProviderDecisions(trace, before+1)
				r.effects(root.Key).want(t, "one error after a clean turn", []string{"compact"}, nil)
				r.wantMark(c.Token, "provider-errors", 1, "compact", "ran")
				for seq := uint64(9); seq <= 13; seq++ {
					r.providerError(c.Token, c.Generation, seq, 529)
				}
			} else {
				r.providerError(c.Token, c.Generation, 7, 529)
			}
			r.awaitEffect(root.Key, "fresh_session", "provider-errors")
			rows := r.effects(root.Key)
			rows.want(t, "one provider error after compaction", []string{"compact", "fresh_session"}, nil)
			fresh := rows.steps[1]
			fresh.wantRef(t, "one provider error after compaction", "provider-errors", 2)
			launches := len(r.rt.launchesOf(c.Token))
			newSession := r.fresh(c, fresh, launches)
			mark = r.wantMark(c.Token, "provider-errors", 2, "fresh_session", "ran")
			r.clock.advanceTo(mark.ended.Add(time.Second))

			before := trace.finished()
			for seq := uint64(1); seq <= 6; seq++ {
				r.providerError(c.Token, newSession.Generation, seq, 529)
			}
			r.awaitProviderDecisions(trace, before+1)
			if !tc.controller {
				// The sixth post-recovery decision has committed without a controller.
				r.sameSessionAndLaunches(newSession, launches+1, "six more errors without a controller")
				r.withoutController(root.Key, c.Token, []string{"compact", "fresh_session"}, "ran")
				registerProjectController(t, r.pool, r.cfg.Project)
				r.providerError(c.Token, newSession.Generation, 7, 529)
				r.awaitProviderDecisions(trace, before+2)
			}
			r.awaitEffectAfter(root.Key, "fresh_session", "provider-errors", fresh.id)
			wantNotices := []string{"notice/provider-errors", "controller_notice/provider-errors"}
			r.sameSessionAndLaunches(newSession, launches+1, "the final provider-errors notice")
			rows = r.effects(root.Key)
			rows.want(t, "the final provider-errors notice", []string{"compact", "fresh_session"}, wantNotices)
			for _, notice := range rows.notices {
				wantRecoveryReason(t, notice.reason, "compact", "fresh session")
			}
			r.wantMark(c.Token, "provider-errors", 2, "fresh_session", "spent")

			before = trace.finished()
			r.providerError(c.Token, newSession.Generation, 8, 529)
			r.awaitProviderDecisions(trace, before+1)
			r.sameSessionAndLaunches(newSession, launches+1, "one later error in the same run")
			r.effects(root.Key).want(t, "one later error in the same run", []string{"compact", "fresh_session"}, wantNotices)
		})
	}
	t.Run("the same cause again on the fresh session's launch", func(t *testing.T) {
		t.Parallel()
		r := newOwnRecoveryRig(t)
		root := r.root(r.issue(912), phase.Implementing)
		c := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
		r.seed(root, c)
		r.boot()
		r.dialShim(pauseRigBootToken(c.Token))
		r.providerError(c.Token, c.Generation, 1, 400)
		r.awaitEffect(root.Key, "fresh_session", "worker-died")
		failed := r.stored(c.Token)
		if failed.State != supervise.StateFailed || failed.FailureCause != supervise.CauseProviderError {
			t.Fatalf("first failure = %s / %q, want failed / provider_error", failed.State, failed.FailureCause)
		}
		fresh := r.effects(root.Key).wantStep(t, "first failed launch", "fresh_session", "failed-worker", 1)
		// Give the real handler the same failed launch under a different fact ID,
		// before the first row runs. This bypasses intake's event-ID deduplication.
		r.applyFact("supervise", "duplicate-failed-launch", intake.ClaimFailedOf(failed, r.supervisor().deps.Limits))
		r.effects(root.Key).want(t, "another report of the first failed launch", []string{"fresh_session"}, nil)
		if got := r.recordOf(root.Key); got == nil || got.Hold != nil {
			t.Fatalf("the first failed launch ended the owning work before recovery: %+v", got)
		}
		launches := len(r.rt.launchesOf(c.Token))
		newSession := r.fresh(c, fresh, launches)
		r.wantMark(c.Token, "failed-worker", 1, "fresh_session", "ran")

		r.providerError(c.Token, newSession.Generation, 1, 400)
		r.awaitEffectAfter(root.Key, "fresh_session", "worker-died", fresh.id)
		r.sameSessionAndLaunches(newSession, launches+1, "the replacement launch's own failure")
		rows := r.effects(root.Key)
		rows.want(t, "the replacement launch's own failure", []string{"fresh_session"}, []string{"notice/worker-died"})
		failedAgain := r.stored(c.Token)
		notice := rows.notices[0]
		if notice.phase != string(phase.Implementing) || notice.cause != string(supervise.CauseProviderError) ||
			notice.detail != failedAgain.Failure || strings.Contains(notice.reason, "does not work") {
			t.Fatalf("worker-died = %+v, want the owning implementation's decision for the replacement launch, not a failure of a non-owner", notice)
		}
		if got := r.recordOf(root.Key); got == nil || got.Hold != nil || got.Phase == phase.Held {
			t.Fatalf("the replacement launch's failure left a held issue: %+v", got)
		}
		r.applyFact("supervise", "duplicate-replacement-launch-failure", intake.ClaimFailedOf(failedAgain, r.supervisor().deps.Limits))
		r.effects(root.Key).want(t, "another report of the replacement launch's failure", []string{"fresh_session"}, []string{"notice/worker-died"})
	})
	testOwnRecoveryFallbacks(t)
}

func testOwnRecoveryPersonWait(t *testing.T) {
	t.Parallel()
	t.Run("a fresh session queued before the wait", testOwnRecoveryQueuedBeforeTheWait)
	t.Run("a wait on a person, then its answer", func(t *testing.T) {
		t.Parallel()
		r := newOwnRecoveryRig(t)
		const ask = "ask-recovery-wait"
		root := r.root(r.issue(913), phase.AwaitingPerson)
		root.Awaiting = &record.Awaiting{Ask: ask, Since: record.EventMark{Seq: 11, At: r.clock.Now()}}
		c := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
		// The gate refuses to start the kept session; the ordinary outbox
		// start records that failure on this claim. A fresh session drops
		// the kept session before it reaches the gate.
		r.o.checkLaunch = func(_ context.Context, launched supervise.Claim) error {
			if launched.Token == c.Token && launched.Session == c.Session {
				return errors.New("cannot resume the kept session")
			}
			return nil
		}
		holdRecovery := r.o.holdOutbox
		r.o.holdOutbox = func(row record.OutboxRow) bool {
			if row.Issue == root.Key && row.Kind == record.OutboxKindSupervise && row.Attempts > 0 {
				var p struct{ Op string }
				if json.Unmarshal(row.Payload, &p) == nil && p.Op == "start" {
					// Leave the first failed start in backoff while the next
					// admission pass and the recovery see it.
					return true
				}
			}
			return holdRecovery(row)
		}
		r.seed(root, c)
		r.boot()
		r.dialShim(pauseRigBootToken(c.Token))
		r.applyFact("dispatch", "recovery-question", intake.DispatchAskOpened{Key: root.Key, Ask: ask, Kind: record.AskQuestion,
			AuthorSession: c.Session, Mark: record.EventMark{Seq: 10, At: r.clock.Now()}})
		if got := r.recordOf(root.Key); got == nil || !got.AwaitingPerson() {
			t.Fatalf("the root did not enter its wait on a person: %+v", got)
		}
		r.providerError(c.Token, c.Generation, 1, 400)
		failed := r.awaitState(c.Token, supervise.StateFailed, "the architect failed while the root waits")
		failedLaunches := len(r.rt.launchesOf(c.Token))
		registerProjectController(t, r.pool, r.cfg.Project)
		var duringWait [2]int
		for i := range duringWait {
			label := fmt.Sprintf("waiting pass %d", i+1)
			r.arm(root.Key, record.ArchitectClaimUnreachable, label)
			r.pass(label)
			r.sameSessionAndLaunches(failed, failedLaunches, label)
			duringWait[i] = r.waitingPass(root.Key, c.Token, label)
		}

		// Make the ordinary answered-wait start fail to resume the kept session.
		// This is the start's real outbox attempt, not a new tree run or a planted mark.
		beforeStart := r.count(`select coalesce(max(id), 0) from outbox_written where issue = $1`, root.Key)
		r.applyFact("dispatch", "recovery-answer", intake.DispatchAskClosed{Key: root.Key, Ask: ask, Kind: record.AskQuestion, State: "answered",
			Actor: dispatch.Actor{Kind: "user", ID: "person"}, Mark: record.EventMark{Seq: 12, At: r.clock.Now()}})
		r.pass("answer-person-wait")
		r.makeDue(record.OutboxKindSupervise, root.Key)
		r.eventually("the answered wait's start to fail against this architect", func() bool {
			return r.count(`select count(*) from outbox where issue = $1 and id > $2 and kind = 'supervise'
				and payload->>'op' = 'start' and attempts > 0`, root.Key, beforeStart) != 0
		})
		if got := r.recordOf(root.Key); got == nil || got.AwaitingPerson() || got.TreeRun() != root.TreeRun() {
			t.Fatalf("the person's answer did not resume the same run: %+v", got)
		}
		r.arm(root.Key, record.ArchitectClaimUnreachable, "after the person's answer and the failed start")
		r.pass("after-answer-failed-start")
		rows := r.effects(root.Key)
		rows.want(t, "after the person's answer", []string{"fresh_session"}, []string{"controller_notice/architect-stalled"})
		for i, count := range duringWait {
			if count != 0 {
				t.Fatalf("waiting pass %d: recovery-mark count = %d, want 0", i+1, count)
			}
		}
		fresh := rows.steps[0]
		fresh.wantRef(t, "after the person's answer", "claim-unreachable", 1)
		launches := len(r.rt.launchesOf(c.Token))
		newSession := r.fresh(r.stored(c.Token), fresh, launches)
		mark := r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "ran")
		r.providerError(c.Token, newSession.Generation, 1, 400)
		r.awaitState(c.Token, supervise.StateFailed, "the new session also failed")
		r.clock.advanceTo(mark.ended.Add(ownRecoveryStallBound + time.Minute))
		r.arm(root.Key, record.ArchitectClaimUnreachable, "after the last recovery's bound")
		r.pass("after-last-recovery-bound")
		r.sameSessionAndLaunches(newSession, launches+1, "after the last recovery's bound")
		want := []string{"controller_notice/architect-stalled", "controller_notice/architect-stalled"}
		rows = r.effects(root.Key)
		rows.want(t, "after the last recovery's bound", []string{"fresh_session"}, want)
		wantRecoveryReason(t, rows.notices[1].reason, "fresh session")
		r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "spent")
		r.pass("after-spent")
		r.effects(root.Key).want(t, "one more pass after the ladder's notice", []string{"fresh_session"}, want)
	})
}

func testOwnRecoveryQueuedBeforeTheWait(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(917), phase.Admitted)
	c := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	r.seed(root, c)
	r.boot()
	r.dialShim(pauseRigBootToken(c.Token))
	registerProjectController(t, r.pool, r.cfg.Project)
	r.providerError(c.Token, c.Generation, 1, 400)
	failed := r.awaitState(c.Token, supervise.StateFailed, "the architect failed before the root waited")
	r.arm(root.Key, record.ArchitectClaimUnreachable, "before the person wait")
	r.pass("queue-before-person-wait")
	fresh := r.effects(root.Key).wantStep(t, "before the person wait", "fresh_session", "claim-unreachable", 1)

	open := r.recordOf(root.Key)
	if open == nil || open.Phase != phase.Admitted || open.AwaitingPerson() {
		t.Fatalf("the queued recovery's root before the question = %+v, want admitted and not waiting", open)
	}
	const ask = "ask-after-queued-recovery"
	r.applyFact("dispatch", "question-after-queued-recovery", intake.DispatchAskOpened{
		Key: root.Key, Ask: ask, Kind: record.AskQuestion, AuthorSession: failed.Session,
		Mark: record.EventMark{Seq: max(open.HandoutSeq, open.LastDispatchSeq) + 1, At: r.clock.Now()},
	})
	r.pass("enter-wait-with-queued-recovery")
	if got := r.recordOf(root.Key); got == nil || !got.AwaitingPerson() || got.Awaiting.Ask != ask || got.TreeRun() != open.TreeRun() {
		t.Fatalf("the question left the root at %+v, want the same run waiting on %s", got, ask)
	}
	r.arm(root.Key, record.ArchitectClaimUnreachable, "while the queued recovery waits")
	r.pass("repeat-pass-with-queued-recovery")
	waitNotice := []string{"controller_notice/architect-stalled"}
	rows := r.effects(root.Key)
	rows.want(t, "while the root waits and the recovery is still queued", []string{"fresh_session"}, waitNotice)
	wantRecoveryReason(t, rows.notices[0].reason, "waits on a person")

	launches := len(r.rt.launchesOf(c.Token))
	r.fresh(failed, fresh, launches)
	if got := r.recordOf(root.Key); got == nil || !got.AwaitingPerson() || got.Awaiting.Ask != ask {
		t.Fatalf("the fresh session took the root out of its wait on %s: %+v", ask, got)
	}
	r.effects(root.Key).want(t, "after the queued fresh session ran during the wait", []string{"fresh_session"}, waitNotice)
	r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "ran")
	if marks := r.count(`select count(*) from recoveries where claim = $1`, string(c.Token)); marks != 1 {
		t.Fatalf("the wait left %d recovery marks, want only the one queued before the question", marks)
	}
}

func testOwnWorkerRecoveryRefused(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	const entry = 11
	root := r.root(r.issue(918), phase.Implementing)
	c := r.running(root.Key, claim.RoleImplementer, supervise.StateFailed)
	c.Locator, c.FailedAt = nil, r.clock.Now()
	c.GivenEntry, c.ServedEntry = entry, entry
	c.FailureCause, c.Failure = supervise.CauseProviderError, "the provider refused the implementation turn permanently"
	architect := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	r.seed(root, c, architect)
	run := seedEntryRun(t, r.pool, root.Key, c.Role, record.RunEntry{Entry: entry, Task: "Work the implementation."}, r.clock.Now())

	// The store says another claim owns the old session. The listener refuses to say
	// where this role leads, so the real fresh-session effect must not discard it.
	if holders, err := r.st.HoldSessions(r.ctx, r.project, architect.Token, supervise.RecordedHolds(c.Session, "")); err != nil ||
		!slices.Equal(holders, []claim.Token{architect.Token}) {
		t.Fatalf("seed the conflicting session owner: holders %v, error %v", holders, err)
	}
	var lookups atomic.Int64
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet && req.URL.Path == "/v1/roles/"+string(c.Token) {
			lookups.Add(1)
			http.Error(w, "role lookup refused by the listener", http.StatusForbidden)
			return
		}
		r.envoy.serve(w, req)
	}))
	t.Cleanup(listener.Close)
	r.cfg.EnvoyURL = listener.URL
	r.envoy.hold(architect.Token)
	holdRecovery := r.o.holdOutbox
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		if row.Issue == root.Key && row.Kind == record.OutboxKindSupervise {
			var p struct{ Op string }
			if json.Unmarshal(row.Payload, &p) == nil && p.Op == "start" {
				// Read the failed launch and the core's retry before the retry changes them.
				return true
			}
		}
		return holdRecovery(row)
	}
	r.boot()
	failed := r.stored(c.Token)
	fact := intake.ClaimFailedOf(failed, r.supervisor().deps.Limits)
	r.applyFact("supervise", "live-worker-failure-before-refused-recovery", fact)
	r.awaitEffect(root.Key, "fresh_session", "worker-died")
	fresh := r.effects(root.Key).wantStep(t, "before the live recovery refusal", "fresh_session", "failed-worker", 1)
	launches := len(r.rt.launchesOf(c.Token))
	before := lookups.Load()

	r.makeRecoveryDue(fresh)
	r.awaitFinished(fresh)
	r.sameSessionAndLaunches(failed, launches, "the refused recovery")
	if got := r.recordOf(root.Key); got == nil || got.Hold != nil || got.Phase == phase.Held {
		t.Fatalf("the live recovery refusal left a held issue: %+v", got)
	}
	if held := r.count(`select count(*) from plan_tasks where issue = $1
		and (state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')`, root.Key); held != 0 {
		t.Fatalf("the live recovery refusal wrote %d held or stopped task rows, want none", held)
	}
	if forbidden := r.count(`select count(*) from outbox_written where issue = $1 and
		((kind = 'notice' and payload->>'kind' = 'held') or kind in ('issue_suspend', 'issue_release') or
		 (kind = 'supervise' and payload->>'op' in ('suspend', 'idle_release', 'release', 'end_session')))`, root.Key); forbidden != 0 {
		t.Fatalf("the live recovery refusal wrote %d legacy held, stop or idle-release effects, want none", forbidden)
	}
	steps, notices := []string{"fresh_session"}, []string{"notice/worker-died"}
	rows := r.effects(root.Key)
	rows.want(t, "the live recovery refusal", steps, notices)
	notice := rows.notices[0]
	if notice.phase != string(phase.Implementing) || notice.cause != string(supervise.CauseProviderError) || notice.detail != failed.Failure {
		t.Fatalf("worker-died = %+v, want the exact failed implementation entry's cause and detail", notice)
	}
	mark := r.wantMark(c.Token, "failed-worker", 1, "fresh_session", "spent")
	if lookups.Load() <= before || !strings.Contains(mark.refusal, "the Envoy listener refuses the lookup") {
		t.Fatalf("spent recovery refusal = %q after %d role lookups, want a real listener refusal", mark.refusal, lookups.Load()-before)
	}
	wantRecoveryReason(t, notice.reason, "fresh session refused", "the envoy listener refuses the lookup")

	key := fmt.Sprintf("worker-failed:%s:%d", c.Token, failed.Generation)
	place := run.Ref.Place().TaskPlace().Position
	if got := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' = 'end_step' and fx #>> '{Workflow,Step,Claim}' = $3
		and fx #>> '{Workflow,Step,Task}' = $4 and (fx #>> '{Workflow,Step,Entry}')::bigint = $5
		and (fx #>> '{Workflow,Step,Generation}')::bigint = $6 and fx #>> '{Workflow,Step,Result}' = 'failed'
		and (fx #>> '{Workflow,Step,Place}')::bigint = $7 and (fx #>> '{Workflow,Step,ReturnedTo}')::bigint = $7`,
		root.Key, key, string(c.Token), run.Ref.Task().String(), entry, root.Generation, place); got != 1 {
		t.Fatalf("core ended the refused launch's exact failed entry %d times, want one failed end of entry %d", got, entry)
	}
	if got := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' in ('owe_task', 'owe_entry') and fx #>> '{Workflow,Owe,Claim}' = $3
		and fx #>> '{Workflow,Owe,Task}' = $4 and (fx #>> '{Workflow,Owe,Entry}')::bigint = $5
		and (fx #>> '{Workflow,Owe,Place}')::bigint = $6 and fx #>> '{Workflow,Owe,MovedBack}' = 'true'`,
		root.Key, key, string(c.Token), run.Ref.Task().String(), entry+1, place); got != 1 {
		t.Fatalf("core owed the refused launch's retry %d times, want one retry at entry %d", got, entry+1)
	}
	r.applyFact("supervise", "same-worker-failure-after-refused-recovery", fact)
	r.effects(root.Key).want(t, "after replaying the refused launch's failure", steps, notices)
	delivered := func() int {
		count := 0
		for _, publish := range r.envoy.publishedTo(architect.Token) {
			if publish.message == noticeSummary("worker-died", root.Key) {
				count++
			}
		}
		return count
	}
	r.eventually("the owning architect to receive the refused launch's worker-died notice", func() bool { return delivered() != 0 })
	if got := delivered(); got != 1 {
		t.Fatalf("the owning architect received %d worker-died notices, want exactly one", got)
	}
}

func testOwnRecoveryUnderALegacyLinger(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(919), phase.Admitted)
	until := r.clock.Now().Add(time.Hour)
	root.LingerUntil = &until
	child := r.root(r.issue(921), phase.Implementing)
	child.Tree, child.Parent = root.Key, &root.Key
	c := r.running(child.Key, claim.RoleImplementer, supervise.StateIdle)
	c.Tree = root.Key
	r.seed(root)
	r.seed(child, c)
	r.board.place(child.Key, child.DispatchStatus, root.Key, true)
	r.boot()
	r.dialShim(pauseRigBootToken(c.Token))
	if got := r.recordOf(root.Key); got == nil || got.Status != "in_progress" || !got.Lingers() {
		t.Fatalf("legacy root after boot = %+v, want only a linger, not an actual stop", got)
	}
	if got := r.recordOf(child.Key); got == nil || got.Tree != root.Key || got.Phase != phase.Implementing || got.Status != "in_progress" {
		t.Fatalf("child under the legacy root = %+v, want an open implementation in its tree", got)
	}
	r.providerError(c.Token, c.Generation, 1, 400)
	r.awaitEffect(child.Key, "fresh_session", "worker-died")
	fresh := r.effects(child.Key).wantStep(t, "the open child's failed launch under a legacy linger", "fresh_session", "failed-worker", 1)
	failed := r.stored(c.Token)
	launches := len(r.rt.launchesOf(c.Token))
	r.fresh(failed, fresh, launches)
	r.effects(child.Key).want(t, "after the open child changed sessions under a legacy linger", []string{"fresh_session"}, nil)
	r.wantMark(c.Token, "failed-worker", 1, "fresh_session", "ran")
	if got := r.recordOf(root.Key); got == nil || !got.Lingers() || got.Status != "in_progress" {
		t.Fatalf("the child's new session changed the root's legacy linger: %+v", got)
	}
}

func testOwnRecoveryFallbacks(t *testing.T) {
	t.Helper()
	for _, controller := range []bool{true, false} {
		name := "a refused fallback tells the registered controller immediately"
		if !controller {
			name = "a refused last step while no controller is registered"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newOwnRecoveryRig(t)
			r.cfg.WorkerBackends = map[claim.Role]runtime.Backend{claim.RoleImplementer: runtime.BackendClaude}
			root := r.root(r.issue(914), phase.Implementing)
			c := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
			r.seed(root, c)
			r.boot()
			if controller {
				registerProjectController(t, r.pool, r.cfg.Project)
			}
			for seq := uint64(1); seq <= 6; seq++ {
				r.providerError(c.Token, c.Generation, seq, 529)
			}
			r.awaitEffect(root.Key, "compact", "provider-errors")
			row := r.effects(root.Key).wantStep(t, "the sixth provider error on Claude Code", "compact", "provider-errors", 1)
			// Claude Code cannot compact. By the time the row runs, the
			// exact claim is also in a turn, so the fallback must not
			// interrupt it in order to start a fresh session.
			r.handle(c.Token, supervise.StreamTurnStart{Claim: c.Token})
			r.awaitState(c.Token, supervise.StateWorking, "the current session has a live turn")
			launches := len(r.rt.launchesOf(c.Token))
			r.makeRecoveryDue(row)
			r.awaitFinished(row)
			r.sameSessionAndLaunches(c, launches, "the refused fresh-session fallback")
			steps := []string{"compact"}
			notices := []string{"notice/provider-errors", "controller_notice/provider-errors"}
			if !controller {
				r.withoutController(root.Key, c.Token, steps, "refused")
				registerProjectController(t, r.pool, r.cfg.Project)
				r.handle(c.Token, supervise.StreamTurnEnd{Claim: c.Token})
				r.providerError(c.Token, c.Generation, 7, 529)
				r.awaitEffectAfter(root.Key, "fresh_session", "provider-errors", row.id)
			}
			r.effects(root.Key).want(t, "the fallback's refusal with a controller registered", steps, notices)
			if mark := r.wantMark(c.Token, "provider-errors", 2, "fresh_session", "spent"); mark.refusal != "CLAIM_IN_A_TURN" {
				t.Fatalf("the fallback's spent mark names refusal %q, want CLAIM_IN_A_TURN", mark.refusal)
			}
		})
	}
}

func TestARecoveryStoppedWithoutNoticeDoesNotHideAnotherClaimsOutage(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	aIssue, bIssue := r.root(r.issue(915), phase.Implementing), r.root(r.issue(916), phase.Implementing)
	a := r.running(aIssue.Key, claim.RoleImplementer, supervise.StateIdle)
	b := r.running(bIssue.Key, claim.RoleImplementer, supervise.StateIdle)
	r.seed(aIssue, a)
	r.seed(bIssue, b)
	r.boot()
	sh := r.dialShim(pauseRigBootToken(b.Token))
	registerProjectController(t, r.pool, r.cfg.Project)

	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(a.Token, a.Generation, seq, 529)
	}
	r.awaitEffect(aIssue.Key, "compact", "provider-errors")
	queued := r.effects(aIssue.Key).wantStep(t, "claim A's sixth provider error", "compact", "provider-errors", 1)
	open := r.recordOf(aIssue.Key)
	if open == nil || open.Status != "in_progress" || open.Phase != phase.Implementing {
		t.Fatalf("claim A queued recovery on %+v, want an open implementation", open)
	}
	if got := r.stored(a.Token).ProviderErrorRun; got != 6 {
		t.Fatalf("claim A's persisted run before backlog = %d, want 6", got)
	}

	r.board.show(aIssue.Key, "backlog")
	r.applyFact("dispatch", "park-claim-a-before-recovery", intake.DispatchIssue{Key: aIssue.Key, Seq: open.LastDispatchSeq + 1,
		Type: "issue.updated", Status: "backlog", Title: aIssue.Title, Rank: aIssue.Rank, HandedOver: true, ResolvedRepo: liveRepo})
	if got := r.recordOf(aIssue.Key); got == nil || got.Status != "backlog" || got.Phase != phase.Done {
		t.Fatalf("the person's backlog move left claim A's issue at %+v, want its work stopped in backlog", got)
	}
	stopped := r.awaitState(a.Token, supervise.StateQueued, "the backlog move stopped claim A's work")
	launches := len(r.rt.launchesOf(a.Token))
	if r.count(`select count(*) from outbox where id = $1`, queued.id) != 1 {
		t.Fatalf("claim A's compact row %d did not survive the backlog move to reach the recovery guard", queued.id)
	}
	r.makeRecoveryDue(queued)
	r.awaitFinished(queued)
	r.sameSessionAndLaunches(stopped, launches, "claim A's stopped recovery")
	r.effects(aIssue.Key).want(t, "claim A's stopped recovery", []string{"compact"}, nil)
	if mark := r.wantMark(a.Token, "provider-errors", 1, "compact", "spent"); !strings.Contains(mark.refusal, "backlog") {
		t.Fatalf("claim A's spent recovery names refusal %q, want the backlog stop", mark.refusal)
	}
	var actingLaunch uint64
	var controllerTold, cleanTurn bool
	if err := r.pool.QueryRow(r.ctx, `select r.acting_launch, r.controller_told_at is not null, c.clean_turn_at is not null
		from recoveries r join claims c on c.token = r.claim where c.token = $1 and r.recovery = 'provider-errors'`,
		string(a.Token)).Scan(&actingLaunch, &controllerTold, &cleanTurn); err != nil {
		t.Fatalf("read claim A's spent recovery: %v", err)
	}
	if actingLaunch != 0 || controllerTold {
		t.Fatalf("claim A's stopped recovery acted on launch %d or marked the controller told (%t), want neither", actingLaunch, controllerTold)
	}
	if cleanTurn {
		t.Fatal("claim A has a recorded clean turn, so its spent mark cannot probe suppression of this outage")
	}

	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(b.Token, b.Generation, seq, 529)
	}
	r.awaitEffect(bIssue.Key, "compact", "provider-errors")
	compact := r.effects(bIssue.Key).wantStep(t, "claim B's sixth provider error", "compact", "provider-errors", 1)
	r.answerCompaction(sh, compact, true)
	mark := r.wantMark(b.Token, "provider-errors", 1, "compact", "ran")
	r.clock.advanceTo(mark.ended.Add(time.Second))
	r.providerError(b.Token, b.Generation, 7, 529)
	r.awaitEffectAfter(bIssue.Key, "fresh_session", "provider-errors", compact.id)
	steps := []string{"compact", "fresh_session"}
	rows := r.effects(bIssue.Key)
	rows.want(t, "claim B's seventh provider error", steps, nil)
	fresh := rows.steps[1]
	fresh.wantRef(t, "claim B's seventh provider error", "provider-errors", 2)
	bLaunches := len(r.rt.launchesOf(b.Token))
	replacement := r.fresh(b, fresh, bLaunches)
	mark = r.wantMark(b.Token, "provider-errors", 2, "fresh_session", "ran")
	r.clock.advanceTo(mark.ended.Add(time.Second))

	if got := r.stored(a.Token); got.Project != replacement.Project || got.ProviderErrorRun < 6 {
		t.Fatalf("claim A no longer shares claim B's outage: project %q, persisted error run %d; want the same project and at least 6 errors",
			got.Project, got.ProviderErrorRun)
	}
	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(b.Token, replacement.Generation, seq, 529)
	}
	// The transaction writes the architect's row even when its controller row is suppressed.
	r.awaitEffectAfter(bIssue.Key, "fresh_session", "provider-errors", fresh.id)
	r.sameSessionAndLaunches(replacement, bLaunches+1, "claim B's outage after its fresh session")
	r.effects(bIssue.Key).want(t, "claim B's renewed outage after claim A's backlog stop",
		steps, []string{"notice/provider-errors", "controller_notice/provider-errors"})
	r.wantMark(b.Token, "provider-errors", 2, "fresh_session", "spent")
}

// Use the daemon's own handlers and outbox lanes, with a real store and a stub
// worker stream. The clock controls expiry; the test supplies admission passes.
type ownRecoveryRig struct {
	*pauseDaemonRig
	runRecovery atomic.Int64
}

func newOwnRecoveryRig(t *testing.T) *ownRecoveryRig {
	t.Helper()
	r := &ownRecoveryRig{pauseDaemonRig: newPauseDaemonRig(t, func(cfg *config.Config) {
		cfg.ControllerLaunch = config.ControllerLaunchOperator
		// The stub never takes a turn on the architect's entry. Do not let
		// an unrelated prompt timer retire that task as the test clock moves.
		cfg.WorkerRPCTimeout = time.Hour
	})}
	r.o.controllerTicks = make(chan time.Time)
	r.o.entrySweep = time.Hour
	// Inspect the committed row and stored claim before allowing its
	// effect. Ordinary starts and notices still go through their lanes.
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		if row.Kind != record.OutboxKindSupervise || row.ID == r.runRecovery.Load() {
			return false
		}
		var p struct{ Op string }
		return json.Unmarshal(row.Payload, &p) == nil && (p.Op == "compact" || p.Op == "fresh_session")
	}
	recordOutboxWrites(t, r.pool)
	return r
}

func (r *ownRecoveryRig) pass(id string) {
	r.t.Helper()
	r.applyFact("test", id, intake.ControllerTick{})
}

func (r *ownRecoveryRig) arm(issue string, want record.ArchitectStallArm, where string) {
	r.t.Helper()
	// The per-issue route calls Admission.ArchitectStallArmsOf. Its read
	// consults neither the controller registration nor the recovery marks.
	status, body := r.d.request(http.MethodGet, "/legion/v1/issues/"+issue+"/record", nil, true)
	if status != http.StatusOK {
		r.t.Fatalf("%s: UNKNOWN: read %s's record: HTTP %d %s", where, issue, status, body)
	}
	var view struct{ ArchitectStalls []record.ArchitectStallArm }
	if err := json.Unmarshal(body, &view); err != nil {
		r.t.Fatalf("%s: decode %s's record: %v", where, issue, err)
	}
	if !slices.Contains(view.ArchitectStalls, want) {
		r.t.Fatalf("%s: UNKNOWN: %s has arms %v, want the %q premise", where, issue, view.ArchitectStalls, want)
	}
}

func (r *ownRecoveryRig) stored(token claim.Token) supervise.Claim {
	r.t.Helper()
	c, found, err := r.st.ReadClaim(r.ctx, token)
	if err != nil || !found {
		r.t.Fatalf("read stored claim %s: found=%t, error=%v", token, found, err)
	}
	return c
}

func (r *ownRecoveryRig) providerError(token claim.Token, generation, seq uint64, status int) {
	r.t.Helper()
	r.clock.advance(time.Millisecond)
	r.handle(token, supervise.RequestTurnOutcome{Claim: token, Generation: generation, Sequence: seq,
		Unprompted: true, Refused: true, HTTPStatus: status, Message: "the provider refused the turn"})
}

func (r *ownRecoveryRig) awaitEffect(issue, op, notice string) {
	r.t.Helper()
	r.awaitEffectAfter(issue, op, notice, 0)
}

func (r *ownRecoveryRig) awaitEffectAfter(issue, op, notice string, after int64) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("%s to write %q or %q", issue, op, notice), func() bool {
		return r.count(`select count(*) from outbox_written where issue = $1 and id > $4 and
			((kind = 'supervise' and payload->>'op' = $2) or
			 (kind in ('notice', 'controller_notice') and payload->>'kind' = $3))`, issue, op, notice, after) > 0
	})
}

func (r *ownRecoveryRig) sameSessionAndLaunches(old supervise.Claim, launches int, where string) {
	r.t.Helper()
	got := r.stored(old.Token)
	if n := len(r.rt.launchesOf(old.Token)); got.Session != old.Session || got.Generation != old.Generation || n != launches {
		r.t.Fatalf("%s: session / generation / launches = %q / %d / %d, want %q / %d / %d",
			where, got.Session, got.Generation, n, old.Session, old.Generation, launches)
	}
}

func (r *ownRecoveryRig) awaitFinished(row ownRecoveryRow) {
	r.t.Helper()
	r.eventually(fmt.Sprintf("the %s row %d to finish", row.op, row.id), func() bool {
		return r.count(`select count(*) from outbox where id = $1`, row.id) == 0
	})
}

// Bring just this fixture row's due time into range of both clocks. It may
// already be leased, in which case the lane, not this test, owns it.
func (r *ownRecoveryRig) makeRecoveryDue(row ownRecoveryRow) {
	r.t.Helper()
	r.runRecovery.Store(row.id)
	if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2
		where id = $1 and coalesce(lease_token, '') = '' and next_at > $2`, row.id, r.dueNow()); err != nil {
		r.t.Fatalf("make recovery row %d due: %v", row.id, err)
	}
}

func (r *ownRecoveryRig) answerCompaction(sh *shim, row ownRecoveryRow, success bool) {
	r.t.Helper()
	r.makeRecoveryDue(row)
	for {
		switch f := sh.next().(type) {
		case shimwire.NegotiateProtocol:
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			sh.answerState(f.ID, false)
		case shimwire.Prompt:
			// Acknowledge receipt but never start a turn on the owed task.
			sh.send(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true})
		case shimwire.Handoff:
			response := shimwire.Response{ID: f.ID, Command: shimwire.TypeHandoff, Success: success, Data: []byte(`{}`)}
			if !success {
				response.Error, response.Data = "provider refused the handoff summary", nil
			}
			sh.send(response)
			r.awaitFinished(row)
			return
		default:
			r.t.Fatalf("the shim received %#v, want the daemon's handoff request", f)
		}
	}
}

func (r *ownRecoveryRig) fresh(old supervise.Claim, row ownRecoveryRow, launches int) supervise.Claim {
	r.t.Helper()
	r.makeRecoveryDue(row)
	r.awaitLaunch(old.Token, launches+1)
	r.awaitFinished(row)
	launch := lastLaunch(r.t, r.rt.Runtime, old.Token)
	if launch.Generation <= old.Generation || launch.ResumeSessionFile != "" {
		r.t.Fatalf("fresh_session launch = %+v, want a later launch with no kept session to resume", launch)
	}
	r.dialShim(launch.BootToken)
	r.awaitState(old.Token, supervise.StateShimConnected, "the recovery launch's shim connected")
	session := old.Session + "-fresh"
	r.handle(old.Token, supervise.RequestRegister{Claim: old.Token, Generation: launch.Generation, Session: session,
		SessionFile: "/sessions/" + session + ".jsonl", PluginContract: old.PluginContract})
	r.handle(old.Token, supervise.RequestReady{Claim: old.Token, Generation: launch.Generation, Session: session})
	got := r.stored(old.Token)
	if !supervise.SaidReady(got.State) || got.Session != session || len(r.rt.launchesOf(old.Token)) != launches+1 ||
		got.Abandoned.Session != old.Session || got.Abandoned.Why != "the daemon's own recovery of this agent started it in a new session" {
		r.t.Fatalf("fresh_session: %s on %q, %d launches, abandoned %+v; want %q ready, %d launches, and %q left by the daemon",
			got.State, got.Session, len(r.rt.launchesOf(old.Token)), got.Abandoned, session, launches+1, old.Session)
	}
	return got
}

type ownRecoveryRow struct {
	id                   int64
	kind, op, reason     string
	caseName             string
	step                 int
	phase, cause, detail string
}

type ownRecoveryEffects struct {
	steps, notices []ownRecoveryRow
	controllerRows int
}

type ownRecoveryReader interface {
	Query(context.Context, string, ...any) (pgx.Rows, error)
}

// The audit is a trigger on the real outbox: execution may delete a row before
// the assertion reads it. Read positive steps and prohibited notices together.
func (r *ownRecoveryRig) effects(issue string) ownRecoveryEffects {
	r.t.Helper()
	return readOwnRecoveryEffects(r.t, r.ctx, r.pool, issue)
}

func readOwnRecoveryEffects(t *testing.T, ctx context.Context, db ownRecoveryReader, issue string) ownRecoveryEffects {
	t.Helper()
	rows, err := db.Query(ctx, `select id, kind, coalesce(payload->>'op', payload->>'kind', ''), coalesce(payload->>'reason', ''),
		coalesce(payload->'recovery'->>'case', ''), coalesce((payload->'recovery'->>'step')::int, 0),
		coalesce(payload->>'phase', ''), coalesce(payload->'failure'->>'cause', ''), coalesce(payload->'failure'->>'detail', '')
		from outbox_written where issue = $1 and
		((kind = 'supervise' and payload->>'op' in ('compact', 'fresh_session')) or
		 kind = 'controller_notice' or (kind = 'notice' and
		  (payload->>'kind' in ('architect-stalled', 'provider-errors') or
		   (payload->>'kind' = 'worker-died' and payload->>'role' = 'implementer'))))
		order by id`, issue)
	if err != nil {
		t.Fatalf("read recovery effects for %s: %v", issue, err)
	}
	defer rows.Close()
	var found ownRecoveryEffects
	for rows.Next() {
		var row ownRecoveryRow
		if err := rows.Scan(&row.id, &row.kind, &row.op, &row.reason, &row.caseName, &row.step, &row.phase, &row.cause, &row.detail); err != nil {
			t.Fatalf("read a recovery effect for %s: %v", issue, err)
		}
		if row.kind == "supervise" {
			found.steps = append(found.steps, row)
			continue
		}
		if row.kind == "controller_notice" {
			found.controllerRows++
		}
		if row.op == "architect-stalled" || row.op == "provider-errors" || (row.op == "worker-died" && row.kind == "notice") {
			// The controller can get other notice kinds in this fixture,
			// for example when a root architect fails while waiting.
			// They are not part of the recovery ladder's notice counts.
			found.notices = append(found.notices, row)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read recovery effects for %s: %v", issue, err)
	}
	return found
}

func (e ownRecoveryEffects) want(t *testing.T, where string, steps, notices []string) {
	t.Helper()
	var gotSteps, gotNotices []string
	for _, row := range e.steps {
		gotSteps = append(gotSteps, row.op)
	}
	for _, row := range e.notices {
		gotNotices = append(gotNotices, row.kind+"/"+row.op)
	}
	if !slices.Equal(gotSteps, steps) || !slices.Equal(gotNotices, notices) {
		t.Fatalf("%s: recovery steps = %v, notices = %v; want %v and %v", where, gotSteps, gotNotices, steps, notices)
	}
}

func (e ownRecoveryEffects) wantStep(t *testing.T, where, op, caseName string, step int) ownRecoveryRow {
	t.Helper()
	e.want(t, where, []string{op}, nil)
	e.steps[0].wantRef(t, where, caseName, step)
	return e.steps[0]
}

func (r ownRecoveryRow) wantRef(t *testing.T, where, caseName string, step int) {
	t.Helper()
	if r.caseName != caseName || r.step != step {
		t.Fatalf("%s: %s row %d references %q step %d, want %q step %d", where, r.op, r.id, r.caseName, r.step, caseName, step)
	}
}

func wantRecoveryReason(t *testing.T, reason string, words ...string) {
	t.Helper()
	reason = strings.ReplaceAll(strings.ToLower(reason), "_", " ")
	for _, word := range words {
		if !strings.Contains(reason, word) {
			t.Fatalf("notice reason %q does not name %q", reason, word)
		}
	}
}

type ownRecoveryMark struct {
	step                 int
	op, outcome, refusal string
	ended                time.Time
}

func recoveryMarkRow(t *testing.T, ctx context.Context, db interface {
	QueryRow(context.Context, string, ...any) pgx.Row
}, token claim.Token, caseName string) ownRecoveryMark {
	t.Helper()
	var mark ownRecoveryMark
	if err := db.QueryRow(ctx, `select step, op, outcome, refusal, ended_at from recoveries where claim = $1 and recovery = $2`,
		string(token), caseName).Scan(&mark.step, &mark.op, &mark.outcome, &mark.refusal, &mark.ended); err != nil {
		t.Fatalf("read recovery mark for %s/%s: %v", token, caseName, err)
	}
	return mark
}

func (r *ownRecoveryRig) wantMark(token claim.Token, caseName string, step int, op, outcome string) ownRecoveryMark {
	r.t.Helper()
	mark := recoveryMarkRow(r.t, r.ctx, r.pool, token, caseName)
	if mark.step != step || mark.op != op || mark.outcome != outcome || mark.ended.IsZero() {
		r.t.Fatalf("mark for %s/%s = %+v, want ended %s step %d, %s", token, caseName, mark, op, step, outcome)
	}
	return mark
}

// The waiting notice already exists on the base. Defer the assertion on its
// mark until after the newly required post-answer fresh_session has been read.
func (r *ownRecoveryRig) waitingPass(issue string, token claim.Token, label string) int {
	r.t.Helper()
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	rows := readOwnRecoveryEffects(r.t, r.ctx, tx, issue)
	rows.want(r.t, label, nil, []string{"controller_notice/architect-stalled"})
	wantRecoveryReason(r.t, rows.notices[0].reason, "waits on a person")
	var tableExists bool
	if err := tx.QueryRow(r.ctx, `select to_regclass('recoveries') is not null`).Scan(&tableExists); err != nil {
		r.t.Fatalf("read the recovery mark table's existence: %v", err)
	}
	if !tableExists {
		return -1
	}
	var marked int
	if err := tx.QueryRow(r.ctx, `select count(*) from recoveries where claim = $1 and recovery = 'claim-unreachable'`, string(token)).Scan(&marked); err != nil {
		r.t.Fatalf("%s: read the waiting architect's recovery marks: %v", label, err)
	}
	return marked
}

func (r *ownRecoveryRig) withoutController(issue string, token claim.Token, steps []string, outcome string) {
	r.t.Helper()
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	readOwnRecoveryEffects(r.t, r.ctx, tx, issue).want(r.t, "no controller registered", steps, nil)
	mark := recoveryMarkRow(r.t, r.ctx, tx, token, "provider-errors")
	if mark.step != 2 || mark.op != "fresh_session" || mark.outcome != outcome || mark.ended.IsZero() {
		r.t.Fatalf("without a controller, the provider-errors mark is %+v; want step 2 fresh_session, ended and still %s, not spent", mark, outcome)
	}
	if outcome == "refused" && mark.refusal != "CLAIM_IN_A_TURN" {
		r.t.Fatalf("without a controller, the fallback's refusal = %q, want CLAIM_IN_A_TURN", mark.refusal)
	}
}

// A provider report may finish its notice decision on another goroutine. Wait
// for that transaction to commit before registering the controller or asserting
// that the last report wrote no rows. The tracer is a barrier, not the verdict.
type ownRecoveryDecisions struct {
	token claim.Token
	mu    sync.Mutex
	read  map[*pgx.Conn]bool
	done  int
}

type ownRecoveryCommit struct{}

func (d *ownRecoveryDecisions) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	if conn.PgConn().TxStatus() == 'I' {
		delete(d.read, conn)
	}
	if strings.Contains(strings.ToLower(data.SQL), "from recoveries") && len(data.Args) >= 2 &&
		fmt.Sprint(data.Args[0]) == string(d.token) && fmt.Sprint(data.Args[1]) == "provider-errors" {
		if d.read == nil {
			d.read = make(map[*pgx.Conn]bool)
		}
		d.read[conn] = true
	}
	if d.read[conn] && strings.EqualFold(data.SQL, "commit") {
		return context.WithValue(ctx, ownRecoveryCommit{}, true)
	}
	return ctx
}

func (d *ownRecoveryDecisions) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if ctx.Value(ownRecoveryCommit{}) == true && data.Err == nil {
		d.mu.Lock()
		delete(d.read, conn)
		d.done++
		d.mu.Unlock()
	}
}

func (d *ownRecoveryDecisions) finished() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.done
}

func (r *ownRecoveryRig) awaitProviderDecisions(trace *ownRecoveryDecisions, want int) {
	r.t.Helper()
	r.eventually("the provider-error decisions to commit", func() bool { return trace.finished() >= want })
}
