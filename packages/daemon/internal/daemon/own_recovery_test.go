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
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The bound is ten minutes on both bases; only the newer base exports it as
// workflow.NoTurnBound.
const ownRecoveryStallBound = 10 * time.Minute

func TestAStalledArchitectIsCompactedOnceThenFreshOnceAndNeverAgain(t *testing.T) {
	testOwnRecoveryStallAgain(t)
}

func testOwnRecoveryStallAgain(t *testing.T) {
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
	newSession := r.fresh(c, fresh, launches, sh)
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
	t.Run("a blocked guard settles a queued effect", testOwnRecoveryBlockedGuard)
	t.Run("a stall on stopped work", testOwnRecoveryOnStoppedWork)
	t.Run("one notice for a shared outage", testOwnRecoverySharedOutage)
	t.Run("a stopped claim tells before a live claim", testOwnRecoveryStoppedClaimTold)
	t.Run("a receipt does not spend the first recovery step", testOwnRecoveryAfterLiftingStop)
	t.Run("a stall or an outage again after its fresh session", testOwnRecoveryAgain)
	t.Run("recovery refused", testOwnWorkerRecoveryRefused)
	t.Run("a root that is no stop", func(t *testing.T) {
		t.Parallel()
		t.Run("a legacy linger on the root", testOwnRecoveryUnderALegacyLinger)
		testOwnRecoveryOpenChildCases(t)
	})
	t.Run("a root that waits on a person", testOwnRecoveryPersonWait)
	t.Run("the same cause again on the fresh session's launch", testOwnRecoveryRepeatedWorkerFailure)
	testOwnRecoveryFallbacks(t)
}

func testOwnRecoveryAgain(t *testing.T) {
	t.Parallel()
	t.Run("took nothing", testOwnRecoveryStallAgain)
	t.Run("cannot be reached", testOwnRecoveryUnreachableAgain)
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
			newSession := r.fresh(c, fresh, launches, sh)
			mark = r.wantMark(c.Token, "provider-errors", 2, "fresh_session", "ran")
			r.clock.advanceTo(mark.ended.Add(time.Second))

			beforeNotice := trace.finishedNoticeDecisions()
			for seq := uint64(1); seq <= 6; seq++ {
				r.providerError(c.Token, newSession.Generation, seq, 529)
			}
			r.awaitProviderNoticeDecisions(trace, beforeNotice+1)
			if !tc.controller {
				// The sixth post-recovery decision has committed without a controller.
				r.sameSessionAndLaunches(newSession, launches+1, "six more errors without a controller")
				r.withoutController(root.Key, c.Token, []string{"compact", "fresh_session"}, "ran")
				registerProjectController(t, r.pool, r.cfg.Project)
				r.providerError(c.Token, newSession.Generation, 7, 529)
				r.awaitProviderNoticeDecisions(trace, beforeNotice+2)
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

			before := trace.finished()
			r.providerError(c.Token, newSession.Generation, 8, 529)
			r.awaitProviderDecisions(trace, before+1)
			r.sameSessionAndLaunches(newSession, launches+1, "one later error in the same run")
			r.effects(root.Key).want(t, "one later error in the same run", []string{"compact", "fresh_session"}, wantNotices)
		})
	}
}

func testOwnRecoveryUnreachableAgain(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(923), phase.Admitted)
	c := seedOwnRecoveryArchitect(t, r, root, false)
	r.boot()
	sh := r.dialShim(pauseRigBootToken(c.Token))
	r.providerError(c.Token, c.Generation, 1, 400)
	failed := r.awaitState(c.Token, supervise.StateFailed, "the first architect failed")
	wantOwnRecoveryNoArchitectStart(t, r, root.Key)
	r.arm(root.Key, record.ArchitectClaimUnreachable, "before the first unreachable recovery")
	r.pass("first-unreachable-recovery")
	fresh := r.effects(root.Key).wantStep(t, "the first unreachable recovery", "fresh_session", "claim-unreachable", 1)
	launches := len(r.rt.launchesOf(c.Token))
	replacement := r.fresh(failed, fresh, launches, sh)
	ended := r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "ran").ended
	r.providerError(c.Token, replacement.Generation, 1, 400)
	r.awaitState(c.Token, supervise.StateFailed, "the replacement architect failed")
	wantOwnRecoveryNoArchitectStart(t, r, root.Key)
	r.clock.advanceTo(ended.Add(ownRecoveryStallBound + time.Minute))
	r.arm(root.Key, record.ArchitectClaimUnreachable, "replacement failed without a controller")
	r.pass("replacement-failed-without-controller")
	r.effects(root.Key).want(t, "replacement failed without a controller", []string{"fresh_session"}, nil)
	r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "ran")
	registerProjectController(t, r.pool, r.cfg.Project)
	r.arm(root.Key, record.ArchitectClaimUnreachable, "replacement failed with a controller")
	r.pass("replacement-failed-with-controller")
	r.sameSessionAndLaunches(replacement, launches+1, "after the replacement architect failed")
	rows := r.effects(root.Key)
	rows.want(t, "replacement failed with a controller", []string{"fresh_session"}, []string{"controller_notice/architect-stalled"})
	wantRecoveryReason(t, rows.notices[0].reason, "fresh session")
	r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "spent")
}

