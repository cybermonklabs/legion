package main

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireLockLetGoWhileDown requires sessionID's lock to have no user within lockLetGoBound of
// from, and another caller to take it within bus.ConnLockWait once it has none, with conn, the
// connection the row cut, still down.
func requireLockLetGoWhileDown(t *testing.T, locks *sessionLocks, conn cutConnection, sessionID string, from time.Time) {
	t.Helper()
	for users := lockUsers(locks, sessionID); users != 0; users = lockUsers(locks, sessionID) {
		if time.Since(from) > lockLetGoBound {
			t.Fatalf("%d callers still held or waited for %s's lock %s after the main connection was cut, past %s: the caller waits for the connection with the lock held",
				users, sessionID, time.Since(from).Round(time.Millisecond), lockLetGoBound)
		}
		time.Sleep(time.Millisecond)
	}
	taken := make(chan error, 1)
	go func() {
		ctx, cancel := context.WithTimeout(context.Background(), bus.ConnLockWait)
		defer cancel()
		other, err := locks.lockWithin(ctx, sessionID)
		if err == nil {
			other()
		}
		taken <- err
	}()
	if err := testwait.Receive(t, "another caller's take of the session's lock", taken); err != nil {
		t.Fatalf("another caller could not take %s's lock within bus.ConnLockWait (%s) once the caller had let it go: %v", sessionID, bus.ConnLockWait, err)
	}
	if conn.Connected() {
		t.Fatal("the cut connection read up again while the hold still refused every reconnect, so the row cannot tell a lock let go from a connection back")
	}
}

// A delete's rewrite of a session's entry after its repair created the consumer again
// (rewriteAfterDelete), made under the session's lock, that loses the listener's main connection
// lets the lock go at once and hands the rewrite to the pending rewrites (sessionRewrites), which
// write the entry back once the connection is back, and the listener that answers the session
// registers it in full at its next heartbeat. Its attempts are made under the lock's mark
// (bus.WithLockHeld), and any loss, sent or unsent, goes to the pending rewrites:
//   - made while the connection is down: the attempt sends nothing and answers the loss at once;
//   - whose compare-and-swap's reply the drop lost: the attempt answers the loss at the drop.
//
// The deleting listener's main client connects through a hold, which cuts the connection once the
// repair's fence has ended (the first subtest) or once it has withheld the reply to the rewrite's
// compare-and-swap (the second), and refuses every reconnect until the lock has been let go and
// taken by another caller. The delete's budget runs on a clock the row never moves.
//
// The control is rewriteAfterDelete as main had it: its attempts under the delete's unmarked
// context, made again at once after a loss. The attempt after the cut waits for the connection
// with the lock held, and each subtest fails at its check that the lock was let go.
func deletesRewriteLetsTheSessionLockGoAndLandsOnceBack(t *testing.T) {
	for _, row := range []struct {
		name string
		sent bool
	}{
		{"made while the connection is down", false},
		{"whose reply the drop lost", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			var hold *testnats.ReplyHold
			r := newRepairRewriteRowWith(t, shortRepairPulls, func(url string) *rewriteRig {
				hold = testnats.StartReplyHold(t, url)
				return newRewriteRigWith(t, url, false, false, causeRigConfig{clientURL: hold.URL(), clientOptions: []bus.ConnectOption{bus.WithPromptReconnect()}})
			})
			t.Cleanup(hold.Restore)
			fence := newCausePause(t, r.s.id)
			r.deleter.hooks.afterDeleteRepairFence.set(fence.hold)
			done := r.race(t, testwait.Context(t), "sweep", true, nil)
			if !fence.reachedBefore(t, "the settled repair to end before the delete's rewrite", done) {
				t.Fatal("the repair did not reach the fence-end hook")
			}
			if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); err != nil {
				t.Fatalf("the repair had not created the consumer again before the cut: %v", err)
			}
			client := r.deleter.harness.client
			if row.sent {
				held := hold.Hold("$KV." + bus.SessionBucket + "." + r.s.id)
				fence.release()
				testwait.Receive(t, "the hold to withhold the reply to the delete's rewrite", held.Withheld())
				cutMainConnection(t, hold, client)
			} else {
				cutMainConnection(t, hold, client)
				fence.release()
			}
			requireLockLetGoWhileDown(t, &r.deleter.deps.consumers.locks, client, r.s.id, time.Now())
			testwait.Receive(t, "the delete to return once it handed its rewrite over", done)
			hold.Restore()
			r.deleter.rewrites.await(testwait.Context(t))
			r.wire.syncConsumer(t, r.deleter.deps.consumers.consumers)
			least := 1
			if row.sent {
				least = 2
			}
			r.requireRewrite(t, "the rewrite handed over at the loss of the main connection", least)
			r.next(t, "B's rewrite handed over at the loss of its main connection", true)
		})
	}
}

