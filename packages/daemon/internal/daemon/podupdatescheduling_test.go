package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestPodUpdateActiveReplacementKeepsItsRecordAndAsksLateClaim(t *testing.T) {
	t.Parallel()
	var opens atomic.Int32
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{beforeDecision: func(_ claim.Token, event supervise.Event) {
		if _, opening := event.(supervise.PodUpdateOpen); opening {
			opens.Add(1)
		}
	}}, readyWorker(claim.RoleImplementer), queuedRole(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.signal(claim.RoleImplementer, "a1b2c3d")
	rig.settleAll()
	before := opens.Load()

	entered, release, finished := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var once sync.Once
	letGo := func() { once.Do(func() { close(release) }) }
	rig.rt.HoldReplacePod(func() { close(entered); <-release })
	claims := rig.snapshot()
	go func() {
		defer close(finished)
		rig.s.walkNow(rig.worker(), claims)
	}()
	t.Cleanup(func() { letGo(); <-finished })
	testwait.Receive(t, "the replacement call before its runtime turn", entered)
	standing, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(standing) != 1 {
		t.Fatalf("active records = %+v, error %v, want one before the runtime turn", standing, err)
	}

	rig.wakesInto(claim.RoleTester, podUpdatePod)
	for range 2 {
		if operations := rig.s.walkPodUpdates(rig.ctx, rig.snapshot(), true); len(operations) != 0 {
			t.Fatalf("an active issue was redecided: %+v", operations)
		}
	}
	rig.settleAll()
	if got := opens.Load(); got != before {
		t.Fatalf("active issue received %d more PodUpdateOpen posts, want none", got-before)
	}
	after, err := rig.st.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil || len(after) != 1 || after[0].Operation != standing[0].Operation {
		t.Fatalf("recovery changed active record: before %+v, after %+v, error %v", standing, after, err)
	}
	rig.runLane()
	if c := rig.claimOf(claim.RoleTester); c.UpdateTaskedAt == nil || c.UpdateRound != podUpdateRound {
		t.Fatalf("late ready claim was not asked during active replacement: %+v", c)
	}
	if n := rig.askedOf(claim.RoleTester); n != 1 {
		t.Fatalf("late claim asks = %d, want exactly one", n)
	}
	letGo()
	<-finished
	if len(rig.notDue()) != 1 || len(rig.replacements()) != 0 {
		t.Fatal("the runtime's fresh last word must refuse the early replacement for the late unanswered claim")
	}
	if n := rig.s.podOperationCount(); n != 0 {
		t.Fatalf("completed call kept active registration: %d operations", n)
	}
}

func TestPodUpdateAskSettleDoesNotOpenOrReopenRounds(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("ask-only pass opened a round: %+v", c)
	}
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	claims := rig.snapshot()
	for range 2 {
		rig.s.settlePodUpdateAsks(rig.ctx, claims)
	}
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
		t.Fatalf("settle asks = %d, want exactly one committed row", len(rows))
	}
	release := rig.holdInDecision(claim.RoleImplementer)
	rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	if rows := rig.rows(record.OutboxKindUpdateAsk); len(rows) != 1 {
		t.Fatalf("pending end was asked again: %d rows", len(rows))
	}
	release()
	rig.awaitClaim(claim.RoleImplementer, "the pending end to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	rig.s.settlePodUpdateAsks(rig.ctx, claims)
	rig.settleAll()
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateRound != "" {
		t.Fatalf("ask-only pass reopened an ended round: %+v", c)
	}
}

func (r *podUpdateRig) askRowsOf(role claim.Role, round string) []record.OutboxRow {
	r.t.Helper()
	var of []record.OutboxRow
	for _, row := range r.rows(record.OutboxKindUpdateAsk) {
		var ask record.UpdateAsk
		if err := json.Unmarshal(row.Payload, &ask); err != nil {
			r.t.Fatalf("decode update ask %d: %v", row.ID, err)
		}
		if ask.Role == role && ask.Round == round {
			of = append(of, row)
		}
	}
	return of
}

func (r *podUpdateRig) wantAskedOnce(role claim.Role, round string) {
	r.t.Helper()
	if n := r.deliveredTo(role); n != 1 {
		r.t.Fatalf("the %s's topic was delivered %d asks, want one", role, n)
	}
	if c := r.claimOf(role); c.UpdateRound != round || c.UpdateTaskedAt == nil {
		r.t.Fatalf("the %s records round %q, asked at %v, want round %s marked asked", role, c.UpdateRound, c.UpdateTaskedAt, round)
	}
}

func (r *podUpdateRig) walkHeld(hold func(during func()), what string) (free func(), finished <-chan struct{}) {
	r.t.Helper()
	entered, release, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	var enter, letGo sync.Once
	free = func() { letGo.Do(func() { close(release) }) }
	hold(func() {
		enter.Do(func() { close(entered) })
		<-release
	})
	claims := r.snapshot()
	go func() {
		defer close(done)
		r.s.walkAndStart(r.ctx, claims, make(chan struct{}, 1), func(op func()) { op() }, true)
	}()
	r.t.Cleanup(func() { free(); <-done })
	testwait.Receive(r.t, what, entered)
	return free, done
}

func TestPodUpdateARoleStartedInTheRoundsPodIsAskedWithinTwoMinutes(t *testing.T) {
	t.Parallel()
	implementer, tester, reviewer := claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer
	for _, tc := range []struct {
		name string
		more []podUpdateRole
		hold func(*podUpdateRig)
	}{
		{name: "while the issue's replacement runs", hold: func(r *podUpdateRig) {
			r.signal(implementer, "a1b2c3d")
			r.settleAll()
			r.walkHeld(r.rt.HoldReplacePod, "the replacement call before its runtime turn")
		}},
		{name: "with no operation of the issue running"},
		{name: "while the drift read fails", hold: func(r *podUpdateRig) {
			r.rt.FailPodDrift(errors.New("the api server did not answer"))
		}},
		{name: "while the issue's claims run in two pods", more: []podUpdateRole{readyWorker(reviewer)}, hold: func(r *podUpdateRig) {
			r.displacedInto(reviewer, podUpdateReplacementPod)
			r.settleAll()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, append([]podUpdateRole{readyWorker(implementer), {role: tester, state: supervise.StateQueued}}, tc.more...)...)
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitAsked(implementer, podUpdateRound)
			rig.settleAll()
			if tc.hold != nil {
				tc.hold(rig)
			}
			rig.clockAt(podUpdateBound.Add(-2 * time.Minute))
			rig.startInPod(tester, podUpdatePod)
			ready := rig.clock.Now()
			walk := func() {
				rig.s.walkAndStart(rig.ctx, rig.snapshot(), make(chan struct{}, 1), func(op func()) { op() }, true)
				rig.settleAll()
			}
			askPass := func() {
				rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
				rig.settleAll()
			}
			rig.clock.advance(orphanSweepInterval / 2)
			walk()
			if c := rig.claimOf(tester); c.UpdateRound != podUpdateRound {
				t.Fatalf("the first walk after the tester's ready left it in round %q, want it joined to %s", c.UpdateRound, podUpdateRound)
			}
			for pass := 1; len(rig.askRowsOf(tester, podUpdateRound)) == 0 && rig.clock.Now().Before(ready.Add(2*time.Minute)); pass++ {
				rig.clock.advance(orphanSweepInterval / 2)
				if pass%2 == 0 {
					walk()
				} else {
					askPass()
				}
			}
			if n, asked := len(rig.askRowsOf(tester, podUpdateRound)), rig.clock.Now().Sub(ready); n != 1 || asked > 2*time.Minute-20*time.Second {
				t.Fatalf("the passes from the tester's ready wrote %d asks of it by %s, want one within two minutes less 20 s for the passes' own time", n, asked)
			}
			for range 2 {
				askPass()
			}
			rows := rig.askRowsOf(tester, podUpdateRound)
			if len(rows) != 1 {
				t.Fatalf("later passes left %d asks of the tester, want the one", len(rows))
			}
			rig.runAsk(rows[0])
			rig.wantAskedOnce(tester, podUpdateRound)
		})
	}
}

func TestPodUpdateAJoinNeverReopensAnEndedRound(t *testing.T) {
	t.Parallel()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	started := func(t *testing.T) *podUpdateRig {
		rig := newPodUpdateRig(t, readyWorker(implementer), podUpdateRole{role: tester, state: supervise.StateQueued})
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitAsked(implementer, podUpdateRound)
		rig.settleAll()
		rig.startInPod(tester, podUpdatePod)
		return rig
	}
	t.Run("an end between the ask pass's read and its join", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		stored := rig.snapshot()
		read := rig.s.noticeGroup(stored)
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		rig.s.postRoundOpen(podUpdateIssue, joiningClaims(stored, read, podUpdateRound), supervise.PodUpdateOpen{Round: podUpdateRound, Reasons: podUpdateDrift})
		rig.awaitClaim(implementer, "the end to land", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		rig.settleAll()
		if c := rig.claimOf(tester); c.UpdateRound != "" {
			t.Fatalf("a join after the round's end put the tester in round %q", c.UpdateRound)
		}
	})
	t.Run("an end after the join", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.awaitRound(tester, podUpdateRound)
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		rig.awaitClaim(tester, "the end to reach the claim that joined", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})
	t.Run("an end between a join's post and its machine taking the open", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		release := rig.holdInDecision(tester)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		release()
		rig.settleAll()
		if c := rig.claimOf(tester); c.UpdateRound != "" {
			t.Fatalf("the tester took its join's open after the round's end and stayed in round %q", c.UpdateRound)
		}
	})
	t.Run("an end after a walk that read no member while the join's open waited", func(t *testing.T) {
		t.Parallel()
		rig := started(t)
		release := rig.holdInDecision(tester)
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		rig.s.supervisor.post(rig.tokens[implementer], supervise.PodUpdateEnded{Claim: rig.tokens[implementer], Round: podUpdateRound})
		rig.awaitClaim(implementer, "the implementer to leave the round", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		active := rig.s.beginPodOperations([]podOperation{{issue: podUpdateIssue, replace: &podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod}}}, nil)
		if len(active) != 1 {
			t.Fatalf("registered operations %+v, want the issue's one", active)
		}
		rig.s.walkPodUpdates(rig.ctx, rig.snapshot(), true)
		release()
		rig.awaitRound(tester, podUpdateRound)
		rig.s.endPodOperation(podUpdateIssue, false)
		rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
		rig.awaitClaim(tester, "the end to reach the claim whose open landed after the walk", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	})
}

func lockedClaimRow() error {
	return &pgconn.PgError{Code: "55P03", Message: "could not obtain lock on row in relation \"claims\""}
}

func unsavedLateJoin(t *testing.T) (*podUpdateRig, *seamStore) {
	t.Helper()
	implementer, tester := claim.RoleImplementer, claim.RoleTester
	wrapped := &seamStore{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		wrapped.Store = st
		return wrapped
	}}, readyWorker(implementer), podUpdateRole{role: tester, state: supervise.StateQueued})
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(implementer, podUpdateRound)
	rig.startInPod(tester, podUpdatePod)
	rig.settleAll()
	wrapped.set(func(s *seamStore) { s.token, s.putErr = rig.tokens[tester], lockedClaimRow() })
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	rig.awaitRound(tester, podUpdateRound)
	rig.settleAll()
	if round := rig.storedRound(tester); round != "" {
		t.Fatalf("the store took the join to round %q, want its write refused", round)
	}
	return rig, wrapped
}

