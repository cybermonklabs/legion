//go:build natslive

package catchup_test

import (
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
)

var (
	apart  = []string{""}
	shares = []string{natsgrant.CatchupQueue}
)

func (r *replica) awaitQueues(t *testing.T, want ...string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("the replica's subscriptions to be in the queues %q", want), func() (string, bool) {
		queues := r.service.Queues()
		return fmt.Sprintf("%q", queues), fmt.Sprint(queues) == fmt.Sprint(want)
	})
}

func (r *replica) joinQueue(t *testing.T) {
	t.Helper()
	r.awaitAtRest(t)
	r.advance(t, r.service.ApartUntil().Sub(r.clock.Now()))
	r.awaitQueues(t, "", natsgrant.CatchupQueue)
	r.clock.AwaitArmedAt(t, "the replica to wait before it ends its own subscription", r.clock.Now().Add(overlap))
}

func (r *replica) share(t *testing.T) {
	t.Helper()
	r.joinQueue(t)
	r.advance(t, overlap)
	r.awaitQueues(t, shares...)
	require.NoError(t, r.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
}

func startSharing(t *testing.T, url string) *replica {
	t.Helper()
	r := startReplica(t, url)
	r.attendAndShare(t)
	return r
}

func (r *replica) attendAndShare(t *testing.T) {
	t.Helper()
	tryAgain(t, attendsAfter, r)
	r.share(t)
	tryAgain(t, attendsAfter+4*recordEvery-catchup.ApartFor-overlap, r)
}

func (r *replica) lose(t *testing.T, url string, server *testnats.Server) {
	t.Helper()
	r.advance(t, time.Second)
	kick(t, url, []*testnats.Server{server}, natsgrant.KindCatchupAnswer)
	r.awaitBack(t)
}

func (r *replica) awaitBack(t *testing.T) {
	t.Helper()
	testwait.Until(t, "the replica to be back", func() (time.Time, bool) {
		since := r.service.AttendsSince()
		return since, r.service.Attending() && since.Equal(r.clock.Now())
	})
	r.awaitAtRest(t)
}

func (r *replica) requireHeld(t *testing.T, admin *natsgo.Conn, want int) {
	t.Helper()
	login := r.service.AnsweringLogin()
	require.NoError(t, login.FlushWithContext(testnats.Context(t)))
	id, err := login.GetClientID()
	require.NoError(t, err)
	held := testnats.Subscriptions(t, admin, heartbeatSubject(t, sessionA))
	require.Equal(t, want, strings.Count(strings.Join(held, "\n"), fmt.Sprintf("(connection %d)", id)), "the server holds %q, and the replica is connection %d", held, id)
}

func swallowShare(t *testing.T, url string) {
	t.Helper()
	dead := connectAs(t, url, natsgo.UserInfo(natsgrant.KindCatchupAnswer, serviceToken))
	_, err := dead.QueueSubscribeSync(natsgrant.CatchupHeartbeats, natsgrant.CatchupQueue)
	require.NoError(t, err)
	require.NoError(t, dead.FlushWithContext(testnats.Context(t)))
}

func TestAReplicaTakesEveryHeartbeatUntil91SecondsAfterItsLastLoss(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, hubUsers(t, natsgrant.CatchupAnswer()), nil, true)
	s := heldStoreOf(t, url)
	swallowShare(t, url)
	r := startReplica(t, url)
	session := signIn(t, url, sessionA)
	requireTakesAll := func(when string) {
		require.Equal(t, apart, r.service.Queues(), when)
		r.requireHeld(t, s.admin, 1)
		s.requireStands(t, session, 20)
	}
	requireTakesAll("after the start")
	r.share(t)
	r.requireHeld(t, s.admin, 1)

	r.lose(t, url, server)
	requireTakesAll("after a loss")
	r.advance(t, 50*time.Second)
	requireTakesAll("50 s after a loss")
	r.lose(t, url, server)
	lost := r.clock.Now()
	r.advance(t, catchup.ApartFor-time.Second)
	requireTakesAll("90 s after the second loss")
	r.share(t)
	require.Equal(t, catchup.ApartFor+overlap, r.clock.Now().Sub(lost))
	r.requireHeld(t, s.admin, 1)
}