func testOwnRecoveryRepeatedWorkerFailure(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	const entry = 11
	root := r.root(r.issue(912), phase.Implementing)
	c := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
	c.GivenEntry, c.ServedEntry = entry, entry
	architect := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	r.seed(root, c, architect)
	r.envoy.hold(architect.Token)
	// Seeding a standing phase opens a run but gives it no numbered entry.
	run := seedEntryRun(t, r.pool, root.Key, c.Role, record.RunEntry{Entry: entry, Task: "Work the implementation."}, r.clock.Now())
	var holdCoreRetry atomic.Bool
	holdRecovery := r.o.holdOutbox
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		if holdCoreRetry.Load() && row.Issue == root.Key && row.Kind == record.OutboxKindSupervise {
			var p struct{ Op string }
			if json.Unmarshal(row.Payload, &p) == nil && p.Op == "start" {
				// Inspect the core's owed retry before its start changes the failed launch.
				return true
			}
		}
		return holdRecovery(row)
	}
	r.boot()
	sh := r.dialShim(pauseRigBootToken(c.Token))
	r.providerError(c.Token, c.Generation, 1, 400)
	r.awaitEffect(root.Key, "fresh_session", "worker-died")
	failed := r.stored(c.Token)
	firstFailure := intake.ClaimFailedOf(failed, r.supervisor().deps.Limits)
	if failed.State != supervise.StateFailed || failed.FailureCause != supervise.CauseProviderError ||
		firstFailure.Launch != c.Generation || firstFailure.Run != root.Generation || firstFailure.Entry != entry {
		t.Fatalf("first failure = %+v in state %s, want provider_error on launch %d, run %d, entry %d",
			firstFailure, failed.State, c.Generation, root.Generation, entry)
	}
	fresh := r.effects(root.Key).wantStep(t, "first failed launch", "fresh_session", "failed-worker", 1)
	// Give the real handler the same failed launch under a different fact ID,
	// before the first row runs. This bypasses intake's event-ID deduplication.
	r.applyFact("supervise", "duplicate-failed-launch", firstFailure)
	r.effects(root.Key).want(t, "another report of the first failed launch", []string{"fresh_session"}, nil)
	if got := r.recordOf(root.Key); got == nil || got.Hold != nil {
		t.Fatalf("the first failed launch ended the owning work before recovery: %+v", got)
	}
	launches := len(r.rt.launchesOf(c.Token))
	newSession := r.fresh(failed, fresh, launches, sh)
	r.wantMark(c.Token, "failed-worker", 1, "fresh_session", "ran")
	if got := roleEntryRun(t, r.pool, root.Key, c.Role); got.Mark != record.RunOpen ||
		got.Claim != run.Claim || got.Role != run.Role || got.Entry.Entry != entry ||
		got.Ref.Task() != run.Ref.Task() || got.Ref.Generation() != run.Ref.Generation() || got.Ref.Place() != run.Ref.Place() {
		t.Fatalf("the fresh session's run = %+v, want the same claim, task, place and numbered entry %d as %v", got, entry, run.Ref)
	}
	r.eventually("the replacement launch to hold the numbered implementation entry", func() bool {
		identity := intake.ClaimFailedOf(r.stored(c.Token), r.supervisor().deps.Limits)
		return identity.Launch == newSession.Generation && identity.Run == root.Generation && identity.Entry == entry
	})

	holdCoreRetry.Store(true)
	beforeFailure := r.count(`select coalesce(max(id), 0) from outbox_written where issue = $1`, root.Key)
	r.providerError(c.Token, newSession.Generation, 1, 400)
	r.awaitEffectAfter(root.Key, "fresh_session", "worker-died", fresh.id)
	r.sameSessionAndLaunches(newSession, launches+1, "the replacement launch's own failure")
	rows := r.effects(root.Key)
	rows.want(t, "the replacement launch's own failure", []string{"fresh_session"}, []string{"notice/worker-died"})
	failedAgain := r.stored(c.Token)
	secondFailure := intake.ClaimFailedOf(failedAgain, r.supervisor().deps.Limits)
	if failedAgain.State != supervise.StateFailed || secondFailure.Cause != firstFailure.Cause ||
		secondFailure.Launch != newSession.Generation || secondFailure.Run != firstFailure.Run || secondFailure.Entry != entry {
		t.Fatalf("replacement failure = %+v in state %s, want the same cause, run and entry on launch %d",
			secondFailure, failedAgain.State, newSession.Generation)
	}
	notice := rows.notices[0]
	if notice.phase != string(phase.Implementing) || notice.cause != string(supervise.CauseProviderError) ||
		notice.detail != failedAgain.Failure || strings.Contains(notice.reason, "does not work") {
		t.Fatalf("worker-died = %+v, want the owning implementation's decision for the replacement launch, not a failure of a non-owner", notice)
	}
	if got := r.recordOf(root.Key); got == nil || got.Hold != nil || got.Phase == phase.Held {
		t.Fatalf("the replacement launch's failure left a held issue: %+v", got)
	}
	if n := r.count(`select count(*) from plan_tasks where issue = $1
		and (state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')`, root.Key); n != 0 {
		t.Fatalf("the replacement launch's failure wrote %d held or stopped task rows, want none", n)
	}
	if n := r.count(`select count(*) from outbox_written where issue = $1 and id > $2 and
		((kind = 'notice' and payload->>'kind' = 'held') or kind in ('issue_suspend', 'issue_release') or
		 (kind = 'supervise' and payload->>'op' in ('suspend', 'idle_release', 'release', 'end_session')))`, root.Key, beforeFailure); n != 0 {
		t.Fatalf("the replacement launch's failure wrote %d held, stop or idle-release effects, want none", n)
	}
	key := fmt.Sprintf("worker-failed:%s:%d", c.Token, failedAgain.Generation)
	place := run.Ref.Place().TaskPlace().Position
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' = 'end_step' and fx #>> '{Workflow,Step,Claim}' = $3
		and fx #>> '{Workflow,Step,Task}' = $4 and (fx #>> '{Workflow,Step,Entry}')::bigint = $5
		and (fx #>> '{Workflow,Step,Generation}')::bigint = $6 and fx #>> '{Workflow,Step,Result}' = 'failed'
		and (fx #>> '{Workflow,Step,Place}')::bigint = $7 and (fx #>> '{Workflow,Step,ReturnedTo}')::bigint = $7`,
		root.Key, key, string(c.Token), run.Ref.Task().String(), entry, root.Generation, place); n != 1 {
		t.Fatalf("the core recorded %d failed ends returning entry %d to its implementation step, want one", n, entry)
	}
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' in ('owe_task', 'owe_entry') and fx #>> '{Workflow,Owe,Claim}' = $3
		and fx #>> '{Workflow,Owe,Task}' = $4 and (fx #>> '{Workflow,Owe,Entry}')::bigint = $5
		and (fx #>> '{Workflow,Owe,Place}')::bigint = $6 and fx #>> '{Workflow,Owe,MovedBack}' = 'true'`,
		root.Key, key, string(c.Token), run.Ref.Task().String(), entry+1, place); n != 1 {
		t.Fatalf("the core owed %d retries of the failed implementation at entry %d, want one", n, entry+1)
	}
	r.applyFact("supervise", "duplicate-replacement-launch-failure", secondFailure)
	r.effects(root.Key).want(t, "another report of the replacement launch's failure", []string{"fresh_session"}, []string{"notice/worker-died"})
	r.awaitFinished(notice)
	delivered := 0
	for _, publish := range r.envoy.publishedTo(architect.Token) {
		if publish.message == noticeSummary("worker-died", root.Key) {
			delivered++
		}
	}
	if delivered != 1 {
		t.Fatalf("the owning architect received %d worker-died notices, want one after replay", delivered)
	}
}

func testOwnRecoveryPersonWait(t *testing.T) {
	t.Parallel()
	for _, controller := range []bool{false, true} {
		name := "no controller registered"
		if controller {
			name = "controller registered"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			t.Run("a fresh session queued before the wait", func(t *testing.T) {
				testOwnRecoveryQueuedBeforeTheWait(t, controller)
			})
			t.Run("a wait on a person, then its answer", func(t *testing.T) {
				testOwnRecoveryWaitThenAnswer(t, controller)
			})
		})
	}
}

// The root holds a real admission slot and its architect has been given the
// numbered entry. Without that entry, boot writes an ordinary start; while
// it is the next move, a failed claim is not yet unreachable.
func seedOwnRecoveryArchitect(t *testing.T, r *ownRecoveryRig, root record.Issue, untaken bool) supervise.Claim {
	t.Helper()
	const entry, task = 2, "Take the tree up."
	at := r.clock.Now()
	c := r.running(root.Key, claim.RoleArchitect, supervise.StateIdle)
	c.LastReady, c.GivenEntry = at, entry
	if untaken {
		c.Pending = &supervise.Delivery{ID: "outbox:31", Task: task, QueuedAt: at, Generation: root.TreeRun(), Entry: entry}
	} else {
		c.ServedEntry = entry
	}
	r.seed(root, c)
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutPhase(ctx, tx, record.PhaseRow{Issue: root.Key, Role: c.Role, Claim: c.Token,
			Entry: entry, EntryTask: task, EntryRaisedAt: at})
	}); err != nil {
		t.Fatalf("seed the architect's current entry: %v", err)
	}
	return c
}

func wantOwnRecoveryNoArchitectStart(t *testing.T, r *ownRecoveryRig, issue string) {
	t.Helper()
	if starts := r.startRows(issue, claim.RoleArchitect); len(starts) != 0 {
		t.Fatalf("UNKNOWN: %s has ordinary architect starts %v, want none", issue, starts)
	}
}