func TestPodUpdateAskWaitsForTheStoredJoin(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	for name, resume := range map[string]func(*podUpdateRig, *seamStore) *podUpdateRig{
		"the store takes the join at last": func(rig *podUpdateRig, store *seamStore) *podUpdateRig {
			store.set(func(s *seamStore) { s.putErr = nil })
			return rig
		},
		"the daemon restarts over the unsaved join": func(rig *podUpdateRig, _ *seamStore) *podUpdateRig {
			return rig.restart()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig, wrapped := unsavedLateJoin(t)
			rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
			rig.tick()
			rig.settleAll()
			if n := rig.askedOf(tester); n != 0 {
				t.Errorf("%d asks are queued for a tester whose stored claim is in no round, want none", n)
			}

			next := resume(rig, wrapped)
			next.s.settlePodUpdateAsks(next.ctx, next.snapshot())
			testwait.Eventually(t, "the store to hold the tester's join", func() bool { return next.storedRound(tester) == podUpdateRound })
			next.settleAll()
			next.s.settlePodUpdateAsks(next.ctx, next.snapshot())
			next.runLane()
			if c := next.claimOf(tester); c.UpdateTaskedAt == nil || next.deliveredTo(tester) != 1 {
				t.Fatalf("the tester's ask is marked at %v after %d deliveries, want its one delivery marked", c.UpdateTaskedAt, next.deliveredTo(tester))
			}
			next.signal(tester, "a1b2c3d")
			if c := next.claimOf(tester); c.UpdateSignalledAt == nil {
				t.Fatal("the tester's answer is not recorded")
			}
			next.s.settlePodUpdateAsks(next.ctx, next.snapshot())
			next.tick()
			next.runLane()
			if asked, delivered := next.askedOf(tester), next.deliveredTo(tester); asked != 1 || delivered != 1 {
				t.Errorf("the tester was asked %d times and reached %d times, want one ask in all", asked, delivered)
			}
		})
	}
}

func TestAQueuedUpdateAskWaitsForTheStoredJoin(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	rig, wrapped := unsavedLateJoin(t)
	if _, err := rig.s.plan.enqueue(rig.ctx, podUpdateIssue, record.UpdateAsk{Role: tester, Round: podUpdateRound, Pod: podUpdatePod, Text: "push your work"}); err != nil {
		t.Fatalf("queue the tester's ask: %v", err)
	}
	row := rig.awaitAskQueued(tester, podUpdateRound)
	if err := rig.lane.execute(rig.ctx, row); !errors.Is(err, wait.ErrWaiting) || rig.deliveredTo(tester) != 0 {
		t.Fatalf("the ask over an unsaved join ran as %v and reached the tester %d times, want a wait and no publish", err, rig.deliveredTo(tester))
	}
	wrapped.set(func(s *seamStore) { s.putErr = nil })
	if err := rig.lane.execute(rig.ctx, row); err != nil || rig.deliveredTo(tester) != 1 || rig.storedRound(tester) != podUpdateRound {
		t.Fatalf("the ask once the store answers ran as %v, reached the tester %d times and left its stored round %q; want one publish after the join is stored",
			err, rig.deliveredTo(tester), rig.storedRound(tester))
	}
}

func TestPodUpdateRepostAsksNoFirstMemberBeforeItsStoredJoin(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	wrapped := &seamStore{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		wrapped.Store = st
		return wrapped
	}}, readyWorker(worker))
	rig.settleAll()
	wrapped.set(func(s *seamStore) { s.token, s.putErr = rig.tokens[worker], lockedClaimRow() })
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(worker, podUpdateRound)
	rig.settleAll()
	rig.tick()
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	rig.settleAll()
	if round := rig.storedRound(worker); round != "" {
		t.Fatalf("the store took the join to round %q, want its write refused", round)
	}
	if n := rig.askedOf(worker); n != 0 {
		t.Fatalf("%d asks are queued while no stored claim is in the round, want none", n)
	}

	wrapped.set(func(s *seamStore) { s.putErr = nil })
	rig.tick()
	testwait.Eventually(t, "the store to hold the first member's join", func() bool { return rig.storedRound(worker) == podUpdateRound })
	rig.tick()
	rig.runLane()
	rig.signal(worker, "a1b2c3d")
	if asked, delivered := rig.askedOf(worker), rig.deliveredTo(worker); asked != 1 || delivered != 1 {
		t.Errorf("the worker was asked %d times and reached %d times, want one ask in all", asked, delivered)
	}
}

func TestAnUpdateAskWhoseMarkAndRoundsEndAreUnsavedKeepsItsRow(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	for name, resume := range map[string]func(*podUpdateRig, *seamStore) *podUpdateRig{
		"the store takes the end at last": func(rig *podUpdateRig, store *seamStore) *podUpdateRig {
			store.set(func(s *seamStore) { s.putErr = nil })
			return rig
		},
		"the daemon restarts over the unsaved end": func(rig *podUpdateRig, _ *seamStore) *podUpdateRig {
			return rig.restart()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			wrapped := &seamStore{}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
				wrapped.Store = st
				return wrapped
			}}, readyWorker(claim.RoleImplementer), readyWorker(tester))
			rig.drifts(podUpdateDrift)
			rig.tick()
			row := rig.awaitAskQueued(tester, podUpdateRound)
			rig.settleAll()
			wrapped.set(func(s *seamStore) { s.token, s.putErr = rig.tokens[tester], lockedClaimRow() })
			if err := rig.lane.execute(rig.ctx, row); err == nil || rig.deliveredTo(tester) != 1 {
				t.Fatalf("the ask whose mark the store does not take ran as %v and reached the tester %d times, want one publish and its row kept", err, rig.deliveredTo(tester))
			}
			rig.drifts()
			rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
			rig.awaitClaim(tester, "the end the store does not take", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			rig.settleAll()
			if err := rig.lane.execute(rig.ctx, row); !errors.Is(err, wait.ErrWaiting) {
				t.Fatalf("the ask ran as %v while the store still holds the tester's round, want a wait that keeps its row", err)
			}

			next := resume(rig, wrapped)
			next.runLane()
			for range 2 {
				next.s.settlePodUpdateAsks(next.ctx, next.snapshot())
				next.tick()
				next.settleAll()
				next.runLane()
			}
			keys := map[string]bool{}
			_, delivered := next.listener.snapshot()
			for _, publish := range delivered {
				if publish.topic == next.roleTopic(tester) {
					keys[publish.key] = true
				}
			}
			if asked := next.askedOf(tester); asked != 1 || len(keys) != 1 {
				t.Errorf("the tester has %d asks, delivered under the keys %v; want the one row and its one key", asked, slices.Collect(maps.Keys(keys)))
			}
		})
	}
}

func TestPodUpdateAnEarlyAnswerCancelsNoAskAndEndsNoRound(t *testing.T) {
	t.Parallel()
	const implementer, tester = claim.RoleImplementer, claim.RoleTester
	rig := newPodUpdateRig(t, readyWorker(implementer), readyWorker(tester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(implementer, podUpdateRound)
	rig.awaitRound(tester, podUpdateRound)
	rig.signal(implementer, "a1b2c3d")
	rig.answersUnasked(tester, "a1b2c3d")
	rig.reportsNothingRunning(tester)
	for range 2 {
		rig.tick()
		rig.settleAll()
	}
	if replaced, asked := len(rig.replacements()), rig.askedOf(tester); replaced != 0 || asked != 1 {
		t.Fatalf("over an answer before the ask the pod was replaced %d times and the tester has %d asks, want its one ask still owed and the pod standing", replaced, asked)
	}
	rig.runLane()
	rig.awaitReplacement(1, "once the ask reached the tester that had answered")
	if asked, delivered := rig.askedOf(tester), rig.deliveredTo(tester); asked != 1 || delivered != 1 {
		t.Errorf("the tester has %d asks, delivered %d times, want one ask in all", asked, delivered)
	}
}

func TestPodUpdateAnAskPublishedBeforeItsMarkKeepsItsRowAndItsAnswerAcrossARestart(t *testing.T) {
	t.Parallel()
	const implementer, tester = claim.RoleImplementer, claim.RoleTester
	wrapped := &seamStore{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		wrapped.Store = st
		return wrapped
	}}, readyWorker(implementer), readyWorker(tester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	row := rig.awaitAskQueued(tester, podUpdateRound)
	rig.signal(implementer, "a1b2c3d")
	rig.settleAll()
	wrapped.set(func(s *seamStore) { s.token, s.putErr = rig.tokens[tester], lockedClaimRow() })
	if err := rig.lane.execute(rig.ctx, row); err == nil || rig.deliveredTo(tester) != 1 {
		t.Fatalf("the ask whose mark the store does not take ran as %v and reached the tester %d times, want one publish and its row kept", err, rig.deliveredTo(tester))
	}

	next := rig.restart()
	next.answersUnasked(tester, "a1b2c3d")
	next.reportsNothingRunning(tester)
	next.tick()
	next.settleAll()
	if n := len(next.replacements()); n != 0 {
		t.Fatalf("the pod was replaced %d times before the tester's ask was marked, want none", n)
	}
	next.listener.setAbsent(next.roleTopic(tester))
	if err := next.lane.execute(next.ctx, next.awaitAskQueued(tester, podUpdateRound)); !errors.Is(err, wait.ErrWaiting) {
		t.Fatalf("the published ask ran as %v while no session holds the role, want a wait that keeps its row", err)
	}
	next.listener.setAbsent()
	next.runLane()
	next.awaitReplacement(1, "once the ask was marked for the tester that had answered it")
	keys := map[string]bool{}
	_, delivered := next.listener.snapshot()
	for _, publish := range delivered {
		if publish.topic == next.roleTopic(tester) {
			keys[publish.key] = true
		}
	}
	if asked := next.askedOf(tester); asked != 1 || len(keys) != 1 {
		t.Errorf("the tester has %d asks under the keys %v, want the one row and its one key", asked, slices.Collect(maps.Keys(keys)))
	}
}

func TestPodUpdateAnEarlierOpeningsRowNeitherHoldsBackNorReplacesTheNewAsk(t *testing.T) {
	t.Parallel()
	const implementer, tester = claim.RoleImplementer, claim.RoleTester
	rig := newPodUpdateRig(t, readyWorker(implementer), readyWorker(tester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAskQueued(tester, podUpdateRound)
	rig.settleAll()
	rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
	for _, role := range []claim.Role{implementer, tester} {
		rig.awaitClaim(role, "the first opening to end", func(c supervise.Claim) bool { return c.UpdateRound == "" })
	}
	rig.settleAll()

	rig.clock.advance(time.Minute)
	rig.tick()
	opened := rig.awaitRound(tester, podUpdateRound).UpdateOpenedAt
	rig.settleAll()
	rig.tick()
	if asked := rig.askedOf(tester); asked != 2 {
		t.Fatalf("the tester has %d asks, want the earlier opening's queued row and one of the new opening", asked)
	}
	rig.runLane()
	var got []string
	_, delivered := rig.listener.snapshot()
	for _, publish := range delivered {
		if publish.topic == rig.roleTopic(tester) {
			got = append(got, publish.message)
		}
	}
	if ends := opened.Add(podUpdateGrace).UTC().Format(time.RFC3339); len(got) != 1 || !strings.Contains(got[0], ends) {
		t.Fatalf("the tester got the asks %q, want one that names the new opening's end %s", got, ends)
	}
}

func TestPodUpdateTheUpgradeAsksARoleOnceInPlaceOfAnAskTheEarlierReleaseQueued(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	for name, dated := range map[string]time.Duration{
		"dated before the opening":     -10 * time.Second,
		"dated at the opening":         0,
		"dated later than the opening": 10 * time.Second,
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(tester))
			rig.drifts(podUpdateDrift)
			rig.tick()
			old := rig.awaitAskQueued(tester, podUpdateRound)
			rig.settleAll()
			opened := *rig.claimOf(tester).UpdateOpenedAt
			written := opened.Add(dated)
			published := record.FirstPublish{Message: askedText, Payload: "{}", DedupeKey: record.UpdateAskKey(rig.tokens[tester], old.ID, written)}
			encoded, err := json.Marshal(published)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := rig.pool.Exec(rig.ctx, "update outbox set created_at = $2, first_publish = $3::jsonb where id = $1", old.ID, written, string(encoded)); err != nil {
				t.Fatalf("write the row as the earlier release left it: %v", err)
			}

			rig.migrate(earlierReleaseAsksDropped)
			next := rig.restart()
			next.drifts(podUpdateDrift)
			for range 2 {
				next.tick()
				next.settleAll()
				next.runLane()
			}
			var keys []string
			_, delivered := next.listener.snapshot()
			for _, publish := range delivered {
				if publish.topic == next.roleTopic(tester) {
					keys = append(keys, publish.key)
				}
			}
			if len(keys) != 1 || keys[0] == published.DedupeKey {
				t.Fatalf("the tester got the asks %q after the upgrade, want one, under another key than the old row's %q", keys, published.DedupeKey)
			}
			if c := next.claimOf(tester); c.UpdateTaskedAt == nil || c.UpdateOpenedAt == nil || !c.UpdateOpenedAt.Equal(opened) {
				t.Errorf("the tester is marked asked at %v in the round opened at %v, want a mark and the opening %s kept", c.UpdateTaskedAt, c.UpdateOpenedAt, opened)
			}
		})
	}
}

func TestPodUpdateAsksASoleFirstMemberWithinTwoMinutesOfAnUnsavedJoinUnderAnUnreadDrift(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	wrapped := &seamStore{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		wrapped.Store = st
		return wrapped
	}}, readyWorker(worker))
	rig.settleAll()
	wrapped.set(func(s *seamStore) { s.token, s.putErr, s.putOnce = rig.tokens[worker], lockedClaimRow(), true })
	rig.drifts(podUpdateDrift)
	rig.tick()
	opened := *rig.awaitRound(worker, podUpdateRound).UpdateOpenedAt
	rig.settleAll()
	if round := rig.storedRound(worker); round != "" {
		t.Fatalf("the store took the join to round %q, want its one write refused", round)
	}

	rig.rt.FailPodDrift(errors.New("the pod's drift cannot be read"))
	const pass = orphanSweepInterval / 2
	for at := pass; at <= 2*time.Minute; at += pass {
		rig.clock.advance(pass)
		if at%orphanSweepInterval == 0 {
			rig.tick()
		} else {
			rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
		}
		rig.settleAll()
		t.Logf("%s after the opening: stored round %q, asks %d", rig.clock.Now().Sub(opened), rig.storedRound(worker), rig.askedOf(worker))
	}
	if asked := rig.askedOf(worker); asked != 1 {
		t.Errorf("two minutes after the opening the worker has %d asks, want one: the store took writes again at once", asked)
	}
}

