package main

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

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// The answering listener owns the binding. The deleting listener's sweep finds an old consumer
// whose entry has left; a registration on the answering listener then races the sweep's delete.
// Holding the answering relay only after that registration avoids having an entry deletion cancel
// the held relay and start a replacement whose first pull could hear the consumer delete.
func TestAConsumerAnotherListenerDeletesAndCreatesAgainSendsTheNextHeartbeatToTheFullPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		run  func(*testing.T)
	}{
		{"PullWaitingAtDelete", repairRewritePullWaiting},
		{"PullAfterDeleteBeforeRepair", repairRewritePullAfterDelete},
		{"BetweenPulls", repairRewriteBetweenPulls},
		{"RepairTargetReadFails", func(t *testing.T) { repairRewriteTargetRead(t, errCausePlantedRead) }},
		{"RepairTargetReplicaFindsNoRecord", func(t *testing.T) { repairRewriteTargetRead(t, natsgo.ErrKeyNotFound) }},
		{"StopCancelHandsOver", repairRewriteStop},
		{"DeleteDeadlineHandsOver", repairRewriteDeadline},
		{"ClosedConnectionHandsOverAfterOneAttempt", repairRewriteClosed},
		{"UnchangedHeartbeatWinsFirstCAS", repairRewriteRefused},
		{"AnswerLostAfterCommit", repairRewriteLostAnswer},
		{"EntryGoneSendsNothing", repairRewriteEntryGone},
		{"RefusalsUntilContextEnds", repairRewriteRefusals},
		{"SessionReaper", func(t *testing.T) { repairRewriteCaller(t, "reaper") }},
		{"CleanStop", func(t *testing.T) { repairRewriteCaller(t, "clean stop") }},
		{"RegistrationRepairAsksForNoRewrite", repairRewriteRegistration},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			row.run(t)
		})
	}
}

// repairSweepSessions changes only the sweep's cached judgement of one session. The delete still
// confirms absence through the real session registry's leader read under the session lock.
type repairSweepSessions struct {
	sweptSessions
	sessionID string
}

func (s repairSweepSessions) Lookup(sessionID string) (session.SessionEntry, session.State) {
	if sessionID == s.sessionID {
		return session.SessionEntry{}, session.Gone
	}
	return s.sweptSessions.Lookup(sessionID)
}

type repairRewriteRow struct {
	*causeCase
	deleter     *rewriteRig
	s           *causeSession
	store       sessionStore
	clock       *clocktest.Fake
	oldStart    uint64
	before      storedEntry
	sequence    uint64
	window      *rewriteWindow
	releasePull func()
}

type repairRewriteSetup uint8

const (
	shortRepairPulls repairRewriteSetup = iota
	shortRepairPullsWithDeleteProxy
	waitingRepairPull
)

// shortenRepairPull checks the real request's normal timing before shortening the fixture's wait.
// JetStream still expires the request itself. The relay and the test wait for that actual expiry.
func shortenRepairPull(payload []byte) ([]byte, error) {
	var request map[string]json.RawMessage
	if err := json.Unmarshal(payload, &request); err != nil {
		return nil, err
	}
	if string(request["expires"]) != "30000000000" || string(request["idle_heartbeat"]) != "15000000000" {
		return nil, fmt.Errorf("production pull expiry and heartbeat = %s and %s, want 30 s and 15 s", request["expires"], request["idle_heartbeat"])
	}
	request["expires"] = json.RawMessage("2000000000")
	request["idle_heartbeat"] = json.RawMessage("500000000")
	return json.Marshal(request)
}

func newRepairRewriteRow(t *testing.T, setup repairRewriteSetup) *repairRewriteRow {
	t.Helper()
	return newRepairRewriteRowWith(t, setup, func(url string) *rewriteRig {
		return newRewriteRig(t, url, false, setup == shortRepairPullsWithDeleteProxy)
	})
}

