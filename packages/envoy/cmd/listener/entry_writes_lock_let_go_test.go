package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/session"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// requireLockLetGoWhileDown takes sessionID's lock, waiting for whatever holds it to let it go
// with no bound but the test's give-up, and gives it back. It fails the test where the lock is
// still held at the give-up, or let go only once the give-up had come (tookAtTheGiveUp), or where
// conn, the connection the row cut, reads up again while the hold still refuses every reconnect,
// so a lock the row took is one let go while the connection was down.
func requireLockLetGoWhileDown(t *testing.T, locks *sessionLocks, conn cutConnection, sessionID string) {
	t.Helper()
	ctx := testwait.Context(t)
	unlock, err := locks.lockWithin(ctx, sessionID)
	if err == nil {
		unlock()
	}
	if err != nil || tookAtTheGiveUp(t, ctx) {
		t.Fatalf("%s's lock was not let go while the main connection was down, before the test's give-up (%v): the caller waits for the connection with the lock held", sessionID, err)
	}
	if conn.Connected() {
		t.Fatal("the cut connection read up again while the hold still refused every reconnect, so the row cannot tell a lock let go from a connection back")
	}
}

// tookAtTheGiveUp reports whether a take made under ctx, the test's give-up (testwait.Context),
// returned no sooner than that give-up on the waits' clock, or once the test had failed: what held
// the lock or the guard let it go only because a wait of its own ended at the same give-up, or
// because a clock held to the give-up moved its bounds there, failing the test first
// (heldToTheGiveUpOn).
func tookAtTheGiveUp(t *testing.T, ctx context.Context) bool {
	giveUp, bounded := ctx.Deadline()
	return t.Failed() || bounded && !testwait.Now().Before(giveUp)
}

// leaderReadArms is a bucket's legacy handle whose leader reads (bus.LeaderReads) reads answers,
// and whose first such read of key to answer once armed is set arms next.
type leaderReadArms struct {
	natsgo.KeyValue
	reads       bus.KeyValue
	key         string
	armed, next *atomic.Bool
}

func (h leaderReadArms) NewestFromLeader(ctx context.Context, key string) (natsgo.KeyValueEntry, error) {
	entry, err := h.reads.NewestFromLeader(ctx, key)
	if err == nil && key == h.key && h.armed.CompareAndSwap(true, false) {
		h.next.Store(true)
	}
	return entry, err
}

// cutAtTheWriteAfterLeaderRead swaps sessions' bucket handle for one that runs cut at the first
// read of the handle's connection after the first leader read of sessionID that answers once arm
// has been called. A write of the entry is fenced on the revision such a read found, and
// bus.BoundedOn reads the connection before it waits for it and sends the write, so cut takes the
// connection down at the write, after the read before it answered. The channel carries cut's
// answer, which it gives on the goroutine of the write it cuts.
func cutAtTheWriteAfterLeaderRead(t *testing.T, delivery *sessionDelivery, sessions *session.SessionRegistry, sessionID string, cut func() error) (arm func(), cutAnswered <-chan error) {
	t.Helper()
	var armed, atWrite atomic.Bool
	answered := make(chan error, 1)
	swapSessionHandle(t, delivery, sessions, func(old bus.KeyValue) bus.KeyValue {
		return bus.NewKeyValue(leaderReadArms{KeyValue: old.Legacy(), reads: old, key: sessionID, armed: &armed, next: &atWrite}, old.WatchHandle(),
			cutOnConnStreams{JetStream: old.Streams(), armed: &atWrite, cut: func() { answered <- cut() }})
	})
	return func() { armed.Store(true) }, answered
}