func testOwnRecoveryWaitThenAnswer(t *testing.T, controller bool) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	const ask = "ask-recovery-wait"
	root := r.root(r.issue(913), phase.AwaitingPerson)
	root.Awaiting = &record.Awaiting{Ask: ask, Since: record.EventMark{Seq: 11, At: r.clock.Now()}}
	c := seedOwnRecoveryArchitect(t, r, root, false)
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
			var p record.SuperviseRequest
			if json.Unmarshal(row.Payload, &p) == nil && p.Op == "start" && p.Role == c.Role && p.Awaiting != nil && p.Awaiting.Ask == ask {
				// Leave the first failed start in backoff while the next
				// admission pass and the recovery see it.
				return true
			}
		}
		return holdRecovery(row)
	}
	r.boot()
	sh := r.dialShim(pauseRigBootToken(c.Token))
	r.applyFact("dispatch", "recovery-question", intake.DispatchAskOpened{Key: root.Key, Ask: ask, Kind: record.AskQuestion,
		AuthorSession: c.Session, Mark: record.EventMark{Seq: 10, At: r.clock.Now()}})
	if got := r.recordOf(root.Key); got == nil || !got.AwaitingPerson() {
		t.Fatalf("the root did not enter its wait on a person: %+v", got)
	}
	r.providerError(c.Token, c.Generation, 1, 400)
	failed := r.awaitState(c.Token, supervise.StateFailed, "the architect failed while the root waits")
	wantOwnRecoveryNoArchitectStart(t, r, root.Key)
	failedLaunches := len(r.rt.launchesOf(c.Token))
	if controller {
		registerProjectController(t, r.pool, r.cfg.Project)
	}
	for i := 1; i <= 2; i++ {
		label := fmt.Sprintf("waiting pass %d", i)
		r.arm(root.Key, record.ArchitectClaimUnreachable, label)
		r.pass(label)
		r.sameSessionAndLaunches(failed, failedLaunches, label)
		r.waitingPass(root, c.Token, label, controller, nil, "")
	}

	// Make the ordinary answered-wait start fail to resume the kept session.
	// This is the start's real outbox attempt, not a new tree run or a planted mark.
	r.applyFact("dispatch", "recovery-answer", intake.DispatchAskClosed{Key: root.Key, Ask: ask, Kind: record.AskQuestion, State: "answered",
		Actor: dispatch.Actor{Kind: "user", ID: "person"}, Mark: record.EventMark{Seq: 12, At: r.clock.Now()}})
	r.pass("answer-person-wait")
	// The answer joins the waiting line. The tick can finish before the
	// delivery-rank read commits the start, so wait for the written row.
	var start int
	r.eventually(fmt.Sprintf("UNKNOWN: the person's answer did not queue its ordinary architect start for %s (ask %q) after the rank read", root.Key, ask), func() bool {
		start = r.count(`select coalesce(max(id), 0) from outbox_written where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'role' = 'architect' and payload->'awaiting'->>'Ask' = $2`, root.Key, ask)
		return start != 0
	})
	if _, err := r.pool.Exec(r.ctx, `update outbox set next_at = $2
		where id = $1 and attempts = 0 and coalesce(lease_token, '') = '' and next_at > $2`, start, r.dueNow()); err != nil {
		t.Fatalf("make the answer's start %d due: %v", start, err)
	}
	r.eventually("the answer's own start to fail against this architect and enter backoff", func() bool {
		return r.stored(c.Token).LastStartRow == int64(start) &&
			r.count(`select count(*) from outbox where id = $1 and attempts > 0 and coalesce(lease_token, '') = ''`, start) == 1
	})
	if got := r.recordOf(root.Key); got == nil || got.AwaitingPerson() || got.TreeRun() != root.TreeRun() {
		t.Fatalf("the person's answer did not resume the same run: %+v", got)
	}
	r.arm(root.Key, record.ArchitectClaimUnreachable, "after the person's answer and the failed start")
	r.pass("after-answer-failed-start")
	rows := r.effects(root.Key)
	waitNotices := waitingRecoveryNotices(controller)
	rows.want(t, "after the person's answer", []string{"fresh_session"}, waitNotices)
	fresh := rows.steps[0]
	fresh.wantRef(t, "after the person's answer", "claim-unreachable", 1)
	launches := len(r.rt.launchesOf(c.Token))
	newSession := r.fresh(r.stored(c.Token), fresh, launches, sh)
	mark := r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "ran")
	r.providerError(c.Token, newSession.Generation, 1, 400)
	r.awaitState(c.Token, supervise.StateFailed, "the new session also failed")
	r.clock.advanceTo(mark.ended.Add(ownRecoveryStallBound + time.Minute))
	r.arm(root.Key, record.ArchitectClaimUnreachable, "after the last recovery's bound")
	r.pass("after-last-recovery-bound")
	if !controller {
		r.effects(root.Key).want(t, "the ladder's notice is due without a controller", []string{"fresh_session"}, nil)
		r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "ran")
		registerProjectController(t, r.pool, r.cfg.Project)
		r.arm(root.Key, record.ArchitectClaimUnreachable, "after registering the controller")
		r.pass("after-registering-a-controller")
	}
	r.sameSessionAndLaunches(newSession, launches+1, "after the last recovery's bound")
	want := append(waitNotices, "controller_notice/architect-stalled")
	rows = r.effects(root.Key)
	rows.want(t, "after the last recovery's bound", []string{"fresh_session"}, want)
	wantRecoveryReason(t, rows.notices[len(waitNotices)].reason, "fresh session")
	r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "spent")
	r.pass("after-spent")
	r.effects(root.Key).want(t, "one more pass after the ladder's notice", []string{"fresh_session"}, want)
}

func testOwnRecoveryQueuedBeforeTheWait(t *testing.T, controller bool) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(917), phase.Admitted)
	c := seedOwnRecoveryArchitect(t, r, root, false)
	r.boot()
	sh := r.dialShim(pauseRigBootToken(c.Token))
	if controller {
		registerProjectController(t, r.pool, r.cfg.Project)
	}
	r.providerError(c.Token, c.Generation, 1, 400)
	failed := r.awaitState(c.Token, supervise.StateFailed, "the architect failed before the root waited")
	wantOwnRecoveryNoArchitectStart(t, r, root.Key)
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
	steps := []string{"fresh_session"}
	r.waitingPass(root, c.Token, "while the root waits and the recovery is still queued", controller, steps, "queued")

	launches := len(r.rt.launchesOf(c.Token))
	r.makeRecoveryDue(fresh)
	r.awaitFinished(fresh)
	if mark := recoveryMarkRow(t, r.ctx, r.pool, c.Token, "claim-unreachable"); mark.outcome != "ran" {
		t.Fatalf("queued fresh session stopped during the wait: outcome = %s, session = %q; want a new session",
			mark.outcome, r.stored(c.Token).Session)
	}
	replacement := r.fresh(failed, fresh, launches, sh)
	if got := r.recordOf(root.Key); got == nil || !got.AwaitingPerson() || got.Awaiting.Ask != ask {
		t.Fatalf("the fresh session took the root out of its wait on %s: %+v", ask, got)
	}
	r.waitingPass(root, c.Token, "after the queued fresh session ran during the wait", controller, steps, "ran")

	// Make the unreachable arm true again while the root is still waiting.
	// The completed recovery is old enough to spend if the wait is ignored.
	ended := r.wantMark(c.Token, "claim-unreachable", 1, "fresh_session", "ran").ended
	r.providerError(c.Token, replacement.Generation, 1, 400)
	r.awaitState(c.Token, supervise.StateFailed, "the replacement architect failed during the same wait")
	r.clock.advanceTo(ended.Add(ownRecoveryStallBound + time.Minute))
	r.arm(root.Key, record.ArchitectClaimUnreachable, "after the replacement failed during the wait")
	r.pass("wait-after-a-completed-recovery")
	r.sameSessionAndLaunches(replacement, launches+1, "after the replacement failed during the wait")
	r.waitingPass(root, c.Token, "after the replacement failed during the wait", controller, steps, "ran")
}