// newRepairRewriteRowWith is newRepairRewriteRow with the deleting listener B that deleter builds
// on the server at url.
func newRepairRewriteRowWith(t *testing.T, setup repairRewriteSetup, deleter func(url string) *rewriteRig) *repairRewriteRow {
	t.Helper()
	s := newCauseSession(t, "repair-rewrite", "notifications.team.repair-rewrite")
	url := testnats.URL(t)
	var config causeRigConfig
	if setup != waitingRepairPull {
		config.deliveryURL = testnats.StartPublishRewriteRelayOn(t, url, causePullSubject(s.consumer), shortenRepairPull).URL()
	}
	c := newCauseCaseOn(t, url, config, causeInfoSubject(s.consumer))
	c.keep(t, s)
	stand := startSessionStandIn(t, c.url, s.id, answerDone)
	old := c.a.startSeq(t, s.id)
	_, acked := c.a.storeEvent(t, contracts.LegacyAgentSubject(s.id))
	stand.receive(t, 1)
	testwait.Eventually(t, "the consumer's ack floor to move before the delete", func() bool {
		info, err := c.a.consumers.Info(testwait.Context(t), s.id)
		return err == nil && info.AckFloor.Stream >= acked
	})
	b := deleter(c.url)
	fake := clocktest.New(time.Now())
	b.deps.consumers.clock = fake
	return &repairRewriteRow{causeCase: c, deleter: b, s: s, store: openSessionStore(t, c.url), clock: fake, oldStart: old}
}

// race begins one delete caller, pauses it after its real leader read found the entry gone, and
// makes A's full registration and next heartbeat before releasing the delete. In the between-pulls
// rows the hook on A is installed after its new relay is running and after the entry deletion was
// observed, so neither a cancelled old run nor its replacement can mask B's rewrite.
func (r *repairRewriteRow) race(t *testing.T, ctx context.Context, caller string, between bool, afterRegistration func()) <-chan struct{} {
	t.Helper()
	b, m := r.deleter, r.deleter.deps.consumers
	beforeDelete := newCausePause(t, r.s.id)
	b.hooks.beforeConsumerDelete.set(beforeDelete.hold)
	t.Cleanup(func() { b.hooks.beforeConsumerDelete.set(nil) })
	if caller != "reaper" && caller != "clean stop" {
		if err := b.harness.sessions.Delete(testwait.Context(t), r.s.id); err != nil {
			t.Fatalf("remove the old session entry before the sweep: %v", err)
		}
	}
	if caller == "reaper" {
		testwait.Eventually(t, "the reaper's copy to hold the session entry", func() bool {
			_, err := b.harness.sessions.Get(r.s.id)
			return err == nil
		})
		_, gone := b.harness.sessions.Windows()
		b.harness.sessionClock.Advance(gone + time.Millisecond)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		switch caller {
		case "reaper":
			b.harness.sessions.ReapSessions(ctx, session.SessionReaper{DeleteConsumer: func(call context.Context, sessionID string) {
				m.deleteConsumer(call, b.deps, sessionID, nil)
			}})
		case "clean stop":
			recorder := b.send(http.MethodDelete, "/v1/sessions/"+r.s.id, "", nil)
			if recorder.Code != http.StatusOK {
				t.Errorf("clean stop answered %d %s, want 200", recorder.Code, recorder.Body.String())
			}
			m.awaitDeletes(ctx)
		default:
			owned := &sessionRelays{}
			owned.owned.Store(true)
			sweep := &sessionConsumerSweep{delivery: m, deps: b.deps, sessions: repairSweepSessions{b.harness.sessions, r.s.id}, relays: owned, logger: b.harness.config.logger}
			sweep.pass(ctx)
		}
	}()
	if !beforeDelete.reachedBefore(t, "B's delete to follow its leader read of the absent entry", done) {
		t.Fatal("the deleting caller returned without reaching its consumer delete")
	}
	testwait.Eventually(t, "A's copy to observe the old entry's deletion", func() bool {
		_, state := r.a.harness.sessions.Lookup(r.s.id)
		return state == session.Gone
	})
	r.register(t, r.s, "A's registration between B's record read and its consumer delete", wantFullPath)
	awaitPulled(t, r.a.consumers, []string{r.s.id})
	if between {
		r.releasePull = r.holdBetweenPulls(t, r.s)
	}
	r.register(t, r.s, "A's kept heartbeat before B deletes its consumer", wantUnchangedPath)
	r.before = r.store.entry(t, r.s.id)
	r.sequence = r.store.writes(t)
	r.window = b.window(t, r.s.id)
	if afterRegistration != nil {
		afterRegistration()
	}
	beforeDelete.release()
	return done
}

