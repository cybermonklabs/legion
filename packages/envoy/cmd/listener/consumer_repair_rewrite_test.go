package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testwait"
)

<<<<<<< ours
||||||| base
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

=======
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

>>>>>>> theirs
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