func TestPodUpdateAnAskDeliveredSinceTheClaimsWereReadIsNotWrittenAgain(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	rig := newPodUpdateRig(t, readyWorker(tester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAskQueued(tester, podUpdateRound)
	rig.settleAll()
	stored := rig.snapshot()
	read := rig.s.noticeGroup(stored)
	rig.runLane()
	rig.s.askRound(rig.ctx, podUpdateIssue, stored, read, podUpdateRound, podUpdatePod, rig.s.roundClockNow())
	if asked, delivered := rig.askedOf(tester), rig.deliveredTo(tester); asked != 1 || delivered != 1 {
		t.Fatalf("the tester has %d asks, delivered %d times, want the one that reached it after the claims were read", asked, delivered)
	}
}

func TestPodUpdateAnAskIsWrittenFromTheClaimAsItIsOnceTheQueuedRowsAreRead(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	open := func(t *testing.T) *podUpdateRig {
		rig := newPodUpdateRig(t, readyWorker(tester))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(tester, podUpdateRound)
		rig.settleAll()
		return rig
	}
	t.Run("a role the ask reached, whose machine left memory during that read", func(t *testing.T) {
		t.Parallel()
		rig := open(t)
		rig.tick()
		rig.awaitAskQueued(tester, podUpdateRound)
		rig.settleAll()
		stored := rig.snapshot()
		read := rig.s.noticeGroup(stored)
		rig.runLane()

		lock := holdLock(t, rig.pool.Config(), "the table outbox", outboxLock)
		asked := make(chan struct{})
		go func() {
			defer close(asked)
			rig.s.askRound(rig.ctx, podUpdateIssue, stored, read, podUpdateRound, podUpdatePod, rig.s.roundClockNow())
		}()
		testwait.Eventually(t, "the read of the queued asks to wait on the held outbox", func() bool {
			_, waits, err := waiterOn(testwait.Context(t), rig.pool, "%from outbox where issue = $1 and kind = 'update_ask'%", lock)
			if err != nil {
				t.Fatalf("read who waits on the outbox: %v", err)
			}
			return waits
		})
		gone, held := rig.sup.members.LoadAndDelete(rig.tokens[tester])
		if !held {
			t.Fatal("the tester's machine was not in memory")
		}
		t.Cleanup(func() { rig.sup.members.Store(rig.tokens[tester], gone) })
		lock.rollback(t)
		testwait.Receive(t, "the ask to end", asked)
		if n := rig.askedOf(tester); n != 1 {
			t.Fatalf("the tester has %d asks, want the one that reached it before its machine left memory", n)
		}
	})
	t.Run("a role that readied again since the claims were read", func(t *testing.T) {
		t.Parallel()
		rig := open(t)
		stored := rig.snapshot()
		read := rig.s.noticeGroup(stored)
		read[0].LastReady = read[0].LastReady.Add(-time.Hour)
		rig.s.askRound(rig.ctx, podUpdateIssue, stored, read, podUpdateRound, podUpdatePod, rig.s.roundClockNow())
		lines := loggedLines(t, rig.logs.String(), `"msg":"supervise: pod update ask enqueued"`)
		want := rig.claimOf(tester).LastReady.UTC().Format(time.RFC3339Nano)
		if len(lines) != 1 || lines[0]["lastReady"] != want {
			t.Fatalf("the enqueued ask's lines are %v, want one that names the claim's last ready, %s", lines, want)
		}
	})
	t.Run("a role that is no longer ready since the claims were read", func(t *testing.T) {
		t.Parallel()
		rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer),
			podUpdateRole{role: tester, state: supervise.StateLaunching, session: true, inPod: true, contract: api.DaemonAPIVersion()})
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitRound(tester, podUpdateRound)
		rig.settleAll()
		stored := rig.snapshot()
		read := rig.s.noticeGroup(stored)
		at := slices.IndexFunc(read, func(c supervise.Claim) bool { return c.Role == tester })
		read[at].State = supervise.StateReady
		rig.s.askRound(rig.ctx, podUpdateIssue, stored, read, podUpdateRound, podUpdatePod, rig.s.roundClockNow())
		if n, now := rig.askedOf(tester), rig.claimOf(tester).State; n != 0 {
			t.Fatalf("the tester, now %s, has %d asks, want none before it is ready again", now, n)
		}
	})
	t.Run("a role whose round ended and opened again since the claims were read", func(t *testing.T) {
		t.Parallel()
		rig := open(t)
		stored := rig.snapshot()
		read := rig.s.noticeGroup(stored)
		rig.handle(tester, supervise.PodUpdateEnded{Claim: rig.tokens[tester], Round: podUpdateRound})
		rig.clock.advance(time.Second)
		rig.handle(tester, supervise.PodUpdateOpen{Claim: rig.tokens[tester], Round: podUpdateRound, Reasons: podUpdateDrift})
		rig.s.askRound(rig.ctx, podUpdateIssue, stored, read, podUpdateRound, podUpdatePod, rig.s.roundClockNow())
		if n := rig.askedOf(tester); n != 0 {
			t.Fatalf("the tester has %d asks from claims read before its round opened again, want none: they state the earlier bound", n)
		}
		rig.tick()
		rig.awaitAskQueued(tester, podUpdateRound)
	})
}

func TestPodUpdateAPublishedAskOfAClaimNoRoundEndsForGoesAGraceAfterItWasWritten(t *testing.T) {
	t.Parallel()
	const tester, late = claim.RoleTester, 3 * time.Minute
	left := supervise.PodRound(podUpdatePreviousPod)
	for name, dated := range map[string]bool{"a claim that records its opening": true, "a claim that records no opening": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer),
				podUpdateRole{role: tester, state: supervise.StateQueued, session: true, contract: api.DaemonAPIVersion(), round: left, reasons: podUpdateDrift, unasked: true})
			if !dated {
				if _, err := rig.pool.Exec(rig.ctx, "update claims set update_opened_at = null where token = $1", rig.tokens[tester]); err != nil {
					t.Fatal(err)
				}
				rig = rig.restart()
			}
			c := rig.claimOf(tester)
			if !c.PassedOverByRound() || c.AskReached() || openPodRound(rig.snapshot()) != "" || (c.UpdateOpenedAt != nil) != dated {
				t.Fatalf("premise: the tester is %+v, want an unasked claim passed over by a round that no walk reads as open, dated %t", c, dated)
			}
			rig.clock.advance(late)
			if written, err := rig.s.plan.enqueue(rig.ctx, podUpdateIssue, record.UpdateAsk{Role: tester, Round: left, Pod: podUpdatePreviousPod, Text: askedText}); err != nil || !written {
				t.Fatalf("queue the ask = %t, %v", written, err)
			}
			if _, err := rig.pool.Exec(rig.ctx, `update outbox set first_publish = '{"message":"Push.","payload":"{}","dedupe_key":"an-earlier-attempt"}' where kind = 'update_ask'`); err != nil {
				t.Fatal(err)
			}
			row := rig.awaitAskQueued(tester, left)
			attempt := func(when string, waits bool) {
				t.Helper()
				if err := rig.lane.execute(rig.ctx, row); errors.Is(err, wait.ErrWaiting) != waits || !waits && err != nil {
					t.Fatalf("the published ask %s ran as %v, want a wait %t", when, err, waits)
				}
			}
			attempt("as it was written", true)
			rig.clock.advance(podUpdateGrace - late)
			attempt("a grace after the claim's opening", true)
			rig.clock.advance(late)
			attempt("a grace after it was written", false)
			if n := rig.deliveredTo(tester); n != 0 {
				t.Errorf("the ask was published %d times to a claim that runs no session, want none", n)
			}
		})
	}
}