func (r *repairRewriteRow) await(t *testing.T, done <-chan struct{}) {
	t.Helper()
	testwait.Receive(t, "the deleting caller to return after its repair and rewrite", done)
	r.deleter.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.deleter.deps.consumers.consumers)
}

func (r *repairRewriteRow) requireRewrite(t *testing.T, what string, least int) {
	t.Helper()
	r.store.requireRewritten(t, r.s.id, r.before, what)
	r.window.requireCounted(t, what, least)
}

// next requires the repaired consumer's actual start in both the next answer and its entry, then
// an unchanged heartbeat. The caller may have failed before recreating the consumer; that next
// full registration must create it in that case.
func (r *repairRewriteRow) next(t *testing.T, what string, pullsHeld bool) {
	t.Helper()
	answer := r.register(t, r.s, "A's heartbeat after "+what, wantFullPath)
	info, err := r.a.consumers.Info(testwait.Context(t), r.s.id)
	if err != nil {
		t.Errorf("A's next heartbeat left no consumer: %v", err)
		return
	}
	start := info.Config.OptStartSeq
	if start <= r.oldStart {
		t.Errorf("the consumer was recreated at %d, want a start past %d", start, r.oldStart)
	}
	if answer.Delivery == nil || answer.Delivery.ConsumerStart != start {
		t.Errorf("A's next heartbeat answered %s, want consumer_start %d", answer.raw, start)
	}
	entry, err := r.a.harness.sessions.Get(r.s.id)
	if err != nil || entry.ConsumerStart != start {
		t.Errorf("A's next heartbeat stored consumer_start %d (%v), want %d", entry.ConsumerStart, err, start)
	}
	if !pullsHeld {
		awaitPulled(t, r.a.consumers, []string{r.s.id})
	}
	r.register(t, r.s, "A's heartbeat after that full registration", wantUnchangedPath)
}

const repairPullEnded = "session relay pull ended; restarting at the ack floor"

func repairRewritePullWaiting(t *testing.T) {
	r := newRepairRewriteRow(t, waitingRepairPull)
	between := newCausePause(t, r.s.id)
	r.deleter.hooks.beforeDeleteRepair.set(between.hold)
	before := r.a.logCount(repairPullEnded, r.s.id)
	done := r.race(t, testwait.Context(t), "sweep", false, func() { awaitPulled(t, r.a.consumers, []string{r.s.id}) })
	if !between.reachedBefore(t, "B to delete the consumer while A has a pull waiting", done) {
		t.Fatal("the delete did not reach the repair")
	}
	awaitCauseLog(t, r.a, r.s, repairPullEnded, before)
	lines := edgeSessionLogLines(r.a.harness.logs.String(), "WARN", repairPullEnded, r.s.id)
	if got, _ := lines[len(lines)-1]["error"].(string); !strings.Contains(got, "409 Consumer Deleted") {
		t.Errorf("the waiting pull ended with %q, want the server's 409 Consumer Deleted", got)
	}
	between.release()
	r.await(t, done)
	// Wait until A has finished its reaction: its replacement pull, or a restart that found the
	// consumer missing and paused. Both precede the next heartbeat being measured.
	testwait.Eventually(t, "A's relay to finish reacting to the consumer delete", func() bool {
		info, err := r.a.consumers.Info(testwait.Context(t), r.s.id)
		return err == nil && info.NumWaiting > 0 || r.a.logCount(causeRelayPausedNoConsumer, r.s.id) > 0
	})
	r.window.requireCounted(t, "a delete while A's pull waited", 1)
	r.next(t, "a delete that answered its waiting pull", false)
}