type ownRecoveryRefusals struct{ seen atomic.Int64 }

func (p *ownRecoveryRefusals) Apply(_ context.Context, _ pgx.Tx, fact intake.Fact) (intake.Result, error) {
	if _, ok := fact.(intake.RecoveryRefused); ok {
		p.seen.Add(1)
	}
	return intake.Result{}, nil
}

// Observe the typed fact before the real handlers: a mistaken fact can roll its
// transaction back before any SQL evidence of it survives.
func (p *ownRecoveryRefusals) attach(out *outbox) {
	out.handlers = append([]intake.Handler{p}, out.handlers...)
}

func testOwnRecoveryBlockedGuard(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct{ name, status, reason string }{
		{"terminal work", "done", "work has ended"},
		{"recorded backlog", "backlog", "backlog"},
	} {
		t.Run(stop.name, func(t *testing.T) {
			t.Parallel()
			r := newOwnRecoveryRig(t)
			root := r.root(r.issue(922), phase.Implementing)
			worker := r.running(root.Key, claim.RoleImplementer, supervise.StateFailed)
			const entry = 11
			worker.Locator, worker.FailedAt = nil, r.clock.Now()
			worker.GivenEntry, worker.ServedEntry = entry, entry
			worker.FailureCause, worker.Failure = supervise.CauseProviderError, "the provider refused the implementation turn permanently"
			r.seed(root, worker)
			active := seedEntryRun(t, r.pool, root.Key, worker.Role, record.RunEntry{Entry: entry, Task: "Work the implementation."}, r.clock.Now())
			var attached atomic.Pointer[outbox]
			var refusals ownRecoveryRefusals
			r.o.outboxAttached = func(runner *outbox) {
				refusals.attach(runner)
				attached.Store(runner)
			}
			r.boot()
			// The health endpoint serves before this pass. If the boot sees the
			// fixture's stop, admission releases the slot and tells the controller.
			r.eventually("the boot's workflow and admission pass to commit", func() bool {
				return r.count(`select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`) == 1
			})
			out := attached.Load()
			registerProjectController(t, r.pool, r.cfg.Project)
			failed := r.stored(worker.Token)
			failure := intake.ClaimFailedOf(failed, r.supervisor().deps.Limits)
			if failure.Entry != entry || failed.State != supervise.StateFailed || out == nil {
				t.Fatalf("guard fixture: outbox attached=%t, claim %s, failed entry %d; want attached outbox and failed entry %d",
					out != nil, failed.State, failure.Entry, entry)
			}
			r.applyFact("supervise", "failure-before-the-guard-stop", failure)
			fresh := r.effects(root.Key).wantStep(t, "before stopping the work", "fresh_session", "failed-worker", 1)
			if n := r.count(`select count(*) from plan_tasks where issue = $1 and state = 'running'`, root.Key); n != 1 {
				t.Fatalf("guard fixture: found %d running tasks, want the failed entry's one task", n)
			}
			launches := len(r.rt.launchesOf(worker.Token))

			// Record only the stop fact that the guard reads. The full Dispatch
			// stop also settles work: that would remove the exact open run this
			// test needs to show the guard did not send to the core.
			var leased record.OutboxRow
			var auditBefore int64
			var coreBefore int
			if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
				var queued int
				if err := tx.QueryRow(ctx, `select coalesce(max(id), 0),
					count(*) filter (where id = $2 and kind = 'supervise' and payload->>'op' = 'fresh_session')
					from outbox_written where issue = $1`, root.Key, fresh.id).Scan(&auditBefore, &queued); err != nil || queued != 1 {
					return fmt.Errorf("read the audit before stopping work: %d writes of the queued recovery %d, want one (%v)", queued, fresh.id, err)
				}
				if err := tx.QueryRow(ctx, `select count(*) from core_events where core = 'workflow' and subject = $1`,
					root.Key).Scan(&coreBefore); err != nil {
					return fmt.Errorf("read the workflow core before stopping work: %w", err)
				}
				tag, err := tx.Exec(ctx, `update issues set status = $2 where key = $1 and status = 'in_progress'`, root.Key, stop.status)
				if err != nil || tag.RowsAffected() != 1 {
					return fmt.Errorf("record the stop: %v, rows %d", err, tag.RowsAffected())
				}
				run, found, err := r.records.RunOfClaim(ctx, tx, root.Key, root.Generation, worker.Token)
				if err != nil || !found || run.Ref != active.Ref || run.Mark != record.RunOpen {
					return fmt.Errorf("the stopped fixture lost its precise open run: %+v (found %t, %v)", run, found, err)
				}
				mark, found, err := r.records.RecoveryMark(ctx, tx, worker.Token, record.RecoveryFailedWorker)
				if err != nil || !found || mark.Outcome != record.RecoveryQueued || mark.FailedLaunch != failed.Generation {
					return fmt.Errorf("the stopped fixture lost its queued recovery: %+v (found %t, %v)", mark, found, err)
				}
				// The daemon's lane holds this row; lease it to execute the real
				// handler synchronously and see any failed settlement.
				leased, found, err = r.records.ClaimRow(ctx, tx, fresh.id, r.dueNow().Add(time.Hour), time.Hour)
				if err != nil || !found {
					return fmt.Errorf("lease the queued recovery: found %t, %v", found, err)
				}
				return nil
			}); err != nil {
				t.Fatal(err)
			}
			var payload record.SuperviseRequest
			if err := json.Unmarshal(leased.Payload, &payload); err != nil || payload.Recovery == nil {
				t.Fatalf("the leased recovery payload = %s (%v)", leased.Payload, err)
			}
			err := out.recovery(r.ctx, leased, payload)
			if n := refusals.seen.Load(); n != 0 {
				t.Fatalf("the blocked guard submitted %d RecoveryRefused facts, want none", n)
			}
			if err != nil {
				t.Fatalf("the blocked guard did not settle its leased recovery: %v", err)
			}
			if n := r.count(`select count(*) from core_events where core = 'workflow' and subject = $1 and key = $2`,
				root.Key, fmt.Sprintf("worker-failed:%s:%d", worker.Token, failed.Generation)); n != 0 {
				t.Fatalf("the blocked guard recorded %d worker failure core decisions, want none", n)
			}
			if n := r.count(`select count(*) from core_events where core = 'workflow' and subject = $1`, root.Key); n != coreBefore {
				t.Fatalf("the blocked guard changed the issue's workflow core event count from %d to %d", coreBefore, n)
			}
			r.effects(root.Key).want(t, "the blocked guard", []string{"fresh_session"}, nil)
			var queued, added int
			if err := r.pool.QueryRow(r.ctx, `select
				count(*) filter (where id = $3 and kind = 'supervise' and payload->>'op' = 'fresh_session'),
				count(*) filter (where id > $2 and
					(kind in ('notice', 'controller_notice', 'issue_suspend', 'issue_release') or
					 (kind = 'supervise' and payload->>'op' in ('start', 'wake', 'suspend', 'idle_release', 'release', 'end_session'))))
				from outbox_written where issue = $1`, root.Key, auditBefore, leased.ID).Scan(&queued, &added); err != nil || queued != 1 {
				t.Fatalf("read the guard's audit: %d writes of recovery %d, want one (%v)", queued, leased.ID, err)
			}
			if added != 0 {
				t.Fatalf("the blocked guard wrote %d new notices, starts or stop effects after audit row %d, want none", added, auditBefore)
			}
			if n := r.count(`select count(*) from plan_tasks where issue = $1 and state = 'running'
				and coalesce(hold_reason, '') = ''`, root.Key); n != 1 {
				t.Fatalf("the blocked guard changed the running task to a held or stopped task: %d running tasks without a hold, want 1", n)
			}
			if n := r.count(`select count(*) from plan_tasks where issue = $1
				and (state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')`, root.Key); n != 0 {
				t.Fatalf("the blocked guard wrote %d held or stopped task rows, want none", n)
			}
			if got := r.recordOf(root.Key); got == nil || got.Status != stop.status || got.Hold != nil || got.Phase != phase.Implementing {
				t.Fatalf("the blocked guard changed the stopped issue's phase or hold: %+v", got)
			}
			if got := roleEntryRun(t, r.pool, root.Key, worker.Role); got.Ref != active.Ref || got.Mark != record.RunOpen {
				t.Fatalf("the blocked guard changed the exact open run %v: %+v", active.Ref, got)
			}
			mark := r.wantMark(worker.Token, "failed-worker", 1, "fresh_session", "spent")
			if !strings.Contains(mark.refusal, stop.reason) {
				t.Fatalf("the blocked guard spent the recovery for %q, want %q", mark.refusal, stop.reason)
			}
			if n := r.count(`select count(*) from recoveries where claim = $1 and recovery = 'failed-worker'
				and acting_launch = 0 and told_at is null`, string(worker.Token)); n != 1 {
				t.Fatalf("the blocked guard's spent mark recorded an act or a sent notice, want neither")
			}
			r.sameSessionAndLaunches(failed, launches, "the blocked guard")
			if n := r.count(`select count(*) from outbox where id = $1`, leased.ID); n != 0 {
				t.Fatalf("the blocked guard left its settled row %d in the outbox", leased.ID)
			}
		})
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
	var refusalFacts ownRecoveryRefusals
	r.o.outboxAttached = refusalFacts.attach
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
	if got := refusalFacts.seen.Load(); got != 1 {
		t.Fatalf("the live recovery refusal submitted %d RecoveryRefused facts, want one", got)
	}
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
	// The notice quotes a bounded version of the refusal. The listener's
	// wording can be beyond the cut; the persisted refusal still carries it.
	reason, namesRefusal := strings.CutPrefix(notice.reason, "fresh session refused: ")
	quoted, cut := strings.CutSuffix(reason, "… (cut)")
	var shown string
	if _, err := fmt.Sscanf(quoted, "%q", &shown); err != nil || !namesRefusal ||
		quoted != fmt.Sprintf("%q", shown) || !strings.Contains(shown, "which it does not hold") ||
		!strings.HasPrefix(mark.refusal, shown) || cut != (shown != mark.refusal) {
		t.Fatalf("notice reason %q does not report the recorded ownership refusal %q", notice.reason, mark.refusal)
	}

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
	child := r.root(r.issue(921), phase.Implementing)
	child.Tree, child.Parent = root.Key, &root.Key
	r.seed(root)
	c, active := seedOpenRecoveryChild(t, r, child)
	var refusalFacts ownRecoveryRefusals
	r.o.outboxAttached = refusalFacts.attach
	holdRecovery := r.o.holdOutbox
	r.o.holdOutbox = func(row record.OutboxRow) bool {
		if row.Issue == child.Key && row.Kind == record.OutboxKindSupervise {
			var p struct {
				Op              string
				RecoveryRestart bool
			}
			if json.Unmarshal(row.Payload, &p) == nil && p.Op == "start" && !p.RecoveryRestart {
				// Keep the owning core's ordinary retry from hiding whether the recovery acted.
				return true
			}
		}
		return holdRecovery(row)
	}
	r.boot()
	r.eventually("the boot's workflow and admission pass to commit", func() bool {
		return r.count(`select count(*) from processed_events where source = 'daemon' and event_id like 'boot:%'`) == 1
	})
	r.dialShim(pauseRigBootToken(c.Token))
	if got := r.recordOf(root.Key); got == nil || got.Status != "in_progress" || got.Lingers() {
		t.Fatalf("root after boot = %+v, want an open tree before the legacy linger appears", got)
	}
	if got := r.recordOf(child.Key); got == nil || got.Tree != root.Key || got.Phase != phase.Implementing || got.Status != "in_progress" {
		t.Fatalf("child after boot = %+v, want an open implementation in its tree", got)
	}
	if n := r.count(`select count(*) from slots where issue = $1`, child.Key); n != 1 {
		t.Fatalf("the live child has %d admission slots, want one before its worker fails", n)
	}
	launches := len(r.rt.launchesOf(c.Token))
	failed, row := failOpenRecoveryChild(t, r, c, active)
	// Booting with the linger would take the child's slot before its provider failure.
	// Leave the linger on the root while the executor handles the already queued recovery.
	until := r.clock.Now().Add(time.Hour)
	tag, err := r.pool.Exec(r.ctx, `update issues set linger_until = $2
		where key = $1 and tree = $1 and status = 'in_progress' and linger_until is null
		  and exists (select 1 from slots where issue = $3)`, root.Key, until, child.Key)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("set a legacy linger on %s while %s still holds its slot: wrote %d rows, error %v",
			root.Key, child.Key, tag.RowsAffected(), err)
	}
	if got := r.recordOf(root.Key); got == nil || !got.Lingers() || got.Status != "in_progress" {
		t.Fatalf("root before executing the recovery = %+v, want only a legacy linger", got)
	}
	r.makeRecoveryDue(row)
	r.awaitFinished(row)
	rows := r.effects(child.Key)
	rows.want(t, "the queued recovery after its root begins to linger", []string{"fresh_session"}, []string{"notice/worker-died"})
	if got := refusalFacts.seen.Load(); got != 1 {
		t.Fatalf("the lingering root caused %d RecoveryRefused facts, want one", got)
	}
	mark := r.wantMark(c.Token, "failed-worker", 1, "fresh_session", "spent")
	if !strings.Contains(mark.refusal, "lingers") {
		t.Fatalf("the recovery recorded %q, want the root's linger to explain the refusal", mark.refusal)
	}
	if !strings.Contains(rows.notices[0].reason, "fresh session refused") {
		t.Fatalf("refusal mark and notice = %+v, %+v; want one worker-died naming the refused step", mark, rows.notices[0])
	}
	key := fmt.Sprintf("worker-failed:%s:%d", c.Token, failed.Generation)
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' = 'end_step' and fx #>> '{Workflow,Step,Claim}' = $3
		and fx #>> '{Workflow,Step,Task}' = $4 and (fx #>> '{Workflow,Step,Entry}')::bigint = $5
		and fx #>> '{Workflow,Step,Result}' = 'failed'`,
		child.Key, key, string(c.Token), active.Ref.Task().String(), active.Entry.Entry); n != 1 {
		t.Fatalf("the owning workflow recorded %d failed ends of entry %d, want one", n, active.Entry.Entry)
	}
	if n := r.count(`select count(*) from core_events e cross join lateral jsonb_array_elements(e.effects) fx
		where e.core = 'workflow' and e.subject = $1 and e.key = $2
		and fx #>> '{Workflow,Kind}' in ('owe_task', 'owe_entry') and fx #>> '{Workflow,Owe,Claim}' = $3
		and fx #>> '{Workflow,Owe,Task}' = $4 and (fx #>> '{Workflow,Owe,Entry}')::bigint = $5
		and fx #>> '{Workflow,Owe,MovedBack}' = 'true'`,
		child.Key, key, string(c.Token), active.Ref.Task().String(), active.Entry.Entry+1); n != 1 {
		t.Fatalf("the owning workflow recorded %d retries of the failed step's next entry, want one", n)
	}
	if n := r.count(`select count(*) from outbox_written where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'recoveryRestart' = 'true'`, child.Key); n != 0 {
		t.Fatalf("the refused recovery wrote %d daemon fresh-start rows, want none", n)
	}
	if got := r.recordOf(child.Key); got == nil || got.Hold != nil || got.Phase == phase.Held {
		t.Fatalf("the refusal left a held child: %+v", got)
	}
	if n := r.count(`select count(*) from plan_tasks where issue = $1
		and (state in ('held', 'stopped') or coalesce(hold_reason, '') <> '')`, child.Key); n != 0 {
		t.Fatalf("the refusal wrote %d held or stopped child tasks, want none", n)
	}
	after := r.stored(c.Token)
	if after.Generation != failed.Generation || len(r.rt.launchesOf(c.Token)) != launches {
		t.Fatalf("the refusal launched a process: claim generation %d -> %d, %d launches (want %d)",
			failed.Generation, after.Generation, len(r.rt.launchesOf(c.Token)), launches)
	}
	oldFact := intake.ClaimFailedOf(failed, r.supervisor().deps.Limits)
	r.applyFact("supervise", "same-worker-failure-after-legacy-linger-refusal", oldFact)
	r.effects(child.Key).want(t, "after replaying the legacy linger refusal", []string{"fresh_session"}, []string{"notice/worker-died"})
	if got := r.recordOf(root.Key); got == nil || !got.Lingers() || got.Status != "in_progress" {
		t.Fatalf("the refusal changed the root's legacy linger: %+v", got)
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

func testOwnRecoveryOnStoppedWork(t *testing.T) {
	t.Parallel()
	for _, arm := range []record.ArchitectStallArm{record.ArchitectTookNothing, record.ArchitectClaimUnreachable} {
		t.Run(arm.Words(), func(t *testing.T) {
			t.Parallel()
			r := newOwnRecoveryRig(t)
			root := r.root(r.issue(924), phase.Admitted)
			// Keep owed passes out of the window between reading a live arm and
			// recording the stop. This case supplies its own entry sweeps.
			r.o.owedRest = time.Hour
			c := seedOwnRecoveryArchitect(t, r, root, arm == record.ArchitectTookNothing)
			r.boot()
			r.dialShim(pauseRigBootToken(c.Token))
			// Health does not mean boot's admission pass has committed. Let it
			// and the first rank pass finish while this claim is not yet stalled.
			r.eventually("the boot and first rank admission passes to commit", func() bool {
				return r.count(`select count(distinct source) from processed_events
					where (source = 'daemon' and event_id like $1) or (source = 'delivery-rank' and event_id like $2)`,
					"boot:"+root.Project+":%", "delivery-rank:"+root.Project+":%") == 2
			})
			if arm == record.ArchitectClaimUnreachable {
				r.providerError(c.Token, c.Generation, 1, 400)
				r.awaitState(c.Token, supervise.StateFailed, "the architect cannot be reached")
				wantOwnRecoveryNoArchitectStart(t, r, root.Key)
			} else {
				r.clock.advance(ownRecoveryStallBound + time.Minute)
			}
			r.arm(root.Key, arm, "the same claim before its issue stops")
			r.effects(root.Key).want(t, "before recording the stop", nil, nil)
			r.noRecoveryMarks(c.Token, "before recording the stop")
			r.recordedBacklog(root.Key)
			// Converge the entry without also releasing the slot. When the stop
			// lifts, the same sweep can see the same architect and entry.
			r.applyFact("test", "stopped-architect-entry-sweep", intake.EntrySweep{})
			r.effects(root.Key).want(t, "stopped architect", nil, nil)
			r.noRecoveryMarks(c.Token, "stopped architect")

			r.board.show(root.Key, root.DispatchStatus)
			tag, err := r.pool.Exec(r.ctx, `update issues set status = $2 where key = $1 and status = 'backlog'`, root.Key, root.Status)
			if err != nil || tag.RowsAffected() != 1 {
				t.Fatalf("lift the backlog stop for %s: %v, rows %d", root.Key, err, tag.RowsAffected())
			}
			r.arm(root.Key, arm, "the same claim after its issue resumes")
			r.applyFact("test", "resumed-architect-entry-sweep", intake.EntrySweep{})
			op := "fresh_session"
			if arm == record.ArchitectTookNothing {
				op = "compact"
			}
			r.effects(root.Key).wantStep(t, "resumed architect", op, string(arm), 1)
		})
	}
	t.Run("provider errors", func(t *testing.T) {
		t.Parallel()
		testOwnRecoveryStoppedProviderErrors(t, true)
	})
	t.Run("provider errors without a controller", func(t *testing.T) {
		t.Parallel()
		testOwnRecoveryStoppedProviderErrors(t, false)
	})
}

func testOwnRecoveryStoppedProviderErrors(t *testing.T, controller bool) {
	t.Helper()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(925), phase.Implementing)
	c := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
	trace := &ownRecoveryDecisions{token: c.Token, readClaim: true}
	r.o.storeTracer = trace
	r.seed(root, c)
	r.boot()
	r.dialShim(pauseRigBootToken(c.Token))
	if controller {
		registerProjectController(t, r.pool, r.cfg.Project)
	}
	r.reportStoppedProviderOutage(c, controller, trace)
	if controller {
		r.wantProviderReceipt(c.Token)
		for seq := uint64(7); seq <= 9; seq++ {
			before := trace.finished()
			r.providerError(c.Token, c.Generation, seq, 529)
			r.awaitProviderDecisions(trace, before+1)
			r.effects(c.Issue).want(t, fmt.Sprintf("stopped provider error at turn %d", seq), nil,
				[]string{"notice/provider-errors", "controller_notice/provider-errors"})
			r.makeDue(record.OutboxKindNotice, c.Issue)
			r.makeDue(record.OutboxKindControllerNotice, c.Issue)
		}
		r.clock.advance(time.Millisecond)
		r.handle(c.Token, supervise.RequestTurnOutcome{Claim: c.Token, Generation: c.Generation, Sequence: 10, Unprompted: true})
		if got := r.stored(c.Token).ProviderErrorRun; got != 0 {
			t.Fatalf("clean turn left the stopped claim with %d provider errors; want 0", got)
		}
		for seq := uint64(11); seq <= 16; seq++ {
			before := trace.finished()
			r.providerError(c.Token, c.Generation, seq, 529)
			r.awaitProviderDecisions(trace, before+1)
			got := r.effects(c.Issue)
			architect := 0
			for _, n := range got.notices {
				if n.kind == "notice" && n.op == "provider-errors" {
					architect++
				}
			}
			want := 1
			if seq == 16 {
				want = 2
			}
			if architect != want || len(got.steps) != 0 {
				t.Fatalf("stopped provider turn %d: %d architect notices and %d recovery steps; want %d notices and no steps", seq, architect, len(got.steps), want)
			}
		}
	} else {
		r.noRecoveryMarks(c.Token, "a provider outage on stopped work without a controller")
	}
}