func TestPodUpdateARoundThatStandsPastItsBoundAsksNoRoleAgain(t *testing.T) {
	t.Parallel()
	const tester = claim.RoleTester
	pastBound := func(rig *podUpdateRig) {
		rig.clock.advance(podUpdateGrace)
		rig.tick()
		rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	}
	for name, pass := range map[string]func(rig *podUpdateRig, pause *orderPause){
		"while its pod's drift is unread": func(rig *podUpdateRig, _ *orderPause) {
			rig.rt.FailPodDrift(errors.New("the pod's drift cannot be read"))
			pastBound(rig)
		},
		"while the project is paused": func(rig *podUpdateRig, pause *orderPause) {
			pause.id.Store(1)
			pastBound(rig)
		},
		"in a walk that read its clock before the bound": func(rig *podUpdateRig, _ *orderPause) {
			stored, clock := rig.snapshot(), rig.s.roundClockNow()
			rig.clock.advance(podUpdateGrace)
			rig.s.askRound(rig.ctx, podUpdateIssue, stored, rig.s.noticeGroup(stored), podUpdateRound, podUpdatePod, clock)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			pause := &orderPause{}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: pause.Paused}, readyWorker(tester))
			rig.drifts(podUpdateDrift)
			rig.tick()
			row := rig.awaitAskQueued(tester, podUpdateRound)
			rig.settleAll()
			if n := rig.askedOf(tester); n != 1 {
				t.Fatalf("the tester has %d asks, want one", n)
			}
			if _, err := rig.pool.Exec(rig.ctx, "delete from outbox where id = $1", row.ID); err != nil {
				t.Fatalf("drop the ask's row: %v", err)
			}
			pass(rig, pause)
			rig.settleAll()
			if c := rig.claimOf(tester); c.UpdateRound != podUpdateRound || c.AskReached() || !supervise.SaidReady(c.State) {
				t.Fatalf("premise: the tester is %+v, want it ready and unasked in the round, which is held past its bound", c)
			}
			if n := rig.askedOf(tester); n != 1 {
				t.Errorf("past the bound the tester has %d asks, want no second one: a row that ended rests on it", n)
			}
		})
	}
}

func TestPodUpdateAnEndTheStoreTookBeforeItsMachineShowsItReopensNoRound(t *testing.T) {
	t.Parallel()
	const worker = claim.RoleImplementer
	wrapped := &seamStore{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		wrapped.Store = st
		return wrapped
	}}, readyWorker(worker))
	newPodUpdateRoute(t, rig.s, rig.sup, quietLogger()).answered(podUpdateIssue, requestedRound)
	rig.awaitRound(worker, podUpdateRound)
	rig.settleAll()

	landed, release := make(chan struct{}), make(chan struct{})
	entered, free := sync.OnceFunc(func() { close(landed) }), sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	wrapped.set(func(s *seamStore) {
		s.token = rig.tokens[worker]
		s.landed = func(c supervise.Claim) {
			if c.UpdateRound == "" {
				entered()
				<-release
			}
		}
	})
	rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
	testwait.Receive(t, "the store to take the round's end", landed)
	machine, ok := rig.sup.Machine(rig.tokens[worker])
	if !ok {
		t.Fatal("the worker is not supervised")
	}
	if stored, shown := rig.storedRound(worker), machine.View().UpdateRound; stored != "" || shown != podUpdateRound {
		t.Fatalf("the store holds the round %q and the machine shows %q, want the end stored and not yet shown", stored, shown)
	}
	rig.tick()
	rig.s.settlePodUpdateAsks(rig.ctx, rig.snapshot())
	free()
	rig.settleAll()
	if c := rig.claimOf(worker); c.UpdateRound != "" || rig.askedOf(worker) != 0 {
		t.Fatalf("after its end the worker is in the round %q with %d asks, want no round: nothing opened one again", c.UpdateRound, rig.askedOf(worker))
	}
	rig.tick()
	if rig.s.sweepEnded(podUpdateIssue, podUpdateRound) {
		t.Error("the round's ended mark stands after its last member let the round go, want the walk to drop it")
	}
}

func TestPodUpdateAnEndAMemberCouldNotTakeReachesItAtALaterWalk(t *testing.T) {
	t.Parallel()
	const implementer, tester = claim.RoleImplementer, claim.RoleTester
	refused := &pgconn.PgError{Code: "23514", Message: "the write violates the claim constraint", ConstraintName: "claims_state_check"}
	for _, tc := range []struct {
		name  string
		break_ func(rig *podUpdateRig, st *seamStore)
	}{
		{name: "the store refused the write of the end", break_: func(rig *podUpdateRig, st *seamStore) {
			st.set(func(s *seamStore) { s.token, s.putErr, s.putOnce = rig.tokens[tester], refused, true })
		}},
		{name: "the end came while the member's row could not be read", break_: func(rig *podUpdateRig, st *seamStore) {
			st.set(func(s *seamStore) {
				s.token, s.putErr, s.putOnce, s.readErr = rig.tokens[tester], refused, true, errors.New("the store does not answer")
			})
			rig.s.supervisor.post(rig.tokens[tester], supervise.PodUpdateSettled{Claim: rig.tokens[tester]})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := &seamStore{}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(inner supervise.Store) supervise.Store {
				st.Store = inner
				return st
			}}, readyWorker(implementer), readyWorker(tester))
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitAsked(tester, podUpdateRound)
			rig.settleAll()
			tc.break_(rig, st)

			rig.s.endPodUpdates(podUpdateIssue, podUpdateRound)
			rig.awaitClaim(implementer, "the end to reach the other member", func(c supervise.Claim) bool { return c.UpdateRound == "" })
			rig.settleAll()
			if c := rig.claimOf(tester); c.UpdateRound != podUpdateRound {
				t.Fatalf("the tester records round %q after an end the store did not take, want %q, or this case proves nothing", c.UpdateRound, podUpdateRound)
			}

			st.set(func(s *seamStore) { s.putErr, s.readErr = nil, nil })
			rig.drifts("")
			rig.clock.advance(2 * time.Second)
			rig.settleAll()
			rig.tick()
			rig.awaitClaim(tester, "the round's end to reach the member once its row can be written", func(c supervise.Claim) bool { return c.UpdateRound == "" })
		})
	}
}

func TestPodUpdateADeliveredAskWithARefusedMarkIsTheOneAskOfItsOpening(t *testing.T) {
	t.Parallel()
	const implementer, tester = claim.RoleImplementer, claim.RoleTester
	for name, then := range map[string]func(*podUpdateRig) *podUpdateRig{
		"before its row runs again": func(rig *podUpdateRig) *podUpdateRig { return rig },
		"once its row ran again": func(rig *podUpdateRig) *podUpdateRig {
			rig.runLane()
			if c := rig.claimOf(tester); c.UpdateTaskedAt == nil || rig.deliveredTo(tester) != 1 {
				rig.t.Errorf("the row's next run marked the ask %v and the tester got %d asks, want the mark and no second publish", c.UpdateTaskedAt, rig.deliveredTo(tester))
			}
			return rig
		},
		"after a restart": func(rig *podUpdateRig) *podUpdateRig {
			next := rig.restart()
			next.runLane()
			return next
		},
	} {
		for _, answersFirst := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, answered before the ask %t", name, answersFirst), func(t *testing.T) {
				t.Parallel()
				wrapped := &seamStore{}
				rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
					wrapped.Store = st
					return wrapped
				}}, readyWorker(implementer), readyWorker(tester))
				rig.drifts(podUpdateDrift)
				rig.tick()
				row := rig.awaitAskQueued(tester, podUpdateRound)
				rig.signal(implementer, "a1b2c3d")
				rig.settleAll()
				if answersFirst {
					rig.answersUnasked(tester, "a1b2c3d")
				}
				wrapped.set(func(s *seamStore) {
					s.token, s.putOnce = rig.tokens[tester], true
					s.putErr = &pgconn.PgError{Code: "23514", Message: "the mark violates the claim constraint", ConstraintName: "claims_state_check"}
				})
				if err := rig.lane.execute(rig.ctx, row); err == nil || rig.deliveredTo(tester) != 1 {
					t.Fatalf("the ask whose mark the store refused ran as %v and reached the tester %d times, want one publish and its row kept", err, rig.deliveredTo(tester))
				}
				rig.settleAll()
				if c := rig.claimOf(tester); c.UpdateTaskedAt != nil {
					t.Fatalf("the ask is marked %v, want its mark refused", c.UpdateTaskedAt)
				}
				rig.clock.advance(time.Second)
				if !answersFirst {
					rig.answersUnasked(tester, "a1b2c3d")
				}
				next := then(rig)
				next.reportsNothingRunning(tester)
				next.awaitReplacement(1, "once the tester was asked and answered")
				keys := map[string]bool{}
				_, delivered := next.listener.snapshot()
				for _, publish := range delivered {
					if publish.topic == next.roleTopic(tester) {
						keys[publish.key] = true
					}
				}
				if asked := next.askedOf(tester); asked != 1 || len(keys) != 1 {
					t.Errorf("the tester has %d asks under the keys %v, want the one row and its one key", asked, slices.Collect(maps.Keys(keys)))
				}
			})
		}
	}
}

func TestPodUpdateDecisionLogFollowsFreshHoldsAndPrecedesWorkspaceRead(t *testing.T) {
	t.Parallel()
	pause := &orderPause{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: pause.Paused}, readyWorker(claim.RoleImplementer), queuedRole(claim.RoleTester))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitAsked(claim.RoleImplementer, podUpdateRound)
	rig.awaitRound(claim.RoleTester, podUpdateRound)
	rig.clock.advance(podUpdateGrace + time.Minute)
	pause.id.Store(1)
	replace := podReplacement{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(podUpdateDrift)}
	rig.s.makePodReplacement(rig.ctx, replace)
	const decided = "supervise: pod update replacement decided"
	if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 0 || rig.workspaceReads() != 0 {
		t.Fatalf("a fresh project pause produced a decision or workspace read: %v", lines)
	}
	pause.id.Store(0)
	rig.wakesInto(claim.RoleTester, podUpdatePod)
	rig.settleAll()
	rig.rt.OnWorkspaceWork(func() {
		lines := loggedLines(t, rig.logs.String(), decided)
		if len(lines) != 1 || lines[0]["atTheBound"] != true || len(rig.replacements()) != 0 {
			t.Errorf("workspace read saw decisions %+v, want one bound decision before any runtime replacement", lines)
		}
	})
	rig.s.makePodReplacement(rig.ctx, replace)
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Fatalf("decision must identify the existing bound: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("decision unanswered identities = %+v, want both fresh unanswered claims", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
		if c["session"] == "" || c["lastReady"] == nil {
			t.Fatalf("decision lacks fresh identity/readiness: %+v", c)
		}
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unasked" {
		t.Fatalf("fresh delivery states = %v, want delivered implementer and unasked tester", states)
	}

	for _, by := range []roundReplacer{viaProcess, viaIssue} {
		for _, wait := range []struct{ name, table, query string }{
			{"disk history", "issue_pod_disks", "%select exists (select 1 from issue_pod_disks%"},
			{"ask delivery", "outbox", "%from outbox where issue = $1 and kind = 'update_ask'%"},
		} {
			t.Run(fmt.Sprintf("%d/%s", by, wait.name), func(t *testing.T) {
				t.Parallel()
				pause := &orderPause{}
				role := onRecord(readyWorker(claim.RoleImplementer))
				if by == viaIssue {
					role = podlessMember(claim.RoleImplementer, supervise.StateQueued, false)
				}
				rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: pause.Paused}, role)
				rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
				rig.settleAll()
				rig.clockAt(podUpdateBound)
				lock := holdLock(t, rig.pool.Config(), wait.name, "lock table "+wait.table+" in access exclusive mode")
				letGo := sync.OnceFunc(func() { _ = lock.tx.Rollback(context.Background()) })
				t.Cleanup(letGo)
				done := make(chan struct{})
				go func() {
					defer close(done)
					rig.s.makePodReplacement(pg.Worker(rig.ctx, pg.ClassSupervise), podReplacement{
						issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod,
						reasons: recordedReasons(podUpdateDrift), by: by,
					})
				}()
				t.Cleanup(func() { letGo(); <-done })
				testwait.Eventually(t, "the replacement's "+wait.name+" read to wait on its lock", func() bool {
					_, waiting, err := waiterOn(rig.ctx, rig.pool, wait.query, lock)
					if err != nil {
						t.Fatalf("observe the replacement's %s lock wait: %v", wait.name, err)
					}
					return waiting
				})
				pause.id.Store(1)
				letGo()
				testwait.Receive(t, "the replacement to read the pause after "+wait.name, done)
				if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 0 ||
					rig.workspaceReads() != 0 || len(rig.replacements()) != 0 || len(rig.issueReplacements()) != 0 {
					t.Fatalf("a pause during the %s read produced a decision or replacement: %+v; log:\n%s", wait.name, lines, rig.logs)
				}
				pause.id.Store(0)
				rig.s.makePodReplacement(rig.ctx, podReplacement{
					issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod,
					reasons: recordedReasons(podUpdateDrift), by: by,
				})
				if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 1 ||
					lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
					t.Fatalf("the cleared pause must permit one decision at the original bound: %+v", lines)
				}
			})
		}
	}
}