func repairRewritePullAfterDelete(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	between := newCausePause(t, r.s.id)
	r.deleter.hooks.beforeDeleteRepair.set(between.hold)
	before := r.a.logCount(repairPullEnded, r.s.id)
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	if !between.reachedBefore(t, "B to stand between its delete and repair", done) {
		t.Fatal("the delete did not reach the repair")
	}
	r.releasePull()
	awaitCauseLog(t, r.a, r.s, repairPullEnded, before)
	lines := edgeSessionLogLines(r.a.harness.logs.String(), "WARN", repairPullEnded, r.s.id)
	if got, _ := lines[len(lines)-1]["error"].(string); !strings.Contains(got, bus.ErrSessionConsumerNotFound.Error()) {
		t.Errorf("the pull sent after the delete ended with %q, want the missing-consumer error produced by a 503", got)
	}
	// Keep the consumer absent until the relay's retry has found it gone, rather than racing
	// that retry against B's repair.
	awaitCauseLog(t, r.a, r.s, causeRelayPausedNoConsumer, 0)
	between.release()
	r.await(t, done)
	r.window.requireCounted(t, "a pull after delete and before repair", 1)
	r.next(t, "a pull sent while the consumer was gone", false)
}

func repairRewriteBetweenPulls(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	r.await(t, done)
	r.requireRewrite(t, "B's fault-free repair between A's pulls", 1)
	if writes := r.store.writes(t) - r.sequence; writes != 1 {
		t.Errorf("the fault-free repair stored %d session-bucket messages, want 1 unchanged rewrite", writes)
	}
	if after := r.store.entry(t, r.s.id); after.revision != r.before.revision+1 {
		t.Errorf("the fault-free rewrite moved the entry from revision %d to %d, want exactly one", r.before.revision, after.revision)
	}
	if sent, outcomes := r.window.sent(); sent != 1 || outcomes["answered"] != 1 {
		t.Errorf("the fault-free rewrite sent %d attempts ending %v, want one answered attempt", sent, outcomes)
	}
	r.next(t, "B's repair between pulls", true)
}

func repairRewriteTargetRead(t *testing.T, fault error) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	var armed, taken atomic.Bool
	r.deleter.sends.read = func(key string) error {
		if key == r.s.id && armed.CompareAndSwap(true, false) {
			taken.Store(true)
			return fault
		}
		return nil
	}
	r.deleter.hooks.beforeDeleteRepair.set(func(string) { armed.Store(true) })
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	r.await(t, done)
	if !taken.Load() {
		t.Fatal("the repair did not meet the planted target-read failure")
	}
	if !errors.Is(fault, natsgo.ErrKeyNotFound) {
		requireCauseLogged(t, r.deleter.causeRig, r.s, causeRepairReadFailed, 0)
	}
	if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); !errors.Is(err, bus.ErrSessionConsumerNotFound) {
		t.Errorf("the failed target read left consumer info error %v, want no consumer before A's heartbeat", err)
	}
	r.requireRewrite(t, "the repair whose target read answered "+fault.Error(), 1)
	r.next(t, "a repair that built no target", true)
}