func (r *ownRecoveryRig) reportStoppedProviderOutage(c supervise.Claim, controller bool, trace *ownRecoveryDecisions) {
	r.t.Helper()
	// Keep the shim connected so the provider's report reaches the producer
	// after it reads the stop, without running the separate pod-stop effects.
	r.recordedBacklog(c.Issue)
	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(c.Token, c.Generation, seq, 529)
	}
	var notices []string
	if controller {
		r.awaitEffect(c.Issue, "compact", "provider-errors")
		notices = []string{"notice/provider-errors", "controller_notice/provider-errors"}
	} else {
		r.awaitProviderNoticeDecisions(trace, 1)
	}
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	var got int
	if err := tx.QueryRow(r.ctx, `select provider_error_run from claims where token = $1`, string(c.Token)).Scan(&got); err != nil || got != 6 {
		r.t.Fatalf("stopped claim's provider-error run = %d, %v; want 6", got, err)
	}
	readOwnRecoveryEffects(r.t, r.ctx, tx, c.Issue).want(r.t, "a provider outage on stopped work", nil, notices)
}

func (r *ownRecoveryRig) wantProviderReceipt(token claim.Token) time.Time {
	r.t.Helper()
	var told *time.Time
	var rows, outcomes int
	if err := r.pool.QueryRow(r.ctx, `select count(*), count(*) filter (where outcome is not null),
		max(told_at) filter (where recovery = 'provider-errors' and step is null and op is null and outcome is null and queued_at is null)
		from recoveries where claim = $1`, string(token)).Scan(&rows, &outcomes, &told); err != nil {
		r.t.Fatalf("read the stopped claim's provider receipt: %v", err)
	}
	if rows != 1 || outcomes != 0 || told == nil {
		r.t.Fatalf("stopped provider receipt: rows = %d, outcome-bearing rows = %d, has told_at = %t; want one told-at receipt and no recovery outcome",
			rows, outcomes, told != nil)
	}
	return *told
}