func TestPodUpdateAskDeliveryReadFailureDoesNotHoldReplacement(t *testing.T) {
	t.Parallel()
	delivered := onRecord(readyWorker(claim.RoleImplementer))
	unmarked := onRecord(readyWorker(claim.RoleTester))
	unmarked.unasked = true
	rig := newPodUpdateRig(t, delivered, unmarked)
	rig.settleAll()
	rig.clockAt(podUpdateBound)
	enqueueOutbox(t, rig.pool, rig.records, record.OutboxRow{
		Kind: record.OutboxKindUpdateAsk, Issue: podUpdateIssue, NextAt: rig.clock.Now(),
		Payload: []byte(`{"round":"` + podUpdateRound + `"}`),
	})
	_, readErr := rig.st.QueuedUpdateAsks(rig.ctx, podUpdateIssue, podUpdateRound)
	if readErr == nil {
		t.Fatal("the malformed queued ask must fail the delivery-state read")
	}
	const decided = "supervise: pod update replacement decided"
	rig.rt.OnWorkspaceWork(func() {
		if lines := loggedLines(t, rig.logs.String(), decided); len(lines) != 1 || len(rig.replacements()) != 0 {
			t.Errorf("workspace read saw decisions %+v, want one decision before any runtime replacement", lines)
		}
	})

	rig.s.makePodReplacement(rig.ctx, podReplacement{
		issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod, reasons: recordedReasons(podUpdateDrift),
	})

	if reads, calls := rig.workspaceReads(), rig.replacements(); reads != 1 || len(calls) != 1 || len(rig.notDue()) != 0 {
		t.Fatalf("delivery-state read failure held an authorized replacement: workspace reads %d, replacements %+v, logs:\n%s",
			reads, calls, rig.logs.String())
	}
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["deliveryStateError"] != readErr.Error() ||
		lines[0]["issue"] != podUpdateIssue || lines[0]["round"] != podUpdateRound || lines[0]["pod"] != podUpdatePod ||
		lines[0]["decidedAt"] != podUpdateBound.Format(time.RFC3339Nano) ||
		lines[0]["roundOpenedAt"] != podUpdateStart.Format(time.RFC3339Nano) ||
		lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) || lines[0]["atTheBound"] != true {
		t.Fatalf("decision must retain identity, timing and the delivery-state error: %+v", lines)
	}
	rows, ok := lines[0]["unanswered"].([]any)
	if !ok || len(rows) != 2 {
		t.Fatalf("decision unanswered identities = %+v, want both unanswered claims", lines[0]["unanswered"])
	}
	states := map[string]string{}
	for _, row := range rows {
		c := row.(map[string]any)
		states[c["claim"].(string)] = c["deliveryState"].(string)
	}
	if states[string(rig.tokens[claim.RoleImplementer])] != "delivered" || states[string(rig.tokens[claim.RoleTester])] != "unknown" {
		t.Fatalf("delivery states = %v, want known delivered implementer and unknown tester", states)
	}
	failed := loggedLines(t, rig.logs.String(), "supervise: read ask delivery state before the update round's replacement decision")
	if len(failed) != 1 || failed[0]["level"] != "ERROR" || failed[0]["error"] != readErr.Error() {
		t.Fatalf("the delivery-state read error must remain visible: %+v", failed)
	}
	rig.awaitClaim(claim.RoleTester, "the authorized replacement to end its round", func(c supervise.Claim) bool {
		return c.UpdateRound == ""
	})
}

type staleDriftRuntime struct {
	*fake.Runtime
	mu    sync.Mutex
	stale map[claim.Token]error
}

func (r *staleDriftRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	if _, stored := runtime.StoredReads(ctx); stored {
		r.mu.Lock()
		err := r.stale[k.Claim]
		delete(r.stale, k.Claim)
		r.mu.Unlock()
		if err != nil {
			return nil, err
		}
	}
	return r.Runtime.PodDrift(ctx, k)
}

func TestPodUpdateCachedClaimFailuresRecoverForTheNextWalk(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}
	rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]), readyWorker(roles[2]))
	rig.drifts(podUpdateDrift)
	rig.tick()
	for _, role := range roles {
		rig.awaitRound(role, podUpdateRound)
	}
	rig.settleAll()
	rig.clockAt(podUpdateBound.Add(time.Minute))
	stale := &staleDriftRuntime{Runtime: rig.rt, stale: map[claim.Token]error{}}
	for _, role := range roles {
		stale.stale[rig.tokens[role]] = fmt.Errorf("the API server did not answer the read of the %s's Secrets", role)
	}
	rig.s.runtime = stale
	walk := func() {
		rig.s.walkAndStart(rig.ctx, rig.snapshot(), make(chan struct{}, 1), func(op func()) { op() }, true)
	}
	const decided = "supervise: pod update replacement decided"

	walk()
	if calls, lines := rig.replacements(), loggedLines(t, rig.logs.String(), decided); len(calls) != 0 || len(lines) != 0 {
		t.Fatalf("the walk that met the cached failed reads replaced the pod %d times and decided %+v, want nothing decided", len(calls), lines)
	}
	if notices := rig.notices(); len(notices) != 1 || notices[0].Update == nil || notices[0].Update.Round != podUpdateRound {
		t.Fatalf("the walk that met the cached failed reads told the controller %+v, want the unread round %s once", notices, podUpdateRound)
	}
	rig.settleAll()

	walk()
	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the walk after the cached failed reads replaced the pod %d times, want once: the walk before it refreshes every claim's read", len(calls))
	}
	lines := loggedLines(t, rig.logs.String(), decided)
	if len(lines) != 1 || lines[0]["atTheBound"] != true || lines[0]["effectiveBound"] != podUpdateBound.Format(time.RFC3339Nano) {
		t.Fatalf("the walk after the cached failed reads decided %+v, want one replacement at the round's bound %s", lines, podUpdateBound)
	}
}

type blockedSchedulingRuntime struct {
	*fake.Runtime
	held          claim.Token
	orphanEntered chan struct{}
	callEntered   chan struct{}
	release       chan struct{}
	orphanOnce    sync.Once
	callOnce      sync.Once
}

func (r *blockedSchedulingRuntime) ReconcileOrphans(ctx context.Context, _ []runtime.Known, _ time.Duration) error {
	r.orphanOnce.Do(func() { close(r.orphanEntered) })
	<-ctx.Done()
	return ctx.Err()
}

func (r *blockedSchedulingRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim == r.held {
		r.callOnce.Do(func() { close(r.callEntered) })
		<-r.release
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

func TestPodUpdateSchedulerDoesNotWaitForOrphansOrAnotherReplacement(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA, fleetIssueB)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA, fleetIssueB)
	rig.answer(fleetIssueA)
	blocked := &blockedSchedulingRuntime{Runtime: rig.rt, held: rig.tokens[fleetClaim{fleetIssueA, claim.RoleArchitect}],
		orphanEntered: make(chan struct{}), callEntered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = blocked
	rig.s.plan.orphanSweep = time.Second
	rig.s.refreshGate = supervise.NewRefreshGate(0)
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(2)
	go func() { defer rig.s.wg.Done(); rig.s.reconcileOrphans(pg.Worker(ctx, pg.ClassSupervise)) }()
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(blocked.release); rig.s.wg.Wait() })
	testwait.Receive(t, "orphan work to block", blocked.orphanEntered)
	testwait.Receive(t, "the first replacement to block independently of orphan work", blocked.callEntered)
	rig.clock.advance(podUpdateGrace + time.Minute)
	testwait.Eventually(t, "the other issue to replace while both calls stay blocked", func() bool {
		for _, call := range rig.rt.CallsOf("ReplacePod") {
			if call.Pod.Claim == rig.tokens[fleetClaim{fleetIssueB, claim.RoleArchitect}] {
				return true
			}
		}
		return false
	})
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range standing {
		found = found || record.Issue == fleetIssueA
	}
	if _, active := rig.s.podOperationEnd(fleetIssueA); !found || !active {
		t.Fatalf("the blocked operation lost its active record: %+v", standing)
	}
}

type slowActRuntime struct {
	*fake.Runtime
	failed  claim.Token
	issue   string
	slow    atomic.Bool
	entered chan struct{}
	release chan struct{}
	once    sync.Once
}

func (r *slowActRuntime) ReplacePod(ctx context.Context, k runtime.Known, due func(context.Context) error) error {
	if k.Claim == r.failed {
		return errors.New("the API server timed out on the replacement")
	}
	return r.Runtime.ReplacePod(ctx, k, due)
}

func (r *slowActRuntime) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if issue == r.issue && r.slow.Load() {
		r.once.Do(func() { close(r.entered) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return r.Runtime.ReadAct(ctx, issue, act, decide)
}

func TestPodUpdateSchedulerDoesNotWaitForAnotherRoundsStandingRecord(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA, fleetIssueB)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA, fleetIssueB)
	rig.answer(fleetIssueA)
	slow := &slowActRuntime{Runtime: rig.rt, failed: rig.tokens[fleetClaim{fleetIssueA, claim.RoleArchitect}], issue: fleetIssueA,
		entered: make(chan struct{}), release: make(chan struct{})}
	rig.s.runtime = slow
	rig.tick()
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(standing) != 1 || standing[0].Issue != fleetIssueA {
		t.Fatalf("the failed replacement left %+v standing, want the one record of %s", standing, fleetIssueA)
	}
	slow.slow.Store(true)
	rig.s.plan.orphanSweep = time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); close(slow.release); rig.s.wg.Wait() })
	testwait.Receive(t, "the read of the standing record's act to wait on the API server", slow.entered)
	rig.clock.advance(podUpdateGrace + time.Minute)
	testwait.Eventually(t, "the other issue's round to be replaced at its bound while the read waits", func() bool {
		for _, call := range rig.rt.CallsOf("ReplacePod") {
			if call.Pod.Claim == rig.tokens[fleetClaim{fleetIssueB, claim.RoleArchitect}] {
				return true
			}
		}
		return false
	})
	standing, err = rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, record := range standing {
		found = found || record.Issue == fleetIssueA
	}
	if _, active := rig.s.podOperationEnd(fleetIssueA); !found || !active {
		t.Fatalf("the issue whose record is being finished is active %t with records %+v, want it active with its record standing",
			active, standing)
	}
}