func TestALostReplicaIsInNoQueueWheneverItHearsOfTheLoss(t *testing.T) {
	t.Parallel()
	for name, hearsOnceItIsBack := range map[string]bool{"while the client reconnects": false, "once the client is back": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startTimedStore(t)
			r := startReplica(t, s.url)
			r.share(t)
			r.requireHeld(t, s.admin, 1)
			if hearsOnceItIsBack {
				before := r.service.AnsweringLogin().Stats().Reconnects
				hear := r.service.HoldAttendance()
				kick(t, s.url, []*testnats.Server{s.server}, natsgrant.KindCatchupAnswer)
				testwait.Until(t, "the client to be back", func() (uint64, bool) {
					reconnects := r.service.AnsweringLogin().Stats().Reconnects
					return reconnects, reconnects > before && r.service.AnsweringLogin().IsConnected()
				})
				r.requireHeld(t, s.admin, 1)
				require.Equal(t, shares, r.service.Queues())
				hear()
			} else {
				r.leave(t, []*testnats.Server{s.server}, s.url)
			}
			r.awaitQueues(t, apart...)
			r.comeBack(t)
			r.requireHeld(t, s.admin, 1)
			swallowShare(t, s.url)
			stored := s.takePresences(t)
			session := signIn(t, s.url, sessionA)
			for range 20 {
				require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
			}
			require.Equal(t, 20, stored.count())
		})
	}
}

func TestARenewalInheritsHowLongTheReplicaTakesEveryHeartbeat(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		after  time.Duration
		queues []string
	}{
		"40 s after a loss":  {40 * time.Second, apart},
		"100 s after a loss": {100 * time.Second, shares},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startTimedStore(t)
			r := startReplica(t, s.url)
			r.advance(t, r.untilRenewal()-row.after-time.Second)
			r.lose(t, s.url, s.server)
			lost, old := r.clock.Now(), r.service.Standing()
			require.Equal(t, row.after, r.untilRenewal())
			if row.after > catchup.ApartFor {
				r.share(t)
			}
			r.advance(t, r.untilRenewal())
			r.awaitOverlap(t)
			require.NotSame(t, old, r.service.Standing())
			require.Equal(t, row.queues, r.service.Queues())
			require.True(t, r.service.ApartUntil().Equal(lost.Add(catchup.ApartFor)))
			r.advance(t, overlap)
			r.awaitClosed(t, 2)
			r.requireHeld(t, s.admin, 1)
			if row.after < catchup.ApartFor {
				r.share(t)
				require.Equal(t, catchup.ApartFor+overlap, r.clock.Now().Sub(lost))
			}
		})
	}
}

func TestNoHeartbeatIsLostWhileAReplicaJoinsTheQueue(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := startReplica(t, h.url)
	r.advance(t, catchup.ApartFor-time.Second)
	session := h.signIn(t, sessionA)
	attends := r.service.AttendsSince()
	end := session.stream(t, 8)
	r.share(t)
	require.Positive(t, end())
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
	require.Equal(t, attends, r.service.AttendsSince(), "the change counts as an absence")
	require.True(t, r.service.Attending())
}

func TestAReplicaThatMayNotTakeEveryHeartbeatSharesThem(t *testing.T) {
	t.Parallel()
	const refusal = "refuses catch-up a subscription of its own"
	lacking := natsgrant.CatchupAnswer()
	lacking.Subscribe = []string{natsgrant.CatchupHeartbeats + " " + natsgrant.CatchupQueue}
	server, url := testnats.StartConfig(t, hubUsers(t, lacking), nil, true)
	s := heldStoreOf(t, url)
	r := startReplica(t, url)
	session := signIn(t, url, sessionA)
	r.awaitQueues(t, shares...)
	r.requireHeld(t, s.admin, 1)
	s.requireStands(t, session, 5)
	unwritten := session.begin(t, "a1")
	testwait.Receive(t, "the write that stays unconfirmed", s.writes)
	r.advance(t, storeTimeout)
	refused := testwait.Receive(t, "the answer to a write that is not confirmed", unwritten)
	require.NoError(t, refused.err)
	requireUnavailable(t, refused.answer)
	require.Equal(t, 1, strings.Count(r.logs.Lines(refusal), "\n"), "%s", r.logs)

	r.lose(t, url, server)
	r.awaitQueues(t, shares...)
	r.requireHeld(t, s.admin, 1)
	s.requireStands(t, session, 5)
	require.Equal(t, 2, strings.Count(r.logs.Lines(refusal), "\n"), "%s", r.logs)

	require.NoError(t, server.Reload(t, hubUsers(t, natsgrant.CatchupAnswer())))
	r.lose(t, url, server)
	require.Equal(t, apart, r.service.Queues())
	swallowShare(t, url)
	s.requireStands(t, session, 20)
	require.Equal(t, 2, strings.Count(r.logs.Lines(refusal), "\n"), "%s", r.logs)
}