func testOwnRecoveryStoppedClaimTold(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	a := r.running(r.issue(936), claim.RoleImplementer, supervise.StateIdle)
	b := r.running(r.issue(937), claim.RoleImplementer, supervise.StateIdle)
	r.seed(r.root(a.Issue, phase.Implementing), a)
	r.seed(r.root(b.Issue, phase.Implementing), b)
	r.boot()
	r.dialShim(pauseRigBootToken(a.Token))
	bShim := r.dialShim(pauseRigBootToken(b.Token))
	registerProjectController(t, r.pool, r.cfg.Project)
	r.reportStoppedProviderOutage(a, true, nil)

	bLaunches := len(r.rt.launchesOf(b.Token))
	bFresh, bStep := r.runProviderRecovery(b, bShim)
	stillFailing := r.stored(a.Token)
	if got := r.recordOf(a.Issue); got == nil || got.Status != "backlog" ||
		stillFailing.Project != bFresh.Project || stillFailing.ProviderErrorRun < 6 {
		t.Fatalf("claim A is not a stopped claim in the same outage: issue %+v, project %q, provider-error run %d",
			got, stillFailing.Project, stillFailing.ProviderErrorRun)
	}
	r.renewProviderOutage(bFresh, bStep)
	// Read B first: dropping A's receipt must expose B's extra controller row,
	// not merely fail a check that A's receipt is present.
	r.effects(b.Issue).want(t, "claim B after the stopped claim's notice", []string{"compact", "fresh_session"}, []string{"notice/provider-errors"})
	r.sameSessionAndLaunches(bFresh, bLaunches+1, "claim B after the stopped claim's notice")
	r.wantMark(b.Token, "provider-errors", 2, "fresh_session", "spent")
	r.wantProviderReceipt(a.Token)
	if n := r.count(`select count(*) from recoveries where claim = $1 and recovery = 'provider-errors' and told_at is not null`,
		string(b.Token)); n != 0 {
		t.Fatal("claim B recorded a controller notice that it did not queue")
	}
}