type seamStore struct {
	supervise.Store
	mu           sync.Mutex
	token        claim.Token
	putErr       error
	putOnce      bool
	readErr      error
	otherProcess bool
	reads        int
	landed       func(supervise.Claim)
}

func (s *seamStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	s.mu.Lock()
	var err error
	var landed func(supervise.Claim)
	if c.Token == s.token {
		err, landed = s.putErr, s.landed
		if s.putOnce {
			s.putErr = nil
		}
	}
	s.mu.Unlock()
	if err != nil {
		return false, err
	}
	took, err := s.Store.PutClaim(ctx, c)
	if err == nil && landed != nil {
		landed(c)
	}
	return took, err
}

func (s *seamStore) ReadClaim(ctx context.Context, token claim.Token) (supervise.Claim, bool, error) {
	row, found, err := s.Store.ReadClaim(ctx, token)
	s.mu.Lock()
	defer s.mu.Unlock()
	if token != s.token {
		return row, found, err
	}
	s.reads++
	if s.readErr != nil {
		return supervise.Claim{}, false, s.readErr
	}
	if s.otherProcess && found && row.Locator != nil && row.Locator.Sandbox != nil {
		s.otherProcess = false
		other, sandbox := *row.Locator, *row.Locator.Sandbox
		sandbox.Generation++
		other.Sandbox, other.Incarnation = &sandbox, runtime.SandboxIncarnation(sandbox.PodUID, sandbox.Generation)
		row.Locator = &other
	}
	return row, found, err
}

func (s *seamStore) set(update func(*seamStore)) {
	s.mu.Lock()
	defer s.mu.Unlock()
	update(s)
}

func (s *seamStore) readCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.reads
}

type seamRuntime struct {
	*fake.Runtime
	unread, pending, repoHeld claim.Token
	release, entered          chan struct{}
	enter                     sync.Once
	mu                        sync.Mutex
	answered                  bool
	landed                    func()
}

func (r *seamRuntime) PodDrift(ctx context.Context, k runtime.Known) (runtime.DriftReasons, error) {
	switch k.Claim {
	case r.unread:
		return nil, errors.New("the API server did not answer the read of the pod")
	case r.pending:
		landed, stored := runtime.StoredReads(ctx)
		if !stored {
			select {
			case <-r.release:
			case <-ctx.Done():
				return nil, ctx.Err()
			}
			break
		}
		r.mu.Lock()
		answered := r.answered
		if !answered && r.landed == nil {
			r.landed = landed
		}
		r.mu.Unlock()
		if !answered {
			return nil, runtime.ErrReadPending
		}
	}
	return r.Runtime.PodDrift(ctx, k)
}

func (r *seamRuntime) PodRepository(ctx context.Context, k runtime.Known) (string, error) {
	if _, stored := runtime.StoredReads(ctx); k.Claim == r.repoHeld && !stored {
		r.enter.Do(func() { close(r.entered) })
		select {
		case <-r.release:
		case <-ctx.Done():
			return "", ctx.Err()
		}
	}
	return r.Runtime.PodRepository(ctx, k)
}

func (r *seamRuntime) answer() {
	r.mu.Lock()
	r.answered = true
	landed := r.landed
	r.mu.Unlock()
	if landed != nil {
		landed()
	}
}

type seamCase struct {
	t       *testing.T
	rig     *fleetRig
	store   *seamStore
	rt      *seamRuntime
	a, c    claim.Token
	rewalk  chan struct{}
	request chan error
}

func (sc *seamCase) updateStalledOf() []string {
	sc.t.Helper()
	var issues []string
	for _, row := range sc.rig.rows(record.OutboxKindControllerNotice) {
		var notice record.ControllerNotice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			sc.t.Fatalf("decode controller notice %d: %v", row.ID, err)
		}
		if notice.Kind == record.UpdateStalledNotice {
			issues = append(issues, row.Issue)
		}
	}
	return issues
}

func (sc *seamCase) toldMarkLands(what string) {
	sc.t.Helper()
	testwait.Eventually(sc.t, what, func() bool {
		sc.rig.tick()
		return sc.rig.claimOf(fleetIssueA, claim.RoleArchitect).UpdateToldAt != nil
	})
}

func TestThePodUpdateSchedulerWaitsOnNoSeam(t *testing.T) {
	t.Parallel()
	const fleetIssueC = "LEGION-421"
	for _, row := range []struct {
		name        string
		beforeBound func(sc *seamCase)
		seam        func(sc *seamCase) func()
		tells       bool
		held        func(sc *seamCase)
		after       func(sc *seamCase)
	}{
		{
			name:  "lock",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread = sc.a
				return sc.rig.holdInDecision(fleetIssueA, claim.RoleArchitect)
			},
			after: func(sc *seamCase) { sc.toldMarkLands("a walk with A's machine free to write the told mark") },
		},
		{
			name:  "owedwrite",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread = sc.a
				sc.store.set(func(s *seamStore) {
					s.token, s.putOnce = sc.a, true
					s.putErr = &pgconn.PgError{Code: "08006", Message: "server closed the connection unexpectedly", Severity: "FATAL"}
				})
				m := sc.rig.machineOf(fleetIssueA, claim.RoleArchitect)
				if err := m.Handle(sc.rig.ctx, supervise.StreamTurnStart{Claim: sc.a}); err == nil {
					sc.t.Fatal("setup: the turn start whose claim write failed returned no error")
				}
				hold := make(chan struct{})
				m.OnDurableState(func(supervise.Claim, supervise.ClaimState) { <-hold })
				return sync.OnceFunc(func() { close(hold) })
			},
			after: func(sc *seamCase) {
				sc.rig.handle(fleetIssueA, claim.RoleArchitect, supervise.StreamTurnEnd{Claim: sc.a})
				sc.toldMarkLands("a walk after A's owed write landed to write the told mark")
			},
		},
		{
			name:  "refusedmark",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread = sc.a
				sc.store.set(func(s *seamStore) {
					s.token, s.otherProcess = sc.a, true
					s.putErr = &pgconn.PgError{Code: "23514", Message: `new row for relation "claims" violates check constraint "claims_state_check"`,
						Severity: "ERROR", ConstraintName: "claims_state_check"}
				})
				hold, a := make(chan struct{}), sc.a
				sc.rig.rt.HoldStop(func(loc runtime.Locator) {
					if loc.Claim == a {
						<-hold
					}
				})
				return sync.OnceFunc(func() {
					sc.store.set(func(s *seamStore) { s.putErr = nil })
					close(hold)
				})
			},
			held: func(sc *seamCase) {
				testwait.Eventually(sc.t, "A's member consumer to synchronously rebuild after the refused mark", func() bool {
					return sc.store.readCount() > 0
				})
			},
			after: func(sc *seamCase) {
				if err := sc.rig.sup.awaitUpdateTold(sc.rig.ctx); err != nil {
					sc.t.Fatal(err)
				}
				sc.rig.clock.advance(time.Second)
				sc.toldMarkLands("a walk after A's machine rebuilt over its row to write the told mark")
			},
		},
		{
			name: "pendingsecret",
			beforeBound: func(sc *seamCase) {
				sc.rt.pending = sc.a
				c := sc.rig.claimOf(fleetIssueA, claim.RoleArchitect)
				if c.State != supervise.StateReady || c.UpdateOpenedAt == nil || c.UpdateTaskedAt != nil ||
					sc.rig.clock.Now().After(c.UpdateOpenedAt.Add(2*time.Minute)) || len(sc.rig.askRowsOf(fleetIssueA, claim.RoleArchitect)) != 0 {
					sc.t.Fatalf("setup: A's architect is not ready and unasked within two minutes of its round's opening: %+v", c)
				}
				claims, err := sc.rig.sup.EveryClaimOfProject(sc.rig.ctx)
				if err != nil {
					sc.t.Fatalf("read the claims for the walk before the bounds: %v", err)
				}
				ctx, cancel := context.WithCancel(sc.rig.ctx)
				walked := make(chan struct{})
				sc.t.Cleanup(func() {
					cancel()
					<-walked
				})
				go func() {
					defer close(walked)
					sc.rig.s.walkAndStart(ctx, claims, sc.rewalk, func(op func()) { op() }, true)
				}()
				testwait.Receive(sc.t, "the walk before the bounds to end while A's drift read is pending", walked)
				sc.rig.s.settlePodUpdateAsks(sc.rig.ctx, claims)
				if asks := sc.rig.askRowsOf(fleetIssueA, claim.RoleArchitect); len(asks) != 1 {
					sc.t.Fatalf("the ask pass before the bounds asked A's architect %d times while its pod's drift read is pending, want once", len(asks))
				}
				if c := sc.rig.claimOf(fleetIssueA, claim.RoleArchitect); c.UpdateRound != sc.rig.round(fleetIssueA) || c.UpdateToldAt != nil {
					sc.t.Fatalf("A's architect is in round %q, told at %v, after the walk that found its drift read pending, want the round %s open and untold",
						c.UpdateRound, c.UpdateToldAt, sc.rig.round(fleetIssueA))
				}
				if calls := sc.rig.replacementsOf(sc.rig.pods[fleetIssueA]); len(calls) != 0 {
					sc.t.Fatalf("the walk before the bounds replaced A's pod %d times while its drift read is pending, want never", len(calls))
				}
				if told := sc.updateStalledOf(); len(told) != 0 {
					sc.t.Fatalf("the walk before the bounds told the controller of the rounds of %v, want none", told)
				}
			},
			seam: func(sc *seamCase) func() {
				return sync.OnceFunc(func() {
					close(sc.rt.release)
					sc.rt.answer()
				})
			},
			held: func(sc *seamCase) {
				if c := sc.rig.claimOf(fleetIssueA, claim.RoleArchitect); c.UpdateRound == "" {
					sc.t.Fatal("A's architect records no round while its pod's drift read is pending, want its round open: a read in flight decides nothing")
				}
			},
			after: func(sc *seamCase) {
				testwait.Receive(sc.t, "the read that landed to ask for a walk", sc.rewalk)
				claims, err := sc.rig.sup.EveryClaimOfProject(sc.rig.ctx)
				if err != nil {
					sc.t.Fatalf("read the claims for the walk the landed read asked for: %v", err)
				}
				sc.rig.s.walkAndStart(sc.rig.ctx, claims, sc.rewalk, func(op func()) { op() }, false)
				if calls := sc.rig.replacementsOf(sc.rig.pods[fleetIssueA]); len(calls) != 1 {
					sc.t.Fatalf("the walk the landed read asked for replaced A's pod %d times, want once: A's round is past its bound", len(calls))
				}
			},
		},
		{
			name:  "request",
			tells: true,
			seam: func(sc *seamCase) func() {
				sc.rt.unread, sc.rt.repoHeld = sc.a, sc.c
				sc.rig.s.podRoundRecordBound = 2 * time.Second
				go func() {
					_, _, err := sc.rig.s.postRequestedPodUpdate(pg.Worker(context.Background(), pg.ClassSupervise), fleetIssueC)
					sc.request <- err
				}()
				testwait.Receive(sc.t, "the request for C to hold the walk's turn in its read of C's pod's repository", sc.rt.entered)
				return sync.OnceFunc(func() { close(sc.rt.release) })
			},
			held: func(sc *seamCase) {
				err := testwait.Receive(sc.t, "the request for C to answer", sc.request)
				var refused *api.PodUpdateRefused
				if !errors.As(err, &refused) || refused.Refusal != api.PodUpdateBusy {
					sc.t.Fatalf("the request whose read outlasted its bound answered %v, want POD_UPDATE_BUSY", err)
				}
				if c := sc.rig.claimOf(fleetIssueC, claim.RoleArchitect); c.UpdateReasons == requestedPodUpdateReasons {
					sc.t.Fatalf("C's architect records the round the busy request asked for, %q, want the drift's round alone: a busy answer opens nothing", c.UpdateRound)
				}
			},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			store := &seamStore{}
			rig := newFleetRigOver(t, func(st supervise.Store) supervise.Store {
				store.Store = st
				return store
			}, limitIssue(1, fleetIssueA), limitIssue(2, fleetIssueB), limitIssue(3, fleetIssueC))
			sc := &seamCase{t: t, rig: rig, store: store, a: rig.token(fleetIssueA, claim.RoleArchitect), c: rig.token(fleetIssueC, claim.RoleArchitect),
				rewalk: make(chan struct{}, 1), request: make(chan error, 1)}
			rig.drifts(fleetIssueA, limitDrift)
			rig.drifts(fleetIssueB, limitDrift)
			rig.tick()
			rig.awaitRounds("the first walk", fleetIssueA, fleetIssueB)
			sc.rt = &seamRuntime{Runtime: rig.rt, release: make(chan struct{}), entered: make(chan struct{})}
			rig.s.runtime = sc.rt
			if row.beforeBound != nil {
				row.beforeBound(sc)
			}
			rig.drifts(fleetIssueC, limitDrift)
			rig.clock.advance(podUpdateGrace + time.Minute)
			claims, err := rig.sup.EveryClaimOfProject(rig.ctx)
			if err != nil {
				t.Fatalf("read the claims for the walk: %v", err)
			}

			walked, started := make(chan struct{}), false
			t.Cleanup(func() {
				if started {
					<-walked
				}
			})
			release := row.seam(sc)
			t.Cleanup(release)
			started = true
			go func() {
				defer close(walked)
				rig.s.walkAndStart(pg.Worker(context.Background(), pg.ClassSupervise), claims, sc.rewalk, func(op func()) { op() }, true)
			}()
			testwait.Eventually(t, "B's round to be decided at its bound while the seam holds", func() bool {
				return len(rig.replacementsOf(rig.pods[fleetIssueB])) == 1
			})
			testwait.Receive(t, "the walk past the bounds to end while the seam holds", walked)

			rig.awaitRound(fleetIssueC, claim.RoleArchitect)
			claims, err = rig.sup.EveryClaimOfProject(rig.ctx)
			if err != nil {
				t.Fatalf("read the claims for the ask pass: %v", err)
			}
			rig.s.settlePodUpdateAsks(rig.ctx, claims)
			if asks := rig.askRowsOf(fleetIssueC, claim.RoleArchitect); len(asks) != 1 {
				t.Fatalf("the ask pass while the seam holds asked C's architect %d times, want once", len(asks))
			}
			switch told := sc.updateStalledOf(); {
			case row.tells && !slices.Equal(told, []string{fleetIssueA}):
				t.Fatalf("the walk past the bounds told the controller of the rounds of %v, want A's once", told)
			case !row.tells && len(told) != 0:
				t.Fatalf("the walk past the bounds told the controller of the rounds of %v, want none: a read in flight tells nobody", told)
			}
			if row.held != nil {
				row.held(sc)
			}

			release()
			if row.after != nil {
				row.after(sc)
			}
		})
	}
}

