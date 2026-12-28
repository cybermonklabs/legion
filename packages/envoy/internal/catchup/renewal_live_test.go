//go:build natslive

package catchup_test

import (
	"cmp"
	"encoding/base64"
	"fmt"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

const (
	renewalIsDue = 6 * time.Minute
	renewLimit   = 10 * time.Second
	renewAgain   = 5 * time.Second
	overlap      = time.Second
)

func tokenThatEnds(at time.Time) string {
	part := func(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }
	return part(`{"alg":"none"}`) + "." + part(fmt.Sprintf(`{"sub":"catchup","exp":%d}`, at.Unix())) + ".x"
}

func (r *replica) awaitClosed(t *testing.T, connections int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the replica to have closed %d connections", connections), func() (int, bool) {
		closed := strings.Count(r.logs.String(), "envoy nats connection closed")
		return closed, closed == connections
	})
}

func (r *replica) endOverlap(t *testing.T) {
	t.Helper()
	r.clock.AwaitArmedWhere(t, "the old logins to wait before they leave", func(armed []time.Time) bool {
		return slices.ContainsFunc(armed, func(at time.Time) bool { return at.Sub(r.clock.Now()) <= overlap })
	})
	r.advance(t, overlap)
}

func (c *client) stream(t *testing.T, senders int) (end func() (sent int64)) {
	t.Helper()
	var sending sync.WaitGroup
	var sent atomic.Int64
	ended := make(chan struct{})
	for i := range senders {
		sending.Go(func() {
			for {
				select {
				case <-ended:
					return
				default:
				}
				answer, err := c.tryBeat(t, fmt.Sprintf("s%d", i), 8*time.Second)
				if err != nil || answer.Presence != native.HeartbeatPresenceStands {
					t.Errorf("a heartbeat of sender %d: %+v, %v", i, answer, err)
					return
				}
				sent.Add(1)
			}
		})
	}
	return func() int64 {
		close(ended)
		sending.Wait()
		return sent.Load()
	}
}

func TestEachHeartbeatIsAnsweredOnceAcrossRenewalsOfTheLogins(t *testing.T) {
	t.Parallel()
	const life, round = 20 * time.Second, 7 * time.Second
	h, auth := startHubWithAuth(t, life)
	r := runReplicaWith(t, h.url, clocktest.New(time.Now()), tokenThatEnds(time.Now().Add(time.Hour)))
	r.awaitReady(t, http.StatusOK)
	tryAgain(t, attendsAfter, r)
	first := h.awaitRecord(t, "the first record", after(presence.ServiceRecord{}))
	session := h.signIn(t, sessionA)
	attends := r.service.AttendsSince()
	r.waits.realLimits.Store(true)
	end := session.stream(t, 8)

	last := first
	for renewal := 1; renewal <= 3; renewal++ {
		began := time.Now()
		if renewal == 2 {
			auth.refuseNext(1)
		}
		for r.awaitAtRest(t); auth.logins(natsgrant.KindCatchupStore) == renewal; r.awaitAtRest(t) {
			r.step(t, noteEvery)
		}
		r.endOverlap(t)
		r.awaitClosed(t, 2*renewal)
		last = h.awaitRecord(t, "a record after the renewal", after(last))
		require.True(t, last.Since.Equal(first.Since), "%+v after %+v", last, first)
		testwait.Until(t, "the logins of the last renewal to be some seconds old", func() (time.Duration, bool) {
			lasted := time.Since(began)
			return lasted, lasted >= round
		})
	}
	sent := end()
	r.awaitOutcomes(t, "stands", float64(sent))
	session.mu.Lock()
	defer session.mu.Unlock()
	for id, answers := range session.answered {
		require.Equal(t, 1, answers, "answers to the request %s", id)
	}
	require.Empty(t, session.waiting)
	for _, user := range []string{natsgrant.KindCatchupAnswer, natsgrant.KindCatchupStore} {
		require.Equal(t, 4, auth.logins(user), "logins of %s: one at the start and one for each renewal, so the hub ended none", user)
	}
	require.Zero(t, auth.refusalsLeft(), "the hub refused no login of the second renewal")
	require.Equal(t, attends, r.service.AttendsSince(), "a renewal counts as an absence")
}

func TestAnOldLoginThatIsCutAfterItsRenewalIsNoBreak(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := startReplica(t, h.url)
	r.step(t, renewalIsDue)
	r.clock.AwaitArmedAt(t, "the old logins to wait before they leave", r.clock.Now().Add(overlap))
	attends := r.service.AttendsSince()
	r.step(t, overlap/2)
	logins := connectionsOf(t, h.store.Servers, natsgrant.KindCatchupAnswer)
	require.Len(t, logins, 2)
	oldest := slices.MinFunc(logins, func(a, b connection) int { return cmp.Compare(a.cid, b.cid) })
	kickOnly(t, h.url, oldest)
	r.awaitLine(t, "the old answering login to lose its connection", "envoy nats disconnected", "envoy-"+natsgrant.KindCatchupAnswer)
	r.endOverlap(t)
	r.awaitClosed(t, 2)
	require.Equal(t, attends, r.service.AttendsSince())
	require.True(t, r.service.Attending())
}