// The freeze is after a settled repair's fence, not in the fence: only the delete's own first
// rewrite can be handed over here, so an unconfirmed fence cannot hide a broken handoff.
func repairRewriteStop(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPullsWithDeleteProxy)
	fence := newCausePause(t, r.s.id)
	r.deleter.hooks.afterDeleteRepairFence.set(fence.hold)
	passCtx, cancelPass := context.WithCancel(context.Background())
	defer cancelPass()
	done := r.race(t, passCtx, "sweep", true, nil)
	if !fence.reachedBefore(t, "the settled repair to end before the first rewrite", done) {
		t.Fatal("the repair did not reach the fence-end hook")
	}
	if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); err != nil {
		t.Fatalf("the repair had not recreated the consumer before the freeze: %v", err)
	}
	if r.deleter.logCount(causeFilterUnjudged, r.s.id) != 0 || r.deleter.logCount(fenceExhaustionLine, r.s.id) != 0 {
		t.Fatal("the repair fence was not settled before the freeze")
	}
	// The repair has made its last consumer call. Fence it before the ordered stop drains B.
	r.wire.syncConsumer(t, r.deleter.deps.consumers.consumers)
	sentBefore := r.deleter.harness.client.Conn.Stats().OutMsgs
	r.deleter.client.Freeze()
	server := httptest.NewServer(r.deleter.mux)
	t.Cleanup(server.Close)
	cancelled, stopped := make(chan struct{}), make(chan struct{})
	var once sync.Once
	loops := listenerLoops{stop: func() { cancelPass(); once.Do(func() { close(cancelled) }) }, kvLoopsDone: []<-chan struct{}{done}}
	fence.release()
	r.awaitFirstRead(t, done, sentBefore)
	go func() {
		defer close(stopped)
		stopListener(r.deleter.harness.config.logger, r.deleter.parts(server.Config), loops)
	}()
	testwait.Receive(t, "the ordered stop to cancel the key-value pass", cancelled)
	testwait.Receive(t, "the cancelled delete attempt to return and hand over its rewrite", done)
	// The delivery clock has not moved: its own five-second deadline did not end the attempt.
	r.deleter.client.Restore()
	testwait.Receive(t, "B's ordered stop to finish after the handed-over rewrite", stopped)
	r.requireRewrite(t, "the rewrite handed over on the key-value pass's cancel", 1)
	if n := r.deleter.warned(rewriteStoppedLine, r.s.id); n != 0 {
		t.Errorf("the stop ended %d unfinished rewrites of %s, want the handoff to finish before the main client drained", n, r.s.id)
	}
	r.next(t, "B's stop-cancel handoff", true)
}

func repairRewriteDeadline(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPullsWithDeleteProxy)
	fence := newCausePause(t, r.s.id)
	r.deleter.hooks.afterDeleteRepairFence.set(fence.hold)
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	if !fence.reachedBefore(t, "the settled repair to end before the first rewrite", done) {
		t.Fatal("the repair did not reach the fence-end hook")
	}
	if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); err != nil {
		t.Fatalf("the repair had not recreated the consumer before the freeze: %v", err)
	}
	if r.deleter.logCount(causeFilterUnjudged, r.s.id) != 0 || r.deleter.logCount(fenceExhaustionLine, r.s.id) != 0 {
		t.Fatal("the repair fence was not settled before the freeze")
	}
	sentBefore := r.deleter.harness.client.Conn.Stats().OutMsgs
	r.deleter.client.Freeze()
	deadline := r.clock.Now().Add(sessionConsumerCallTimeout)
	fence.release()
	r.awaitFirstRead(t, done, sentBefore)
	// No stop is called: only the delete's own fake five-second budget ends this attempt.
	r.clock.Set(deadline.Add(time.Millisecond))
	testwait.Receive(t, "the delete's deadline to end its attempt and hand over the rewrite", done)
	r.deleter.client.Restore()
	r.deleter.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.deleter.deps.consumers.consumers)
	r.requireRewrite(t, "the rewrite handed over at the delete's deadline", 1)
	r.next(t, "B's delete-deadline handoff", true)
}