func testOwnRecoveryAfterLiftingStop(t *testing.T) {
	t.Parallel()
	r := newOwnRecoveryRig(t)
	root := r.root(r.issue(938), phase.Implementing)
	c := r.running(root.Key, claim.RoleImplementer, supervise.StateIdle)
	r.seed(root, c)
	r.boot()
	sh := r.dialShim(pauseRigBootToken(c.Token))
	registerProjectController(t, r.pool, r.cfg.Project)
	r.reportStoppedProviderOutage(c, true, nil)
	told := r.wantProviderReceipt(c.Token)

	r.board.show(c.Issue, "in_progress")
	tag, err := r.pool.Exec(r.ctx, `update issues set status = 'in_progress' where key = $1 and status = 'backlog'`, c.Issue)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("lift backlog for %s: %v, rows %d", c.Issue, err, tag.RowsAffected())
	}
	r.providerError(c.Token, c.Generation, 7, 529)
	if got := r.stored(c.Token).ProviderErrorRun; got != 7 {
		t.Fatalf("first error after lifting the stop: provider-error run = %d, want 7", got)
	}
	r.eventually("the first provider-error compaction after lifting the stop", func() bool {
		return len(r.effects(c.Issue).steps) != 0
	})
	rows := r.effects(c.Issue)
	rows.want(t, "after lifting the stop", []string{"compact"}, []string{"notice/provider-errors", "controller_notice/provider-errors"})
	step := rows.steps[0]
	step.wantRef(t, "after lifting the stop", "provider-errors", 1)
	wantTold := func(outcome string) {
		t.Helper()
		var got time.Time
		if err := r.pool.QueryRow(r.ctx, `select told_at from recoveries
			where claim = $1 and recovery = 'provider-errors' and step = 1 and op = 'compact' and outcome = $2`,
			string(c.Token), outcome).Scan(&got); err != nil || !got.Equal(told) {
			t.Fatalf("compaction %s: told_at = %v (%v), want the original receipt %v", outcome, got, err, told)
		}
	}
	wantTold("queued")
	launches := len(r.rt.launchesOf(c.Token))
	r.answerCompaction(sh, step, true)
	r.wantMark(c.Token, "provider-errors", 1, "compact", "ran")
	wantTold("ran")
	r.sameSessionAndLaunches(c, launches, "the compaction after lifting the stop")
}

func (r *ownRecoveryRig) recordedBacklog(issue string) {
	r.t.Helper()
	r.board.show(issue, "backlog")
	tag, err := r.pool.Exec(r.ctx, `update issues set status = 'backlog' where key = $1 and status = 'in_progress'`, issue)
	if err != nil || tag.RowsAffected() != 1 {
		r.t.Fatalf("record backlog for %s: %v, rows %d", issue, err, tag.RowsAffected())
	}
}

func (r *ownRecoveryRig) noRecoveryMarks(token claim.Token, where string) {
	r.t.Helper()
	if n := r.count(`select count(*) from recoveries where claim = $1`, string(token)); n != 0 {
		r.t.Fatalf("%s: recovery marks = %d, want none", where, n)
	}
}

func (r *ownRecoveryRig) runProviderRecovery(c supervise.Claim, sh *shim) (supervise.Claim, ownRecoveryRow) {
	r.t.Helper()
	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(c.Token, c.Generation, seq, 529)
	}
	r.awaitEffect(c.Issue, "compact", "provider-errors")
	compact := r.effects(c.Issue).wantStep(r.t, "the sixth provider error", "compact", "provider-errors", 1)
	r.answerCompaction(sh, compact, true)
	mark := r.wantMark(c.Token, "provider-errors", 1, "compact", "ran")
	r.clock.advanceTo(mark.ended.Add(time.Second))
	r.providerError(c.Token, c.Generation, 7, 529)
	r.awaitEffectAfter(c.Issue, "fresh_session", "provider-errors", compact.id)
	rows := r.effects(c.Issue)
	rows.want(r.t, "the seventh provider error", []string{"compact", "fresh_session"}, nil)
	fresh := rows.steps[1]
	fresh.wantRef(r.t, "the seventh provider error", "provider-errors", 2)
	replacement := r.fresh(c, fresh, len(r.rt.launchesOf(c.Token)), sh)
	mark = r.wantMark(c.Token, "provider-errors", 2, "fresh_session", "ran")
	r.clock.advanceTo(mark.ended.Add(time.Second))
	return replacement, fresh
}

