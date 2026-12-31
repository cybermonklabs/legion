//go:build natslive

package catchup_test

import (
	"cmp"
	"context"
	"encoding/base64"
	"encoding/json"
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
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/presence"
)

const (
	renewLimit     = 10 * time.Second
	renewAgain     = 5 * time.Second
	answeredWithin = 2 * storeTimeout
	overlap        = time.Second
)

func tokenThatEnds(at time.Time) string {
	part := func(text string) string { return base64.RawURLEncoding.EncodeToString([]byte(text)) }
	return part(`{"alg":"none"}`) + "." + part(fmt.Sprintf(`{"sub":"catchup","exp":%d}`, at.Unix())) + ".x"
}

func (r *replica) closed() int { return strings.Count(r.logs.String(), "envoy nats connection closed") }

func (r *replica) awaitClosed(t *testing.T, connections int) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the replica to have closed %d connections", connections), func() (int, bool) {
		closed := r.closed()
		return closed, closed == connections
	})
}

func (r *replica) untilRenewal() time.Duration { return r.service.RenewsAt().Sub(r.clock.Now()) }

func (r *replica) awaitOverlap(t *testing.T) {
	t.Helper()
	end := r.clock.Now().Add(overlap)
	require.False(t, r.service.AttendsSince().Add(attendsAfter).Equal(end), "the wait for the service's own record is as long and ends at the same time, so the two cannot be told apart")
	testwait.Until(t, "the old logins to wait before they leave", func() (int, bool) {
		waits := r.waits.count(func(begun *wait, due time.Time) bool { return begun.lasts == overlap && due.Equal(end) })
		return waits, waits > 0
	})
}

func (r *replica) endOverlap(t *testing.T, h *hub) {
	t.Helper()
	h.awaitTakersKnown(t, r.service.Queues())
	r.advance(t, overlap)
}

func (h *hub) awaitTakersKnown(t *testing.T, queues []string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("each server to know the answering logins in the queues %q", queues), func() (string, bool) {
		logins := connectionsOf(t, h.store.Servers, natsgrant.KindCatchupAnswer)
		for _, server := range h.store.Servers {
			for _, queue := range queues {
				known := takersKnownTo(t, server, queue)
				for _, login := range logins {
					if !slices.Contains(known, login.server) {
						return fmt.Sprintf("%s knows of no login on %s in the queue %q", server.Name(), login.server, queue), false
					}
				}
			}
		}
		return "", true
	})
}