// A delete whose rewrite fails because the connection is closed hands the rewrite to the pending
// rewrites after that one attempt (rewriteAfterDelete), where trying again at once would spin until
// the delete's budget ended, writing a line for each attempt. The close comes after a settled
// repair's fence, as the deadline row's freeze does, so the delete's own first rewrite is the first
// call made on the closed connection; it is a close and not a freeze, since a closed connection
// fails each call at once with nats.ErrConnectionClosed, the error the rule reads. The delete runs
// on a context of the row's own and the delivery's clock does not move, so neither the delete's
// budget nor the test's bound ends its loop. The wait ends at the delete's return, or at a third
// failed attempt's line, which only a delete that tries the closed connection again can write: a
// build without the rule fails there by name, and the deferred cancel of the row's context ends its
// loop, where the loop would otherwise spin until the test binary's deadline and could exhaust the
// runner's memory before failing. The rig's rewrites wait on the real clock (wireSessionRewrites),
// and the row moves them onto its fake, which it never moves, so the pending rewrite's own first
// attempt, which fails on the same connection, parks in its backoff: the session then has two
// failed attempts' lines, the delete's one and the pending rewrite's first, and a reading taken
// while that backoff is still armed cannot race a third. The row ends that rewrite itself with an
// await whose context has already ended, since the cleanup's stopping would end the backoff and try
// it again with no wait until its context ended, and it calls nothing else that needs the closed
// connection.
func repairRewriteClosed(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	rewrites := r.deleter.rewrites
	rewrites.clock = r.clock
	fence := newCausePause(t, r.s.id)
	r.deleter.hooks.afterDeleteRepairFence.set(fence.hold)
	passCtx, cancelPass := context.WithCancel(context.Background())
	defer cancelPass()
	done := r.race(t, passCtx, "sweep", true, nil)
	if !fence.reachedBefore(t, "the settled repair to end before the first rewrite", done) {
		t.Fatal("the repair did not reach the fence-end hook")
	}
	if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); err != nil {
		t.Fatalf("the repair had not recreated the consumer before the close: %v", err)
	}
	if r.deleter.logCount(causeFilterUnjudged, r.s.id) != 0 || r.deleter.logCount(fenceExhaustionLine, r.s.id) != 0 {
		t.Fatal("the repair fence was not settled before the close")
	}
	r.deleter.harness.client.Close()
	fence.release()
	attempts := testwait.Until(t, "the delete's rewrite on the closed connection to hand over and the delete to return", func() (int, bool) {
		select {
		case <-done:
			return 0, true
		default:
		}
		n := r.deleter.logCount(sessionRewriteRetryLine, r.s.id)
		return n, n > 2
	})
	if attempts > 2 {
		t.Fatalf("the delete's rewrite wrote %d lines %q naming %s before the delete returned, want at most 2: it tried the closed connection again instead of handing the rewrite over", attempts, sessionRewriteRetryLine, r.s.id)
	}
	rewrites.mu.Lock()
	_, pending := rewrites.pending[r.s.id]
	rewrites.mu.Unlock()
	if !pending {
		t.Fatalf("the delete returned with no rewrite of %s pending, want its rewrite on the closed connection handed over", r.s.id)
	}
	backoff := r.clock.Now().Add(rewriteFirstWait)
	r.clock.AwaitArmedAt(t, "the pending rewrite's backoff after its own first attempt failed on the closed connection", backoff)
	if n := r.deleter.logCount(sessionRewriteRetryLine, r.s.id); n != 2 {
		t.Errorf("%d lines %q name %s once the pending rewrite parked, want 2: the delete's one attempt and the pending rewrite's first", n, sessionRewriteRetryLine, r.s.id)
	}
	if !slices.ContainsFunc(r.clock.Armed(), backoff.Equal) {
		t.Errorf("the pending rewrite's backoff to %v left the armed timers %v though the clock stands at %v", backoff, r.clock.Armed(), r.clock.Now())
	}
	if n := r.deleter.logCount(sessionRewriteRetryLine, r.s.id); n != 2 {
		t.Errorf("%d lines %q name %s while the pending rewrite's backoff stands, want still 2", n, sessionRewriteRetryLine, r.s.id)
	}
	ended, end := context.WithCancel(context.Background())
	end()
	rewrites.await(ended)
	if n := r.deleter.logCount(sessionRewriteStoppedLine, r.s.id); n != 1 {
		t.Errorf("the ended await wrote %d lines %q naming %s, want 1 for the pending rewrite it ended", n, sessionRewriteStoppedLine, r.s.id)
	}
}