type sideBySideReads struct {
	*fake.Runtime
	pool      *pg.Pool
	holder    string
	held      chan struct{}
	otherDone chan struct{}
}

func (r *sideBySideReads) ReadAct(ctx context.Context, issue string, _ runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	if issue != r.holder {
		defer close(r.otherDone)
		select {
		case <-r.held:
		case <-time.After(time.Minute):
			return errors.New("the other operation's read held no connection within a minute")
		}
		return decide(ctx, runtime.ActNotMade)
	}
	conn, release, err := r.pool.Acquire(ctx)
	if err != nil {
		return err
	}
	close(r.held)
	select {
	case <-r.otherDone:
	case <-time.After(time.Minute):
	}
	conn.Release()
	release()
	return decide(ctx, runtime.ActNotMade)
}

func TestPodUpdateOperationsOfOneWalkTakeConnectionsSideBySide(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	const other = "LEGION-485"
	for _, issue := range []string{podUpdateIssue, other} {
		recorded, err := launchRecordOf(runtime.TakenPod{Operation: "launch-" + issue, Claim: rig.tokens[claim.RoleImplementer], Issue: issue,
			Why: "the launch replaces what the issue's Sandbox holds", Act: runtime.VolumeAct("uid-sandbox-" + issue), Work: roundUnpushed})
		writeStanding(t, rig, recorded, err)
	}
	rig.s.runtime = &sideBySideReads{Runtime: rig.rt, pool: rig.s.supervisor.store.PG(), holder: podUpdateIssue,
		held: make(chan struct{}), otherDone: make(chan struct{})}
	var operations sync.WaitGroup
	rig.s.walkAndStart(rig.ctx, rig.snapshot(), make(chan struct{}, 1), func(op func()) {
		operations.Add(1)
		go func() {
			defer operations.Done()
			op()
		}()
	}, true)
	operations.Wait()
	if records := rig.replacementRecords(); records != 0 {
		t.Fatalf("%d records stand after both operations, want none: each read forgot its record", records)
	}
}

func TestPodUpdateSchedulerWalksAgainOnceAFinishClearsItsIssue(t *testing.T) {
	t.Parallel()
	rig := newLimitRig(t, fleetIssueA)
	rig.tick()
	rig.awaitRounds("the initial walk", fleetIssueA)
	rig.answer(fleetIssueA)
	rig.rt.FailReplacePod(errors.New("the API server timed out on the replacement"))
	rig.tick()
	standing, err := rig.sup.store.PodReplacements(rig.ctx, podUpdateProject)
	if err != nil {
		t.Fatal(err)
	}
	if len(standing) != 1 || standing[0].Issue != fleetIssueA {
		t.Fatalf("the failed replacement left %+v standing, want the one record of %s", standing, fleetIssueA)
	}
	rig.rt.FailReplacePod(nil)
	calls := len(rig.rt.CallsOf("ReplacePod"))
	logs := &syncBuffer{}
	rig.s.log = slog.New(slog.NewJSONHandler(logs, nil))
	rig.s.plan.orphanSweep = 2 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); rig.s.wg.Wait() })

	testwait.Eventually(t, "the round whose call failed to be tried again", func() bool {
		return len(rig.rt.CallsOf("ReplacePod")) > calls
	})
	var modes []string
	testwait.Eventually(t, "two walks to be logged", func() bool {
		modes = modes[:0]
		walks := 0
		for _, line := range loggedMessages(t, logs.String(), "supervise: pod update scheduling pass completed") {
			mode := fmt.Sprint(line["mode"])
			modes = append(modes, mode)
			if mode == "walk" {
				walks++
			}
		}
		return walks >= 2
	})
	if first := slices.Index(modes, "walk"); modes[first+1] != "walk" {
		t.Fatalf("the passes ran %v, want the walk that handed the record on followed at once by another walk", modes)
	}
}

type staggeredActs struct {
	*fake.Runtime
	mu      sync.Mutex
	reads   map[string]int
	entered map[string]chan struct{}
	release map[string]chan struct{}
	once    map[string]*sync.Once
}

func newStaggeredActs(rt *fake.Runtime, issues ...string) *staggeredActs {
	r := &staggeredActs{Runtime: rt, reads: map[string]int{}, entered: map[string]chan struct{}{},
		release: map[string]chan struct{}{}, once: map[string]*sync.Once{}}
	for _, issue := range issues {
		r.entered[issue], r.release[issue], r.once[issue] = make(chan struct{}), make(chan struct{}), &sync.Once{}
	}
	return r
}

func (r *staggeredActs) ReadAct(ctx context.Context, issue string, act runtime.RecordedAct, decide func(context.Context, runtime.ActState) error) error {
	r.mu.Lock()
	release, held := r.release[issue]
	if !held {
		r.mu.Unlock()
		return r.Runtime.ReadAct(ctx, issue, act, decide)
	}
	r.reads[issue]++
	first := r.reads[issue] == 1
	r.mu.Unlock()
	if first {
		close(r.entered[issue])
		select {
		case <-release:
		case <-ctx.Done():
			return ctx.Err()
		}
	}
	return decide(ctx, runtime.ActUncertain)
}

func (r *staggeredActs) letGo(issue string) { r.once[issue].Do(func() { close(r.release[issue]) }) }

func (r *staggeredActs) readsOf(issue string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.reads[issue]
}

func TestPodUpdateTwoIssuesWhoseLaunchRecordsReadUncertainDoNotKeepTheSchedulerWalking(t *testing.T) {
	t.Parallel()
	rig := newFleetRig(t, limitIssue(1, fleetIssueA), limitIssue(2, fleetIssueB))
	for _, issue := range []string{fleetIssueA, fleetIssueB} {
		recorded, err := launchRecordOf(runtime.TakenPod{Operation: "launch-" + issue, Claim: rig.tokens[fleetClaim{issue, claim.RoleArchitect}],
			Issue: issue, Why: "the launch replaces what the issue's Sandbox holds", Act: runtime.VolumeAct("uid-sandbox-" + issue), Work: roundUnpushed})
		if err == nil {
			err = rig.sup.store.RecordPodReplacement(rig.ctx, podUpdateProject, recorded)
		}
		if err != nil {
			t.Fatalf("record the launch's replacement of %s's Sandbox: %v", issue, err)
		}
	}
	acts := newStaggeredActs(rig.rt, fleetIssueA, fleetIssueB)
	rig.s.runtime = acts
	logs := &syncBuffer{}
	rig.s.log = slog.New(slog.NewJSONHandler(logs, nil))
	walks := func() int {
		n := 0
		for _, line := range loggedMessages(t, logs.String(), "supervise: pod update scheduling pass completed") {
			if line["mode"] == "walk" {
				n++
			}
		}
		return n
	}
	rig.s.plan.orphanSweep = 20 * time.Second
	ctx, cancel := context.WithCancel(context.Background())
	rig.s.wg.Add(1)
	go func() { defer rig.s.wg.Done(); rig.s.schedulePodUpdates(pg.Worker(ctx, pg.ClassSupervise)) }()
	t.Cleanup(func() { cancel(); acts.letGo(fleetIssueA); acts.letGo(fleetIssueB); rig.s.wg.Wait() })

	testwait.Receive(t, "the first periodic walk to hand A's record to a finish", acts.entered[fleetIssueA])
	testwait.Receive(t, "the first periodic walk to hand B's record to a finish", acts.entered[fleetIssueB])
	testwait.Eventually(t, "the first periodic walk to pass", func() bool { return walks() == 1 })
	acts.letGo(fleetIssueA)
	testwait.Eventually(t, "the walk A's finish asks for to pass", func() bool { return walks() == 2 })
	acts.letGo(fleetIssueB)
	testwait.Eventually(t, "the walk B's finish asks for to pass", func() bool { return walks() == 3 })
	if testwait.Holds(inFlightWindow, testwait.Poll, func() bool {
		return walks() > 3 || acts.readsOf(fleetIssueA) > 1 || acts.readsOf(fleetIssueB) > 1
	}) {
		t.Fatalf("after the walk B's finish asked for, %d walks ran in all, A's record was read %d times and B's %d times, want 3 walks and one read each: a walk a finish asked for handed a record on",
			walks(), acts.readsOf(fleetIssueA), acts.readsOf(fleetIssueB))
	}
	testwait.Eventually(t, "the next periodic walk to read each record once more", func() bool {
		return acts.readsOf(fleetIssueA) >= 2 && acts.readsOf(fleetIssueB) >= 2
	})
}