func takersKnownTo(t *testing.T, server *testnats.Server, queue string) (servers []string) {
	t.Helper()
	response, err := http.Get(server.MonitorURL() + "/routez?subs=detail")
	require.NoError(t, err)
	defer response.Body.Close()
	type taken struct {
		Subject string `json:"subject"`
		Queue   string `json:"qgroup"`
	}
	var routez struct {
		ID     string `json:"server_id"`
		Routes []struct {
			Remote        string  `json:"remote_id"`
			Subscriptions []taken `json:"subscriptions_list_detail"`
		} `json:"routes"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&routez))
	servers = append(servers, routez.ID)
	for _, route := range routez.Routes {
		if slices.Contains(route.Subscriptions, taken{natsgrant.CatchupHeartbeats, queue}) {
			servers = append(servers, route.Remote)
		}
	}
	return servers
}

func (c *client) stream(t *testing.T, senders int) (end func() (sent int64)) {
	t.Helper()
	ctx, cancel := context.WithCancel(testnats.Context(t))
	var sending sync.WaitGroup
	t.Cleanup(func() {
		cancel()
		sending.Wait()
	})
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
				answer, err := c.tryBeat(t, ctx, fmt.Sprintf("s%d", i))
				if err != nil || answer.Presence != native.HeartbeatPresenceStands {
					t.Errorf("a heartbeat of sender %d: %q, refused with %+v, %v", i, answer.Presence, answer.Refusal, err)
					return
				}
				sent.Add(1)
			}
		})
	}
	return func() int64 {
		close(ended)
		defer time.AfterFunc(answeredWithin, cancel).Stop()
		sending.Wait()
		return sent.Load()
	}
}

func TestEachHeartbeatIsAnsweredOnceAcrossRenewalsOfTheLogins(t *testing.T) {
	t.Parallel()
	h, auth := startHubWithAuth(t, natsgrant.MailLoginLife)
	r := runReplicaWith(t, h.url, clocktest.New(time.Now()), tokenThatEnds(time.Now().Add(time.Hour)))
	signedIn := r.clock.Now()
	r.awaitReady(t, http.StatusOK)
	r.attendAndShare(t)
	first := h.record(t)
	session := h.signIn(t, sessionA)
	attends := r.service.AttendsSince()
	r.waits.limitBy(clocktest.TimeoutsAtGiveUp(t, r.clock))
	end := session.stream(t, 8)

	last := first
	for renewal := 1; renewal <= 3; renewal++ {
		if renewal == 2 {
			auth.refuseNext(1)
		}
		r.awaitAtRest(t)
		r.advance(t, r.untilRenewal())
		require.Less(t, r.clock.Now().Sub(signedIn), natscred.ShortestCalloutLife(natsgrant.MailLoginLife), "the hub can end the logins before renewal %d", renewal)
		signedIn = r.clock.Now()
		r.awaitOverlap(t)
		r.endOverlap(t, h)
		r.awaitClosed(t, 2*renewal)
		last = testwait.Until(t, "a record after the renewal", func() (presence.ServiceRecord, bool) {
			letPass(t, recordAgain, r)
			record := h.record(t)
			return record, record.Revision > last.Revision
		})
		require.True(t, last.Since.Equal(first.Since), "%+v after %+v", last, first)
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
	r.share(t)
	r.step(t, r.untilRenewal())
	r.awaitOverlap(t)
	attends := r.service.AttendsSince()
	r.step(t, overlap/2)
	logins := connectionsOf(t, h.store.Servers, natsgrant.KindCatchupAnswer)
	require.Len(t, logins, 2)
	oldest := slices.MinFunc(logins, func(a, b connection) int { return cmp.Compare(a.cid, b.cid) })
	kickOnly(t, h.url, oldest)
	r.awaitLine(t, "the old answering login to lose its connection", "envoy nats disconnected", "envoy-"+natsgrant.KindCatchupAnswer)
	r.endOverlap(t, h)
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
			r.share(t)
			session := signIn(t, s.url, sessionA)
			r.step(t, r.untilRenewal())
			r.awaitOverlap(t)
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
			requireAllStand(t, answered)
			r.awaitClosed(t, 2)
			require.Empty(t, r.logs.Lines("closed a login with heartbeats unanswered"))
			s.requireStands(t, session, 5)
		})
	}
}

//nolint:paralleltest // it reads every goroutine of the process (awaitInWave), and a heartbeat of another test would count as one of its own.
func TestAnOldLoginThatLeavesSendsTheWritesThatWaitForTheirWave(t *testing.T) {
	s := startHeldStore(t)
	r := runReplicaOn(t, s.url, clocktest.New(time.Now()))
	r.awaitReady(t, http.StatusOK)
	r.awaitAtRest(t)
	r.share(t)
	session := signIn(t, s.url, sessionA)
	r.step(t, r.untilRenewal())
	r.awaitOverlap(t)

	waves := r.waits.holdWaves()
	const heartbeats = 32
	var answered []<-chan asked
	for i := range heartbeats {
		answered = append(answered, session.begin(t, fmt.Sprint(i)))
	}
	r.awaitUnderWay(t, heartbeats)
	awaitInWave(t, heartbeats)
	leave := testwait.Receive(t, "the wave to be set", waves)
	require.Empty(t, s.writes, "a write left before its wave")

	confirmed := 0
	confirmSent := func() int {
		for ; len(s.writes) > 0; confirmed++ {
			confirm(t, <-s.writes)
		}
		return confirmed
	}
	r.advance(t, overlap)
	testwait.Until(t, "the old logins to close", func() (int, bool) {
		confirmSent()
		return r.closed(), r.closed() == 2
	})
	require.Empty(t, r.logs.Lines("closed a login with heartbeats unanswered"))
	require.Positive(t, confirmed, "the old login sent nothing before it left")
	require.Less(t, confirmed, heartbeats, "the new login did not wait for the wave")

	leave()
	testwait.Until(t, "the new login's writes", func() (int, bool) { return confirmSent(), confirmed == heartbeats })
	requireAllStand(t, answered)
}

func TestARenewalWaitsForATokenThatOutlastsTheLogin(t *testing.T) {
	t.Parallel()
	h, auth := startHubWithAuth(t, time.Minute)
	clock := clocktest.New(time.Now().Truncate(time.Second))
	r := runReplicaWith(t, h.url, clock, tokenThatEnds(clock.Now().Add(10*time.Minute)))
	r.awaitReady(t, http.StatusOK)
	r.awaitAtRest(t)
	r.step(t, r.untilRenewal())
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
	r.step(t, r.untilRenewal())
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