// The frozen client still counts messages nats.go publishes into its socket. The read request
// must be in flight before the row ends the delete's context; done also ends the wait at a build
// that makes no rewrite, so that build fails this assertion rather than hanging in fixture setup.
func (r *repairRewriteRow) awaitFirstRead(t *testing.T, done <-chan struct{}, before uint64) {
	t.Helper()
	sent := false
	testwait.Until(t, "the delete's first rewrite leader read to be in flight", func() (uint64, bool) {
		after := r.deleter.harness.client.Conn.Stats().OutMsgs
		if after > before {
			sent = true
			return after, true
		}
		select {
		case <-done:
			return after, true
		default:
			return after, false
		}
	})
	if !sent {
		t.Error("the delete returned without sending its first rewrite leader read")
	}
}

func repairRewriteRefused(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	cas := newCausePause(t, r.s.id)
	var first atomic.Bool
	r.deleter.sends.beforeUpdate = func(key string) {
		if key == r.s.id && first.CompareAndSwap(false, true) {
			cas.hold(key)
		}
	}
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	if cas.reachedBefore(t, "B's first rewrite compare-and-swap", done) {
		r.wire.syncConsumer(t, r.deleter.deps.consumers.consumers)
		r.register(t, r.s, "A's unchanged heartbeat that wins B's first compare-and-swap", wantUnchangedPath)
		cas.release()
	} else {
		t.Error("B sent no rewrite for A's unchanged heartbeat to refuse")
	}
	r.await(t, done)
	sent, outcomes := r.window.sent()
	requireOutcomes(t, "the rewrite whose first compare-and-swap A won", sent, outcomes, map[string]int{"refused": 1, "answered": 1})
	r.window.requireCounted(t, "the refused rewrite and retry", 2)
	if stored := r.store.writes(t) - r.sequence; stored != 2 {
		t.Errorf("A's heartbeat and B's retry stored %d messages, want 2; the refused attempt must store none", stored)
	}
	r.next(t, "B's refused compare-and-swap and retry", true)
}

func repairRewriteLostAnswer(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	var lost atomic.Bool
	r.deleter.sends.answer = func(write observedBucketWrite) error {
		if write.kind == "Update" && write.key == r.s.id && lost.CompareAndSwap(false, true) {
			return natsgo.ErrTimeout
		}
		return nil
	}
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	r.await(t, done)
	sent, outcomes := r.window.sent()
	requireOutcomes(t, "the rewrite with its first answer lost after commit", sent, outcomes, map[string]int{"lost": 1, "answered": 1})
	r.requireRewrite(t, "the rewrite with its first answer lost after commit", 2)
	if stored := r.store.writes(t) - r.sequence; stored != 2 {
		t.Errorf("the committed write with its answer lost and its retry stored %d messages, want 2", stored)
	}
	r.next(t, "B's lost answer and retry", true)
}

func repairRewriteEntryGone(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	fence := newCausePause(t, r.s.id)
	r.deleter.hooks.afterDeleteRepairFence.set(fence.hold)
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	if !fence.reachedBefore(t, "the repair fence before the entry is removed", done) {
		t.Fatal("the repair did not reach its fence end")
	}
	if err := r.store.kv.Delete(r.s.id); err != nil {
		t.Fatalf("remove the entry before the rewrite: %v", err)
	}
	before := r.store.writes(t)
	fence.release()
	r.await(t, done)
	sent, outcomes := r.window.sent()
	requireOutcomes(t, "the entry-gone rewrite", sent, outcomes, map[string]int{})
	r.window.requireCounted(t, "the entry-gone rewrite", 0)
	if stored := r.store.writes(t) - before; stored != 0 {
		t.Errorf("the entry-gone rewrite stored %d messages, want none", stored)
	}
}