// A delete's rewrite of a session's entry after its repair created the consumer again
// (rewriteAfterDelete), made under the session's lock, that loses the listener's main connection
// lets the lock go at once and hands the rewrite to the pending rewrites (sessionRewrites), which
// write the entry back once the connection is back, and the listener that answers the session
// registers it in full at its next heartbeat. Its attempts are made under the lock's mark
// (bus.WithLockHeld), and any loss, sent or unsent, goes to the pending rewrites:
//   - made while the connection is down: the hold cuts the connection at the attempt's
//     compare-and-swap (bucketWriteProbe.beforeUpdate), once its leader read has answered, so the
//     compare-and-swap meets the connection down and answers at once that it went unanswered;
//   - whose compare-and-swap's reply the drop lost: the attempt answers the loss at the drop.
//
// Each subtest reads the attempt's line to see that it was the compare-and-swap that went
// unanswered and not its leader read. The deleting listener's main client connects through a hold,
// which cuts the connection at the rewrite's compare-and-swap (the first subtest) or once it has
// withheld the reply to it (the second), and refuses every reconnect until another caller has
// taken the lock.
// The delete's budget runs on a clock the row never moves.
//
// The control is rewriteAfterDelete as main had it: its attempts under the delete's unmarked
// context, made again at once after a loss. The attempt after the cut waits for the connection
// with the lock held for as long as the delete's budget, which never ends, and each subtest fails
// at its take of the lock, at the test's give-up.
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
			client := r.deleter.harness.client
			var atWrite atomic.Bool
			cut := make(chan error, 1)
			r.deleter.sends.beforeUpdate = func(key string) {
				if key == r.s.id && atWrite.CompareAndSwap(true, false) {
					hold.Cut()
					cut <- testwait.InHelper("the delete's rewrite", "the deleting listener's main connection to read down once the hub was cut", func() bool { return !client.Connected() })
				}
			}
			fence := newCausePause(t, r.s.id)
			r.deleter.hooks.afterDeleteRepairFence.set(fence.hold)
			done := r.race(t, testwait.Context(t), "sweep", true, nil)
			if !fence.reachedBefore(t, "the settled repair to end before the delete's rewrite", done) {
				t.Fatal("the repair did not reach the fence-end hook")
			}
			if _, err := r.a.consumers.Info(testwait.Context(t), r.s.id); err != nil {
				t.Fatalf("the repair had not created the consumer again before the cut: %v", err)
			}
			if row.sent {
				held := hold.Hold("$KV." + bus.SessionBucket + "." + r.s.id)
				fence.release()
				testwait.Receive(t, "the hold to withhold the reply to the delete's rewrite", held.Withheld())
				cutMainConnection(t, hold, client)
			} else {
				atWrite.Store(true)
				fence.release()
				if err := testwait.Receive(t, "the cut at the delete's rewrite's compare-and-swap, once its leader read answered", cut); err != nil {
					t.Fatal(err)
				}
			}
			requireLockLetGoWhileDown(t, &r.deleter.deps.consumers.locks, client, r.s.id)
			testwait.Receive(t, "the delete to return once it handed its rewrite over", done)
			lines := edgeSessionLogLines(r.deleter.harness.logs.String(), "WARN", sessionRewriteRetryLine, r.s.id)
			if len(lines) == 0 {
				t.Fatalf("the delete's rewrite logged no %q line naming %s", sessionRewriteRetryLine, r.s.id)
			}
			if text := fmt.Sprint(lines[0]["error"]); lines[0]["outcome"] != rewriteFailure(session.RewriteAnswerLost) || !strings.HasPrefix(text, "write session "+r.s.id+" back unchanged") ||
				!(strings.Contains(text, bus.ErrRequestLostWithConnection.Error()) || strings.Contains(text, bus.ErrReconnecting.Error())) {
				t.Fatalf("the delete's rewrite logged %v first, want its compare-and-swap unanswered, after its leader read answered", lines[0])
			}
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
// The listener's main client connects through the hold, which refuses every reconnect until
// another caller has taken the lock. The routes' bounds are held until the test's give-up
// (newCauseRig).
//
// The control is registerUnchanged as main had it: its calls under the route's unmarked context,
// and an entry write's loss answered 503. The write made while the connection is down waits for
// it with the lock held for as long as the route's budget, and the first subtest fails at its
// take of the lock, at the test's give-up; the write whose reply the drop lost is answered 503,
// and the second fails at its check of the answer.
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
			requireLockLetGoWhileDown(t, locks, client, s.id)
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