func TestPodUpdateTheControllerAsksForBesideAStandingLaunchRecordIsDecidedAtTheBound(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer))
	launchRecord(runtime.VolumeAct(standingVolume), false)(t, rig)
	rig.s.runtime = &actReads{Runtime: rig.rt, answers: map[string]actAnswer{standingVolume: readFails}}
	rig.tick()
	if records := rig.replacementRecords(); records != 1 {
		t.Fatalf("the store holds %d records after the finish, want the launch's one standing", records)
	}
	route := newPodUpdateRoute(t, rig.s, rig.sup, quietLogger())
	route.answered(podUpdateIssue, requestedRound)
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)
	rig.clock.advance(podUpdateGrace + time.Minute)
	for range 3 {
		rig.tick()
	}
	if len(rig.replacements()) == 0 {
		t.Fatalf("no replacement 3 walks after the bound of the round the controller asked for; records standing: %d", rig.replacementRecords())
	}
}

func TestPodUpdateALaunchReplacedRoundEndsBesideAStandingLaunchRecord(t *testing.T) {
	t.Parallel()
	for _, standing := range []bool{false, true} {
		name := "alone"
		if standing {
			name = "beside a standing launch record"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			launching := releasedUnasked(claim.RoleTester)
			heldAsk := podlessMember(claim.RoleImplementer, supervise.StateLaunching, false)
			launching.reasons, heldAsk.reasons = roundBreakingDrift, roundBreakingDrift
			rig := newPodUpdateRig(t, launching, heldAsk)
			rig.drifts(roundBreakingDrift)
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			rig.rt.ScriptWorkspaceWork(podUpdateIssue, roundUnpushed)
			rig.clockAt(podUpdateBound.Add(time.Minute))
			if ends, err := rig.s.roundPodEndsAtLaunch(rig.ctx, rig.tokens[claim.RoleTester], podUpdatePod, roundTestRepository); err != nil || !ends {
				t.Fatalf("the launch's reading of the round = %t, %v; want the pod replaced", ends, err)
			}
			rig.rt.ScriptIssuePod(podUpdateIssue, "")
			if standing {
				if err := rig.s.recordLaunchTakes(rig.ctx, volumeResetTaken(rig, "earlier-launch-record", "")); err != nil {
					t.Fatalf("record the launch's replacement of the Sandbox and its volume: %v", err)
				}
				rig.s.runtime = &actReads{Runtime: rig.rt, answers: map[string]actAnswer{keptSandboxUID: readUncertain}}
			}
			for range 10 {
				rig.tick()
			}
			rig.settleAll()
			for _, role := range []claim.Role{claim.RoleImplementer, claim.RoleTester} {
				if c := rig.claimOf(role); c.UpdateRound != "" {
					t.Fatalf("after 10 walks the %s still records round %q; standing records=%d", role, c.UpdateRound, rig.replacementRecords())
				}
			}
		})
	}
}

func TestPodUpdateToldSubmissionDoesNotWaitForTheFirstMember(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)), onRecord(readyWorker(claim.RoleTester)))
	rig.settleAll()
	release := rig.holdInDecision(claim.RoleImplementer)
	defer release()
	done := make(chan struct{})
	go func() {
		defer close(done)
		rig.s.markUpdateTold(rig.ctx, rig.snapshot(), podUpdateRound)
	}()
	testwait.Receive(t, "the scheduler to submit marks without waiting on the first member", done)
	rig.awaitClaim(claim.RoleTester, "the free member's durable told mark while the first member is held",
		func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
	c, found, err := rig.st.ReadClaim(rig.ctx, rig.tokens[claim.RoleImplementer])
	if err != nil || !found {
		t.Fatalf("read the held member's stored claim: found=%t err=%v", found, err)
	}
	if c.UpdateToldAt != nil {
		t.Fatal("the held member acquired a durable mark before its decision ended")
	}
}

func TestPodUpdateToldSubmissionCoalescesUntilTheMemberFinishes(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)))
	rig.settleAll()
	release := rig.holdInDecision(claim.RoleImplementer)
	defer release()
	group := rig.snapshot()
	for range 100 {
		rig.s.markUpdateTold(rig.ctx, group, podUpdateRound)
	}
	member, ok := rig.sup.supervisedMember(rig.tokens[claim.RoleImplementer])
	if !ok {
		t.Fatal("the held round member is not supervised")
	}
	member.inbox.mu.Lock()
	queued := 0
	for _, item := range member.inbox.items {
		if item.told != nil {
			queued++
		}
	}
	pending := member.inbox.told
	member.inbox.mu.Unlock()
	if pending == nil || queued > 1 {
		t.Fatalf("repeated scheduling left %d queued marks and pending=%t, want one queued or executing mark", queued, pending != nil)
	}
	release()
	rig.awaitClaim(claim.RoleImplementer, "the coalesced durable told mark",
		func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
	testwait.Receive(t, "the complete coalesced mark operation", pending.done)
}

func TestPodUpdateToldMarkRetriesWithoutRepeatingTheControllerNotice(t *testing.T) {
	t.Parallel()
	wrapped := &seamStore{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{claimStore: func(st supervise.Store) supervise.Store {
		wrapped.Store = st
		return wrapped
	}}, onRecord(readyWorker(claim.RoleImplementer)))
	rig.settleAll()
	token := rig.tokens[claim.RoleImplementer]
	wrapped.set(func(s *seamStore) {
		s.token, s.putOnce = token, true
		s.putErr = &pgconn.PgError{Code: "23514", Message: "the mark violates the claim constraint", ConstraintName: "claims_state_check"}
	})
	stall := updateStall{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod,
		reasons: recordedReasons(podUpdateDrift), reason: unreadPodReason, group: rig.snapshot()}
	stall.waiting = waitingOf(stall.round, stall.group)
	if !rig.s.tellUpdateStalled(rig.ctx, stall) {
		t.Fatal("the controller notice was not enqueued")
	}
	if err := rig.sup.awaitUpdateTold(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if c := rig.claimOf(claim.RoleImplementer); c.UpdateToldAt != nil || wrapped.readCount() != 1 {
		t.Fatalf("the refused mark did not finish its synchronous reread: told=%v reads=%d", c.UpdateToldAt, wrapped.readCount())
	}
	rig.clock.advance(time.Second)
	for range 3 {
		if !rig.s.tellUpdateStalled(rig.ctx, stall) {
			t.Fatal("the already-enqueued notice was forgotten")
		}
	}
	rig.awaitClaim(claim.RoleImplementer, "the refused told mark to be retried",
		func(c supervise.Claim) bool { return c.UpdateToldAt != nil })
	if notices := rig.notices(); len(notices) != 1 {
		t.Fatalf("mark retries enqueued %d controller notices, want one", len(notices))
	}
}

func TestPodUpdateToldQueueCloseKeepsExecutingWorkPending(t *testing.T) {
	t.Parallel()
	for _, executing := range []bool{false, true} {
		t.Run(fmt.Sprintf("executing=%t", executing), func(t *testing.T) {
			queue := newInbox()
			if !queue.tell(podUpdateRound, podUpdateStart) {
				t.Fatal("the open inbox refused its mark")
			}
			mark := queue.told
			if executing {
				if item, ok := queue.take(); !ok || item.told != mark {
					t.Fatal("the consumer did not take the queued mark")
				}
			}
			queue.close()
			select {
			case <-mark.done:
				if executing {
					t.Fatal("queue close advertised an executing mark as complete")
				}
			default:
				if !executing {
					t.Fatal("queue close left dropped work pending")
				}
			}
			if executing {
				queue.toldFinished(mark)
				testwait.Receive(t, "the executing operation's own completion", mark.done)
			}
			if queue.tell(podUpdateRound, podUpdateStart) {
				t.Fatal("the closed inbox accepted another mark")
			}
		})
	}
}

func TestPodUpdateStalledNoticeRetriesOnlyUnenqueuedAndNewOpenings(t *testing.T) {
	t.Parallel()
	rig := newPodUpdateRig(t, onRecord(readyWorker(claim.RoleImplementer)))
	rig.settleAll()
	enqueue := rig.s.plan.enqueue
	attempts := 0
	rig.s.plan.enqueue = func(ctx context.Context, issue string, notices ...record.OutboxPayload) (bool, error) {
		attempts++
		if attempts == 1 {
			return false, errors.New("the notice transaction was refused")
		}
		return enqueue(ctx, issue, notices...)
	}
	stall := updateStall{issue: podUpdateIssue, round: podUpdateRound, pod: podUpdatePod,
		reasons: recordedReasons(podUpdateDrift), reason: unreadPodReason, group: rig.snapshot()}
	stall.waiting = waitingOf(stall.round, stall.group)
	if rig.s.tellUpdateStalled(rig.ctx, stall) {
		t.Fatal("the refused notice enqueue was recorded as delivered")
	}
	if !rig.s.tellUpdateStalled(rig.ctx, stall) {
		t.Fatal("the refused notice enqueue was not retried")
	}
	if err := rig.sup.awaitUpdateTold(rig.ctx); err != nil {
		t.Fatal(err)
	}
	if !rig.s.tellUpdateStalled(rig.ctx, stall) || attempts != 2 {
		t.Fatalf("the successfully queued notice was repeated: attempts=%d", attempts)
	}
	token := rig.tokens[claim.RoleImplementer]
	m, _ := rig.sup.Machine(token)
	if err := m.Handle(rig.ctx, supervise.PodUpdateEnded{Claim: token, Round: podUpdateRound}); err != nil {
		t.Fatal(err)
	}
	rig.clock.advance(time.Second)
	if err := m.Handle(rig.ctx, supervise.PodUpdateOpen{Claim: token, Round: podUpdateRound, Reasons: recordedReasons(podUpdateDrift)}); err != nil {
		t.Fatal(err)
	}
	stall.group = rig.snapshot()
	if !rig.s.tellUpdateStalled(rig.ctx, stall) || attempts != 3 {
		t.Fatalf("the reused round ID's new opening was suppressed: attempts=%d", attempts)
	}
}