func repairRewriteRefusals(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	var refuse atomic.Bool
	refuse.Store(true)
	var attempts atomic.Int32
	r.deleter.sends.beforeUpdate = func(key string) {
		if key != r.s.id || !refuse.Load() {
			return
		}
		if err := putStoredAgain(r.store.kv, key); err != nil {
			t.Errorf("move the entry under B's compare-and-swap: %v", err)
			return
		}
		if attempts.Add(1) == 3 {
			r.clock.Advance(sessionConsumerCallTimeout + time.Millisecond)
		}
	}
	var warningsBefore int
	r.deleter.hooks.afterDeleteRepairFence.set(func(string) {
		warningsBefore = len(edgeSessionLogLines(r.deleter.harness.logs.String(), "WARN", "", r.s.id))
	})
	done := r.race(t, testwait.Context(t), "sweep", true, nil)
	testwait.Receive(t, "the repeatedly refused delete rewrite to reach its context end", done)
	refuse.Store(false)
	r.deleter.rewrites.stopping()
	r.deleter.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.deleter.deps.consumers.consumers)
	_, outcomes := r.window.sent()
	if outcomes["refused"] < 2 {
		t.Errorf("the rewrite loop had %d refused compare-and-swaps, want repeated refusals before its context ended", outcomes["refused"])
	}
	warnings := edgeSessionLogLines(r.deleter.harness.logs.String(), "WARN", "", r.s.id)[warningsBefore:]
	var rewriteWarnings int
	for _, line := range warnings {
		if message, _ := line["msg"].(string); strings.Contains(message, "rewrite") {
			rewriteWarnings++
		}
	}
	if rewriteWarnings < outcomes["refused"] || rewriteWarnings == 0 {
		t.Errorf("%d failed attempts wrote %d WARN lines about the rewrite naming %s, want a line for every failed attempt", outcomes["refused"], rewriteWarnings, r.s.id)
	}
	r.window.requireCounted(t, "rewrites refused until the delete context ended", 3)
	r.next(t, "B's repeated refusals and context handoff", true)
}

func repairRewriteCaller(t *testing.T, caller string) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	done := r.race(t, testwait.Context(t), caller, true, nil)
	r.await(t, done)
	r.requireRewrite(t, "the repair through the "+caller, 1)
	r.next(t, "the repair through the "+caller, true)
}

func repairRewriteRegistration(t *testing.T) {
	r := newRepairRewriteRow(t, shortRepairPulls)
	// Keep A between pulls without an entry deletion: B's registration itself moves the entry
	// revision, so its repair has no cause to ask for an unchanged rewrite.
	r.releasePull = r.holdBetweenPulls(t, r.s)
	var once sync.Once
	var w *rewriteWindow
	var before storedEntry
	var sequence uint64
	r.deleter.hooks.afterRepairPlan.set(func(string) {
		once.Do(func() {
			if err := r.store.js.DeleteConsumer(bus.Stream, r.s.consumer); err != nil {
				t.Errorf("delete the consumer under B's registration repair: %v", err)
				return
			}
			before = r.store.entry(t, r.s.id)
			sequence = r.store.writes(t)
			w = r.deleter.window(t, r.s.id)
		})
	})
	// Served on the test goroutine, including the repair hook.
	r.deleter.postOK(t, "/v1/interests/subscribe", r.s.encoded(t, r.s.body))
	r.deleter.hooks.afterRepairPlan.set(nil)
	if w == nil {
		t.Fatal("B's registration did not reach the consumer repair")
	}
	r.deleter.rewrites.await(testwait.Context(t))
	r.wire.syncConsumer(t, r.deleter.deps.consumers.consumers)
	sent, outcomes := w.sent()
	requireOutcomes(t, "the registration repair", sent, outcomes, map[string]int{})
	w.requireCounted(t, "the registration repair", 0)
	after := r.store.entry(t, r.s.id)
	if after.revision != before.revision || r.store.writes(t) != sequence {
		t.Errorf("the registration repair rewrote its entry from revision %d to %d; the registration's own write had already moved it", before.revision, after.revision)
	}
	r.next(t, fmt.Sprintf("B's registration repair at entry revision %d", before.revision), true)
}