func (r *ownRecoveryRig) renewProviderOutage(c supervise.Claim, fresh ownRecoveryRow) {
	r.t.Helper()
	for seq := uint64(1); seq <= 6; seq++ {
		r.providerError(c.Token, c.Generation, seq, 529)
	}
	// The architect's row is written even when the controller row is deduplicated.
	r.awaitEffectAfter(c.Issue, "fresh_session", "provider-errors", fresh.id)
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
	if err := r.pool.QueryRow(r.ctx, `select r.acting_launch, r.told_at is not null, c.clean_turn_at is not null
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

	bLaunches := len(r.rt.launchesOf(b.Token))
	replacement, fresh := r.runProviderRecovery(b, sh)

	if got := r.stored(a.Token); got.Project != replacement.Project || got.ProviderErrorRun < 6 {
		t.Fatalf("claim A no longer shares claim B's outage: project %q, persisted error run %d; want the same project and at least 6 errors",
			got.Project, got.ProviderErrorRun)
	}
	r.renewProviderOutage(replacement, fresh)
	r.sameSessionAndLaunches(replacement, bLaunches+1, "claim B's outage after its fresh session")
	r.effects(bIssue.Key).want(t, "claim B's renewed outage after claim A's backlog stop",
		[]string{"compact", "fresh_session"}, []string{"notice/provider-errors", "controller_notice/provider-errors"})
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

// Pass the old worker's shim if the fixture connected it. The fake runtime
// can stop a process, but it does not own the fixture's socket.
func (r *ownRecoveryRig) fresh(old supervise.Claim, row ownRecoveryRow, launches int, shims ...*shim) supervise.Claim {
	r.t.Helper()
	var stopEntered <-chan struct{}
	var releaseStop func()
	if len(shims) != 0 {
		current := r.stored(old.Token)
		// A failed worker has already stopped. A row released earlier may
		// have launched its replacement. Neither will stop the old worker now.
		if current.Generation == old.Generation && current.Locator != nil {
			if !r.built.connected(old.Token) {
				r.t.Fatalf("fresh_session: %s has no live stream before stopping its old process", old.Token)
			}
			stopEntered, releaseStop = r.rt.gateStop(r.t, old.Token)
		}
	}
	r.makeRecoveryDue(row)
	if len(shims) != 0 {
		if stopEntered != nil {
			testwait.Receive(r.t, "fresh recovery to stop the old worker", stopEntered)
		}
		if err := shims[0].conn.Close(); err != nil {
			r.t.Fatalf("close the old worker's stream for %s: %v", old.Token, err)
		}
		r.eventually("the listener to remove the old worker's stream for "+string(old.Token), func() bool {
			return !r.built.connected(old.Token)
		})
		if releaseStop != nil {
			releaseStop()
		}
	}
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

func waitingRecoveryNotices(controller bool) []string {
	if controller {
		return []string{"controller_notice/architect-stalled"}
	}
	return nil
}

func (r *ownRecoveryRig) waitingPass(root record.Issue, token claim.Token, label string, controller bool, steps []string, outcome string) {
	r.t.Helper()
	tx, err := r.pool.BeginTx(r.ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		r.t.Fatal(err)
	}
	defer tx.Rollback(r.ctx)
	session, err := r.records.ControllerSession(r.ctx, tx, root.Project)
	if err != nil || (session != "") != controller {
		r.t.Fatalf("%s: controller registration = %q, %v; want registered=%t", label, session, err, controller)
	}
	rows := readOwnRecoveryEffects(r.t, r.ctx, tx, root.Key)
	rows.want(r.t, label, steps, waitingRecoveryNotices(controller))
	if controller {
		wantRecoveryReason(r.t, rows.notices[0].reason, "waits on a person")
	}
	var recoveryMarks, noticeMarks int
	if err := tx.QueryRow(r.ctx, `select
		(select count(*) from recoveries where claim = $1),
		(select count(*) from architect_stalled_notices where issue = $2 and generation = $3)`,
		string(token), root.Key, root.TreeRun()).Scan(&recoveryMarks, &noticeMarks); err != nil {
		r.t.Fatalf("%s: read the waiting architect's marks: %v", label, err)
	}
	if !controller && noticeMarks != 0 {
		r.t.Fatalf("%s: wait notice marks = %d without a controller, want 0", label, noticeMarks)
	}
	want := 0
	if outcome != "" {
		want = 1
	}
	if recoveryMarks != want {
		r.t.Fatalf("%s: waiting recovery marks = %d, want %d", label, recoveryMarks, want)
	}
	if outcome == "" {
		return
	}
	mark, found, err := r.records.RecoveryMark(r.ctx, tx, token, record.RecoveryClaimUnreachable)
	if err != nil || !found || mark.Step != 1 || mark.Op != "fresh_session" || string(mark.Outcome) != outcome {
		r.t.Fatalf("%s: waiting recovery mark = %+v (found %t, %v), want step 1 fresh_session still %s", label, mark, found, err, outcome)
	}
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
	token     claim.Token
	readClaim bool
	mu        sync.Mutex
	read      map[*pgx.Conn]bool // true when the transaction read the outage or spent the mark
	done      int
	notices   int
}

type ownRecoveryCommit struct{}

func (d *ownRecoveryDecisions) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	d.mu.Lock()
	defer d.mu.Unlock()
	if conn.PgConn().TxStatus() == 'I' {
		delete(d.read, conn)
	}
	sql := strings.ToLower(data.SQL)
	providerMark := len(data.Args) >= 2 && fmt.Sprint(data.Args[0]) == string(d.token) && fmt.Sprint(data.Args[1]) == "provider-errors"
	readsMark := providerMark && strings.Contains(sql, "from recoveries")
	writesSpend := providerMark && strings.Contains(sql, "update recoveries set outcome = 'spent'")
	readsOutage := strings.Contains(sql, "join recoveries r") && len(data.Args) >= 2 && fmt.Sprint(data.Args[1]) == string(d.token)
	readsClaim := d.readClaim && strings.Contains(sql, "where c.token = $1 and c.project = $2") &&
		len(data.Args) >= 2 && fmt.Sprint(data.Args[0]) == string(d.token)
	if readsMark || readsOutage || readsClaim || writesSpend {
		if d.read == nil {
			d.read = make(map[*pgx.Conn]bool)
		}
		d.read[conn] = d.read[conn] || readsOutage || writesSpend
	}
	if notice, read := d.read[conn]; read && strings.EqualFold(data.SQL, "commit") {
		return context.WithValue(ctx, ownRecoveryCommit{}, notice)
	}
	return ctx
}

func (d *ownRecoveryDecisions) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if notice, read := ctx.Value(ownRecoveryCommit{}).(bool); read && data.Err == nil {
		d.mu.Lock()
		delete(d.read, conn)
		d.done++
		if notice {
			d.notices++
		}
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

func (d *ownRecoveryDecisions) finishedNoticeDecisions() int {
	d.mu.Lock()
	defer d.mu.Unlock()
	return d.notices
}

// A mark or claim read also happens below the threshold. Wait for the outage
// decision or a spend; a bad writer can spend without first reading the outage.
func (r *ownRecoveryRig) awaitProviderNoticeDecisions(trace *ownRecoveryDecisions, want int) {
	r.t.Helper()
	r.eventually("the provider-error notice decisions to commit", func() bool {
		return trace.finishedNoticeDecisions() >= want
	})
}