func TestAReplicaThatTakesEveryHeartbeatSendsNoSessionAway(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	healthy := startSharing(t, s.url)
	door := openDeafDoor(t, s.url)
	r := startReplica(t, door.url)
	session := signIn(t, s.url, sessionA)
	door.die(natsgrant.KindCatchupStore, time.Now())
	const heartbeats = 20
	s.requireStands(t, session, heartbeats)
	r.awaitUnderWay(t, heartbeats)
	r.advance(t, storeTimeout)
	r.awaitOutcomes(t, "unavailable", heartbeats)
	require.Equal(t, apart, r.service.Queues())
	for _, conn := range []*natsgo.Conn{r.service.AnsweringLogin(), session.conn} {
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	}
	session.mu.Lock()
	defer session.mu.Unlock()
	require.Len(t, session.answered, heartbeats)
	for id, answers := range session.answered {
		require.Equal(t, 1, answers, "answers to the request %s", id)
	}
	healthy.awaitOutcomes(t, "stands", heartbeats)
	require.Contains(t, fmt.Sprint(r.service.Failure()), "deadline exceeded", "a failed write has to hold the service's record back")
}

func TestAStopWhileAReplicaTakesEveryHeartbeatIsFast(t *testing.T) {
	t.Parallel()
	for name, joined := range map[string]bool{"before it joins the queue": false, "with both subscriptions": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startHeldStore(t)
			r := startReplica(t, s.url)
			if joined {
				r.joinQueue(t)
			}
			underWay := signIn(t, s.url, sessionA).begin(t, "a1")
			writes := []*natsgo.Msg{testwait.Receive(t, "the write to reach the store", s.writes)}
			if joined {
				writes = append(writes, testwait.Receive(t, "the write of the second copy", s.writes))
			}
			began := time.Now()
			r.end()
			testnats.AwaitNoSubscription(t, s.admin, heartbeatSubject(t, sessionA))
			for _, write := range writes {
				confirm(t, write)
			}
			requireAllStand(t, []<-chan asked{underWay})
			require.NoError(t, r.stop(t))
			require.Less(t, time.Since(began), catchup.StopLimit/2)
		})
	}
}

func TestAGoodbyeThatTwoReplicasTakeEndsTheSessionWithinItsLiveWindow(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	stored := s.takePresences(t)
	first, second := runReplicaOn(t, s.url, s.clock), runReplicaOn(t, s.url, s.clock)
	for _, r := range []*replica{first, second} {
		r.awaitReady(t, http.StatusOK)
		r.awaitAtRest(t)
	}
	waves := second.waits.holdWaves()
	session := signIn(t, s.url, sessionA)
	require.Equal(t, native.HeartbeatPresenceStands, session.beat(t, "a1").Presence)
	require.Equal(t, native.HeartbeatPresenceEnded, session.ask(t, native.HeartbeatRequest{End: "a1"}).Presence)
	second.awaitUnderWay(t, 2)
	require.Equal(t, 2, stored.count())
	left := s.clock.Now()
	s.clock.Advance(storeTimeout - time.Second)
	testwait.Receive(t, "the wave of the second replica", waves)()
	second.awaitOutcomes(t, "stands", 1)
	second.awaitOutcomes(t, "ended", 1)

	for range 30 {
		s.clock.Advance(noteEvery)
	}
	require.Equal(t, 4, stored.count(), "a replica writes the presence of a session that has left again")
	if at, looksLive := stored.last(string(sessionA)); looksLive {
		require.LessOrEqual(t, at.Sub(left), storeTimeout, "the session looks live for more than %s after it left", contracts.SessionLiveWindow)
	}
}