// A heartbeat on the unchanged path (registerUnchanged) whose entry write, made under the session's
// lock, loses the listener's main connection lets the lock go at once and takes the full path in
// the same request, which waits for the connection holding nothing and is answered 200 once the
// connection is back, within the registration's budget. The calls under the lock are made under
// its mark (bus.WithLockHeld), and any loss, sent or unsent, takes the full path:
//   - made while the connection is down: the row holds the session's lock while the heartbeat waits
//     for it, past its admission, cuts the connection and lets the lock go, so the entry write
//     sends nothing and answers the loss at once;
//   - whose reply the drop lost: the hold withholds the reply to the entry write and then cuts the
//     connection, so the write answers the loss at the drop, and the full path's write is counted
//     beside it.
//
// The listener's main client connects through the hold, which refuses every reconnect until the
// lock has been let go and taken by another caller.
//
// The control is registerUnchanged as main had it: its calls under the route's unmarked context,
// and an entry write's loss answered 503. The write made while the connection is down waits for
// it with the lock held, and the first subtest fails at its check that the lock was let go; the
// write whose reply the drop lost is answered 503, and the second fails at its check of the answer.
func unchangedHeartbeatLetsTheSessionLockGoAndRegistersInFull(t *testing.T) {
	for _, row := range []struct {
		name string
		sent bool
	}{
		{"made while the connection is down", false},
		{"whose reply the drop lost", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			url := testnats.URL(t)
			hold := testnats.StartReplyHold(t, url)
			t.Cleanup(hold.Restore)
			s := newCauseSession(t, "unchanged-lost", "notifications.team.unchanged-lost")
			c := newCauseCaseOn(t, url, causeRigConfig{clientURL: hold.URL(), clientOptions: []bus.ConnectOption{bus.WithPromptReconnect()}}, causeInfoSubject(s.consumer))
			c.keep(t, s)
			locks := &c.a.deps.consumers.locks
			client := c.a.harness.client
			fullBefore, unchangedBefore := registrationsOn(t, c.a.met)
			encoded := s.encoded(t, s.body)
			answer := make(chan *httptest.ResponseRecorder, 1)
			if row.sent {
				held := hold.Hold("$KV." + bus.SessionBucket + "." + s.id)
				go func() { answer <- c.a.send(http.MethodPost, "/v1/interests/subscribe", encoded, s.caller) }()
				testwait.Receive(t, "the hold to withhold the reply to the heartbeat's entry write", held.Withheld())
				cutMainConnection(t, hold, client)
			} else {
				unlock := locks.lock(s.id)
				go func() { answer <- c.a.send(http.MethodPost, "/v1/interests/subscribe", encoded, s.caller) }()
				awaitLockUsers(t, locks, s.id, 2)
				cutMainConnection(t, hold, client)
				unlock()
			}
			requireLockLetGoWhileDown(t, locks, client, s.id, time.Now())
			hold.Restore()
			recorder := testwait.Receive(t, "the heartbeat's answer once the connection was back", answer)
			if recorder.Code != http.StatusOK {
				t.Fatalf("the heartbeat whose entry write lost the main connection answered %d %s, want 200 from the full path once the connection was back", recorder.Code, recorder.Body.String())
			}
			fullAfter, unchangedAfter := registrationsOn(t, c.a.met)
			wantUnchanged := unchangedBefore
			if row.sent {
				wantUnchanged++
			}
			if fullAfter != fullBefore+1 || unchangedAfter != wantUnchanged {
				t.Fatalf("the heartbeat counted full %d -> %d and unchanged %d -> %d, want one full registration and an unchanged one only for a write that was sent", fullBefore, fullAfter, unchangedBefore, unchangedAfter)
			}
		})
	}
}