func TestARenewalEndsWhatTheOldLoginsTookBeforeItClosesThem(t *testing.T) {
	t.Parallel()
	for name, heldInTheClient := range map[string]bool{"writes under way": false, "heartbeats that wait in the client": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startHeldStore(t)
			r := runReplicaOn(t, s.url, clocktest.New(time.Now()))
			r.awaitReady(t, http.StatusOK)
			r.awaitAtRest(t)
			session := signIn(t, s.url, sessionA)
			r.step(t, renewalIsDue)
			r.clock.AwaitArmedAt(t, "the old logins to wait before they leave", r.clock.Now().Add(overlap))
			require.Len(t, testnats.Subscriptions(t, s.admin, heartbeatSubject(t, sessionA)), 2, "the new login takes heartbeats before the old one leaves")

			release := func() {}
			if heldInTheClient {
				release = r.service.HoldRequests()
			}
			const heartbeats = 32
			var answered []<-chan asked
			for i := range heartbeats {
				answered = append(answered, session.begin(t, fmt.Sprint(i)))
			}
			require.NoError(t, session.conn.FlushWithContext(testnats.Context(t)))
			var writes []*natsgo.Msg
			take := func() {
				for range heartbeats {
					writes = append(writes, testwait.Receive(t, "the write of a heartbeat", s.writes))
				}
			}
			if !heldInTheClient {
				take()
			}
			r.advance(t, overlap)
			s.awaitOneReplica(t)
			release()
			if heldInTheClient {
				take()
			}
			r.awaitClosed(t, 0)
			for _, write := range writes {
				confirm(t, write)
			}
			for _, beat := range answered {
				got := testwait.Receive(t, "the answer of a heartbeat that was taken before the old login left", beat)
				require.NoError(t, got.err)
				require.Equal(t, native.HeartbeatPresenceStands, got.answer.Presence)
			}
			r.awaitClosed(t, 2)
			require.Empty(t, r.logs.Lines("closed a login with heartbeats unanswered"))
			s.requireStands(t, session, 5)
		})
	}
}

func TestARenewalWaitsForATokenThatOutlastsTheLogin(t *testing.T) {
	t.Parallel()
	h, auth := startHubWithAuth(t, time.Minute)
	clock := clocktest.New(time.Now().Truncate(time.Second))
	r := runReplicaWith(t, h.url, clock, tokenThatEnds(clock.Now().Add(10*time.Minute)))
	r.awaitReady(t, http.StatusOK)
	r.awaitAtRest(t)
	r.step(t, renewalIsDue)
	for range 3 {
		r.awaitAtRest(t)
		require.Equal(t, 1, auth.logins(natsgrant.KindCatchupAnswer), "a login with a token that ends when the standing one does")
		r.advance(t, renewAgain)
	}
	r.awaitAtRest(t)
	require.NoError(t, os.WriteFile(r.token, []byte(tokenThatEnds(clock.Now().Add(10*time.Minute))), 0o600))
	r.advance(t, renewAgain)
	testwait.Until(t, "a login with the next token", func() (int, bool) {
		logins := auth.logins(natsgrant.KindCatchupStore)
		return logins, logins == 2
	})
}

func TestARenewalThatKeepsFailingIsLoggedOnceAndEndsNothing(t *testing.T) {
	t.Parallel()
	h, auth := startHubWithAuth(t, time.Minute)
	r := runReplicaOn(t, h.url, clocktest.New(time.Now()))
	r.awaitReady(t, http.StatusOK)
	r.awaitAtRest(t)
	session := h.signIn(t, sessionA)
	auth.refuseNext(1 << 20)
	r.step(t, renewalIsDue)
	const event = "catch-up cannot renew its logins"
	for range 3 {
		r.clock.AwaitArmedAt(t, "the limit of a renewal", r.clock.Now().Add(renewLimit))
		testwait.Until(t, "the hub to refuse the login", func() (string, bool) {
			refused := r.logs.Lines("envoy nats authorization refused")
			return refused, refused != ""
		})
		require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
		r.step(t, renewLimit)
		r.awaitLine(t, "the replica to say that it cannot renew its logins", event, "Authorization Violation")
		r.awaitAtRest(t)
		r.advance(t, renewAgain)
	}
	require.Equal(t, 1, strings.Count(r.logs.Lines(event), "\n"), "%s", r.logs.Lines(event))

	auth.refuseNext(0)
	testwait.Until(t, "the renewal", func() (int, bool) {
		logins := auth.logins(natsgrant.KindCatchupStore)
		return logins, logins == 2
	})
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a2").Presence)
}
