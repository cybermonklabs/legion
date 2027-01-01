//go:build natslive

package catchup_test

import (
	"cmp"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/presence"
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
	require.Equal(t, overlap, r.awaitTurn(t), "how long the replica keeps its own subscription after it has joined the queue")
}

func (r *replica) awaitTurn(t *testing.T) (in time.Duration) {
	t.Helper()
	return testwait.Until(t, "the replica to wait for its next turn in the queue", func() (time.Duration, bool) {
		if turn := r.waits.turn.Load(); turn != nil {
			in = turn.Sub(r.clock.Now())
		}
		return in, in > 0
	})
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
	r.awaitReconnectHandled(t, func() { kick(t, url, []*testnats.Server{server}, natsgrant.KindCatchupAnswer) })
	r.awaitBack(t)
}

func (r *replica) awaitReconnectHandled(t *testing.T, cut func()) {
	t.Helper()
	testwait.Until(t, "the replica to have taken each turn in the queue that is due", func() (string, bool) {
		turn, queues := r.waits.turn.Load(), r.service.Queues()
		return fmt.Sprintf("%q, turn %v", queues, turn), !slices.Contains(queues, "") || turn != nil && turn.After(r.clock.Now())
	})
	conn := r.service.AnsweringLogin()
	told := conn.StatusChanged()
	defer conn.RemoveStatusListener(told)
	before := r.waits.turns.Load()
	cut()
	testwait.Until(t, "the replica to be connected again and to have handled each change that its client reports", func() (string, bool) {
		status := conn.Status()
		changes, handled := int64(len(told)), r.waits.turns.Load()-before
		return fmt.Sprintf("%s, %d of %d changes handled", status, handled, changes), status == natsgo.CONNECTED && changes > 0 && handled == changes
	})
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
	for name, losses := range map[string]int{"after its start": 0, "after its second loss": 2} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			server, url := testnats.StartConfig(t, hubUsers(t, natsgrant.CatchupAnswer()), nil, true)
			s := heldStoreOf(t, url)
			swallowShare(t, url)
			r := startReplica(t, url)
			session, login := signIn(t, url, sessionA), r.service.Standing()
			requireTakesAll := func(when string) {
				require.Equal(t, apart, r.service.Queues(), when)
				r.requireHeld(t, s.admin, 1)
				s.requireStands(t, session, 20)
			}
			requireTakesAll("after the start")
			for range losses {
				r.advance(t, 10*time.Second)
				r.lose(t, url, server)
				requireTakesAll("after a loss")
			}
			lost := r.clock.Now()
			r.advance(t, catchup.ApartFor-time.Second)
			requireTakesAll("90 s after that")
			r.share(t)
			require.Equal(t, catchup.ApartFor+overlap, r.clock.Now().Sub(lost))
			r.requireHeld(t, s.admin, 1)
			require.Same(t, login, r.service.Standing(), "a renewal came in between, and two logins take each heartbeat while it lasts")
		})
	}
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
		"30 s after a loss":  {30 * time.Second, apart},
		"100 s after a loss": {100 * time.Second, shares},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startTimedStore(t)
			r := startReplica(t, s.url)
			r.advance(t, r.untilRenewal()-row.after-time.Second)
			r.lose(t, s.url, s.server)
			lost, old, login := r.clock.Now(), r.service.Standing(), r.service.AnsweringLogin()
			require.Equal(t, row.after, r.untilRenewal())
			if row.after > catchup.ApartFor {
				r.share(t)
			}
			r.advance(t, r.untilRenewal())
			r.awaitOverlap(t)
			require.NotSame(t, old, r.service.Standing())
			require.Equal(t, row.queues, r.service.Queues())
			require.True(t, r.service.ApartUntil().Equal(lost.Add(catchup.ApartFor)))
			if row.after < catchup.ApartFor {
				loseOnly(t, s.url, login, s.awaitNext(t, 1))
			}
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

func (s *timedStore) awaitNext(t *testing.T, standing int) (oldest connection) {
	t.Helper()
	return testwait.Until(t, "the next answering login to take heartbeats beside those that the server holds already", func() (connection, bool) {
		logins := connectionsOf(t, []*testnats.Server{s.server}, natsgrant.KindCatchupAnswer)
		held := testnats.Subscriptions(t, s.admin, heartbeatSubject(t, sessionA))
		return slices.MinFunc(logins, func(a, b connection) int { return cmp.Compare(a.cid, b.cid) }), len(logins) == standing+1 && len(held) == standing+1
	})
}

func startRefusing(t *testing.T) (url string) {
	t.Helper()
	lacking := natsgrant.CatchupAnswer()
	lacking.Subscribe = []string{"nowhere"}
	_, url = testnats.StartConfig(t, hubUsers(t, lacking), nil, true)
	return url
}

func startRefusingTheList(t *testing.T) (url string) {
	t.Helper()
	_, url = testnats.StartConfig(t, hubUsers(t, withoutTheList()), nil, true)
	return url
}

func loseOnly(t *testing.T, url string, login *natsgo.Conn, connection connection) {
	t.Helper()
	before := login.Stats().Reconnects
	kickOnly(t, url, connection)
	testwait.Until(t, "the client that was cut to be back", func() (uint64, bool) {
		reconnects := login.Stats().Reconnects
		return reconnects, reconnects > before && login.IsConnected()
	})
}

func TestALossCloseToARenewalKeepsTheReplicaOutOfTheQueue(t *testing.T) {
	t.Parallel()
	for name, renewAndLose := range map[string]func(*testing.T, *timedStore, *deafDoor, *replica){
		"the old login, heard before the renewal": func(t *testing.T, _ *timedStore, door *deafDoor, r *replica) {
			door.die(natsgrant.KindCatchupAnswer, r.clock.Now())
			door.notice()
			r.awaitBack(t)
			r.advance(t, time.Second)
			r.awaitOverlap(t)
			r.advance(t, overlap)
			r.awaitClosed(t, 2)
		},
		"the old login, heard while the next one waits to take over": func(t *testing.T, s *timedStore, _ *deafDoor, r *replica) {
			hear := r.service.HoldAttendance()
			r.clock.Advance(time.Second)
			oldest := s.awaitNext(t, 1)
			loseOnly(t, s.url, r.service.AnsweringLogin(), oldest)
			swallowShare(t, s.url)
			hear()
			r.awaitOverlap(t)
			r.clock.Advance(overlap)
			r.awaitClosed(t, 2)
		},
		"the old login, whose loss is dealt with just before the next one takes over": func(t *testing.T, s *timedStore, _ *deafDoor, r *replica) {
			hear := r.service.HoldAttendance()
			r.clock.Advance(time.Second)
			s.awaitNext(t, 1)
			r.service.BreakNow()
			swallowShare(t, s.url)
			hear()
			r.awaitOverlap(t)
			r.clock.Advance(overlap)
			r.awaitClosed(t, 2)
		},
		"the old login, which is back before it leaves": func(t *testing.T, s *timedStore, _ *deafDoor, r *replica) {
			old := r.service.AnsweringLogin()
			r.advance(t, time.Second)
			r.awaitOverlap(t)
			loseOnly(t, s.url, old, s.awaitNext(t, 1))
			swallowShare(t, s.url)
			r.clock.Advance(overlap)
			r.awaitClosed(t, 2)
		},
		"the old login, which nobody hears of": func(t *testing.T, _ *timedStore, door *deafDoor, r *replica) {
			door.die(natsgrant.KindCatchupAnswer, r.clock.Now())
			door.shut.Store(false)
			r.advance(t, time.Second)
			r.awaitOverlap(t)
			r.advance(t, overlap)
			r.awaitClosed(t, 2)
		},
		"a login before the old one, which the old one has not read of when it leaves": func(t *testing.T, s *timedStore, _ *deafDoor, r *replica) {
			old := r.service.Standing()
			r.advance(t, time.Second)
			r.awaitOverlap(t)
			old.StopWatching()
			swallowShare(t, s.url)
			r.clock.Advance(overlap)
			r.awaitClosed(t, 2)
		},
		"the next login, before it takes over": func(t *testing.T, s *timedStore, door *deafDoor, r *replica) {
			hear := r.service.HoldAttendance()
			r.clock.Advance(time.Second)
			s.awaitNext(t, 1)
			door.newestDies(natsgrant.KindCatchupAnswer, r.clock.Now())
			hear()
			r.awaitLine(t, "the renewal to fail", "cannot renew its logins", "does not answer")
		},
		"the next login, which another server refuses before it takes over": func(t *testing.T, s *timedStore, door *deafDoor, r *replica) {
			refusing := startRefusing(t)
			hear := r.service.HoldAttendance()
			r.clock.Advance(time.Second)
			s.awaitNext(t, 1)
			door.leadTo(refusing)
			door.newestDies(natsgrant.KindCatchupAnswer, r.clock.Now())
			door.notice()
			r.awaitLine(t, "the next login to be refused the heartbeats", "envoy nats async error", "Permissions Violation for Subscription")
			hear()
			r.awaitLine(t, "the renewal to fail", "cannot renew its logins", "refuses the heartbeats")
		},
		"the next login without the calls": func(t *testing.T, _ *timedStore, door *deafDoor, r *replica) {
			door.leadTo(startRefusingTheList(t))
			hear := r.service.HoldAttendance()
			r.clock.Advance(time.Second)
			r.awaitLine(t, "the next login to be refused the calls", "refuses catch-up the calls of list", "no session can change what it follows")
			door.newestDies(natsgrant.KindCatchupAnswer, r.clock.Now())
			hear()
			r.awaitLine(t, "the renewal to fail", "cannot renew its logins", "does not answer")
		},
		"the next login that comes back without the calls": func(t *testing.T, s *timedStore, door *deafDoor, r *replica) {
			refusing := startRefusingTheList(t)
			hear := r.service.HoldAttendance()
			r.clock.Advance(time.Second)
			s.awaitNext(t, 1)
			door.leadTo(refusing)
			door.newestDies(natsgrant.KindCatchupAnswer, r.clock.Now())
			door.notice()
			r.awaitLine(t, "the next login to be refused the calls", "refuses catch-up the calls of list", "no session can change what it follows")
			hear()
			r.awaitLine(t, "the renewal to fail", "cannot renew its logins", "refuses the heartbeats")
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			s := startTimedStore(t)
			door := openDeafDoor(t, s.url)
			r := startReplica(t, door.url)
			r.share(t)
			r.advance(t, r.untilRenewal()-time.Second)
			require.Equal(t, shares, r.service.Queues())
			attends := r.service.AttendsSince()

			renewAndLose(t, s, door, r)
			r.awaitQueues(t, apart...)
			require.Greater(t, r.service.ApartUntil().Sub(r.clock.Now()), catchup.ApartFor-3*time.Second)
			r.awaitAttending(t, true)
			require.True(t, r.service.AttendsSince().After(attends), "the service's own record goes on as if no heartbeat had been lost")
			require.NoError(t, r.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
			stored := s.takePresences(t)
			session := signIn(t, s.url, sessionA)
			const heartbeats = 40
			for range heartbeats {
				_, _, err := session.postBeat(t, "a1")
				require.NoError(t, err)
			}
			testwait.Until(t, "the write of every heartbeat, though a dead connection has a share of the queue", func() (int, bool) {
				return stored.count(), stored.count() == heartbeats
			})
		})
	}
}

func TestAnOldLoginThatIsLostWhileItJoinsTheQueueIsABreak(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	door := openDeafDoor(t, s.url)
	r := startReplica(t, door.url)
	const joinsAfter = overlap / 2
	r.advance(t, r.untilRenewal()+joinsAfter-catchup.ApartFor-time.Second)
	r.lose(t, s.url, s.server)
	old := r.service.Standing()
	r.advance(t, r.untilRenewal())
	r.awaitOverlap(t)
	s.awaitNext(t, 1)
	door.oldestDies(natsgrant.KindCatchupAnswer, r.clock.Now())
	r.clock.Advance(joinsAfter)
	testwait.Until(t, "both logins to join the queue", func() (string, bool) {
		queues := [][]string{old.Queues(), r.service.Queues()}
		return fmt.Sprintf("%q", queues), len(queues[0]) == 2 && len(queues[1]) == 2
	})
	r.clock.Advance(overlap - joinsAfter)
	testwait.Until(t, "the old logins to leave", func() (bool, bool) { return old.Leaving(), old.Leaving() })
	door.notice()
	r.awaitClosed(t, 2)
	r.awaitQueues(t, apart...)
	require.True(t, r.service.ApartUntil().Equal(r.clock.Now().Add(catchup.ApartFor)))
}

func TestLoginsThatNobodyConfirmsAreOneBreakBetweenThem(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	door := openDeafDoor(t, s.url)
	r := startReplica(t, door.url)
	r.share(t)
	r.advance(t, r.untilRenewal()-renewAgain)
	require.Equal(t, shares, r.service.Queues())
	attends := r.service.AttendsSince()
	failOnce := func(try int) {
		hear := r.service.HoldAttendance()
		r.clock.Advance(renewAgain)
		s.awaitNext(t, try)
		door.newestDies(natsgrant.KindCatchupAnswer, r.clock.Now())
		hear()
		r.awaitClosed(t, 2*try)
	}
	failOnce(1)
	r.awaitQueues(t, apart...)
	r.awaitBack(t)
	broken, until := r.service.AttendsSince(), r.service.ApartUntil()
	require.True(t, broken.After(attends))
	for _, try := range []int{2, 3} {
		failOnce(try)
		r.awaitAtRest(t)
	}
	require.Equal(t, broken, r.service.AttendsSince())
	require.Equal(t, until, r.service.ApartUntil())
	require.Equal(t, apart, r.service.Queues())
}

func TestALoginThatTheHubRefusesTheQueueIsNoBreak(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	door := openDeafDoor(t, s.url)
	r := startReplica(t, door.url)
	r.share(t)
	r.advance(t, r.untilRenewal()-renewAgain)
	attends, until := r.service.AttendsSince(), r.service.ApartUntil()
	door.leadTo(startRefusing(t))
	r.advance(t, renewAgain)
	r.awaitClosed(t, 2)
	r.awaitLine(t, "the replica to say why it cannot renew its logins", "cannot renew its logins", "refuses the heartbeats")

	door.leadTo(s.url)
	r.awaitAtRest(t)
	r.advance(t, renewAgain)
	r.awaitOverlap(t)
	r.advance(t, overlap)
	r.awaitClosed(t, 4)
	require.Equal(t, attends, r.service.AttendsSince())
	require.Equal(t, until, r.service.ApartUntil())
	require.Equal(t, shares, r.service.Queues())
}

func TestARenewalWithASlowStoreIsNoBreak(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	r := startReplica(t, s.url)
	r.share(t)
	session := signIn(t, s.url, sessionA)
	r.step(t, r.untilRenewal()-time.Second)
	session.begin(t, "a1")
	testwait.Receive(t, "the old login's write that stays unconfirmed", s.writes)
	r.step(t, time.Second)
	r.awaitOverlap(t)
	attends, until := r.service.AttendsSince(), r.service.ApartUntil()
	const heartbeats = 16
	for i := range heartbeats {
		session.begin(t, fmt.Sprint(i))
	}
	for range heartbeats {
		testwait.Receive(t, "the write that stays unconfirmed", s.writes)
	}
	r.clock.Advance(overlap)
	r.awaitLine(t, "the old logins to leave with writes under way", "closed a login with heartbeats unanswered", "answer the calls that were taken")
	r.awaitClosed(t, 2)
	require.Equal(t, attends, r.service.AttendsSince())
	require.Equal(t, until, r.service.ApartUntil())
	require.Equal(t, shares, r.service.Queues())
	r.clock.Advance(storeTimeout)
}

func TestAReplicaThatIsLostWhileItJoinsTheQueueLeavesItAgain(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, hubUsers(t, natsgrant.CatchupAnswer()), nil, true)
	s := heldStoreOf(t, url)
	r := startReplica(t, url)
	r.joinQueue(t)
	kick(t, url, []*testnats.Server{server}, natsgrant.KindCatchupAnswer)
	r.awaitBack(t)
	require.Equal(t, apart, r.service.Queues())
	r.requireHeld(t, s.admin, 1)
	require.True(t, r.service.ApartUntil().Equal(r.clock.Now().Add(catchup.ApartFor)))
}

func TestAReplicaKeepsItsOwnSubscriptionUntilTheServerConfirmsTheQueue(t *testing.T) {
	t.Parallel()
	s := startHeldStore(t)
	proxy := testnats.StartProxy(t, s.url)
	r := startReplica(t, proxy.URL())
	attends := r.service.AttendsSince()
	r.advance(t, catchup.ApartFor-time.Second)
	proxy.FreezeServerReplies()
	r.advance(t, time.Second)
	r.awaitTurn(t)
	proxy.Restore()
	r.advance(t, overlap)
	require.Equal(t, apart, r.service.Queues(), "after a try that the server did not confirm")
	r.requireHeld(t, s.admin, 1)
	s.requireStands(t, signIn(t, s.url, sessionA), 1)
	r.advance(t, renewAgain-overlap)
	r.share(t)
	require.Equal(t, attends, r.service.AttendsSince(), "the connection was lost, so this shows nothing about a try to join")
}

func (r *replica) queuesOn(t *testing.T, server *testnats.Server) (queues []string) {
	t.Helper()
	login := r.service.AnsweringLogin()
	require.NoError(t, login.FlushWithContext(testnats.Context(t)))
	id, err := login.GetClientID()
	require.NoError(t, err)
	response, err := http.Get(fmt.Sprintf("%s/connz?cid=%d&subs=detail", server.MonitorURL(), id))
	require.NoError(t, err)
	defer response.Body.Close()
	var connz struct {
		Connections []struct {
			Subscriptions []struct {
				Subject string `json:"subject"`
				Queue   string `json:"qgroup"`
			} `json:"subscriptions_list_detail"`
		} `json:"connections"`
	}
	require.NoError(t, json.NewDecoder(response.Body).Decode(&connz))
	require.Len(t, connz.Connections, 1)
	for _, sub := range connz.Connections[0].Subscriptions {
		if sub.Subject == natsgrant.CatchupHeartbeats {
			queues = append(queues, sub.Queue)
		}
	}
	slices.Sort(queues)
	return queues
}

func TestTheServerHoldsBothSubscriptionsOfAReplicaForAWholeSecond(t *testing.T) {
	t.Parallel()
	s := startTimedStore(t)
	r := startReplica(t, s.url)
	r.advance(t, r.service.ApartUntil().Sub(r.clock.Now()))
	r.awaitQueues(t, "", natsgrant.CatchupQueue)
	r.awaitTurn(t)
	r.advance(t, time.Second-time.Millisecond)
	testwait.Until(t, "the replica to have done what is due", func() (time.Time, bool) {
		turn := *r.waits.turn.Load()
		return turn, turn.After(r.clock.Now()) || len(r.service.Queues()) == 1
	})
	require.Equal(t, []string{"", natsgrant.CatchupQueue}, r.queuesOn(t, s.server), "1 ms before the second is over")
	r.advance(t, time.Millisecond)
	testwait.Until(t, "the server to hold the shared subscription alone", func() ([]string, bool) {
		queues := r.queuesOn(t, s.server)
		return queues, slices.Equal(queues, shares)
	})
}

func (h *hub) awayFrom(t *testing.T, r *replica) (url string) {
	t.Helper()
	home := r.service.AnsweringLogin().ConnectedServerName()
	i := slices.IndexFunc(h.store.Servers, func(server *testnats.Server) bool { return server.Name() != home })
	return h.store.Servers[i].URL()
}

func (h *hub) explainLosses(t *testing.T, r *replica, clients ...*client) {
	t.Helper()
	var mu sync.Mutex
	writes, outcomes := map[string][]string{}, map[string]string{}
	keep := func(subject string, note func(*natsgo.Msg)) {
		_, err := h.admin.Subscribe(subject, func(msg *natsgo.Msg) {
			mu.Lock()
			defer mu.Unlock()
			note(msg)
		})
		require.NoError(t, err)
	}
	keep("$KV."+native.PresenceBucket+".>", func(write *natsgo.Msg) {
		var record native.Presence
		if json.Unmarshal(write.Data, &record) == nil {
			writes[record.Title] = append(writes[record.Title], write.Reply)
		}
	})
	keep(natsgrant.CatchupStoreInbox+".>", func(ack *natsgo.Msg) { outcomes[ack.Subject] = string(ack.Data) })
	require.NoError(t, h.admin.FlushWithContext(testnats.Context(t)))
	t.Cleanup(func() {
		t.Logf("%g heartbeats were unavailable", r.outcomes(t, "unavailable"))
		if !t.Failed() {
			return
		}
		mu.Lock()
		defer mu.Unlock()
		for _, c := range clients {
			c.mu.Lock()
			for id := range c.waiting {
				t.Logf("no answer to the request %s of %s, which the replica wrote %d times", id, c.sid, len(writes[id]))
				for _, reply := range writes[id] {
					t.Logf("the store answered that write with %q", outcomes[reply])
				}
			}
			c.mu.Unlock()
		}
	})
}

func TestNoHeartbeatIsLostWhileAReplicaJoinsTheQueue(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	r := startReplica(t, h.url)
	r.advance(t, catchup.ApartFor-time.Second)
	session, far := h.signIn(t, sessionA), signInKnown(t, h.awayFrom(t, r), sessionB)
	h.explainLosses(t, r, session, far)
	attends := r.service.AttendsSince()
	end := session.stream(t, 8)

	passOn := h.store.FreezeRoutes(t)
	t.Cleanup(passOn)
	r.advance(t, time.Second)
	testwait.Until(t, "the replica to have joined the queue", func() (string, bool) {
		queues, turn := r.service.Queues(), r.waits.turn.Load()
		return fmt.Sprintf("%q", queues), slices.Equal(queues, shares) || len(queues) == 2 && turn.After(r.clock.Now())
	})
	require.NoError(t, r.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
	var sentAsBefore []<-chan asked
	for i := range 8 {
		sentAsBefore = append(sentAsBefore, far.begin(t, fmt.Sprint(i)))
	}
	require.NoError(t, far.conn.FlushWithContext(testnats.Context(t)))
	passOn()
	expired := time.After(answeredWithin)
	for i, answered := range sentAsBefore {
		select {
		case got := <-answered:
			require.NoError(t, got.err)
			require.Equal(t, native.HeartbeatPresenceStands, got.answer.Presence)
		case <-expired:
			require.Fail(t, "a heartbeat is lost", "number %d of those that a server sent before it knew that the replica is in the queue", i)
		}
	}

	require.Equal(t, overlap, r.awaitTurn(t))
	r.endOverlap(t, h)
	r.awaitQueues(t, shares...)
	require.Positive(t, end())
	for _, c := range []*client{session, far} {
		require.Equal(t, native.HeartbeatPresenceStands, c.beat(t, "a1").Presence)
	}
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
	written := strings.Count(r.logs.Lines(refusal), "\n")
	require.Contains(t, []int{2, 3}, written, "one error for the first connection, and one or two for the next: %s", r.logs)

	require.NoError(t, server.Reload(t, hubUsers(t, natsgrant.CatchupAnswer())))
	r.lose(t, url, server)
	require.Equal(t, apart, r.service.Queues())
	swallowShare(t, url)
	s.requireStands(t, session, 20)
	require.Equal(t, written, strings.Count(r.logs.Lines(refusal), "\n"), "%s", r.logs)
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
	r.clock.AwaitArmedCountAt(t, "the end of each write", r.clock.Now().Add(storeTimeout), heartbeats)
	r.advance(t, storeTimeout)
	r.awaitOutcomes(t, "unavailable", heartbeats)
	require.Equal(t, apart, r.service.Queues())
	require.NoError(t, r.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
	require.Equal(t, heartbeats, session.heard(t), "a heartbeat whose write stood was answered a second time")
	healthy.awaitOutcomes(t, "stands", heartbeats)
	require.Contains(t, fmt.Sprint(r.service.Failure()), "deadline exceeded", "a failed write has to hold the service's record back")
}

func TestAFailedWriteSendsASessionAwayOnlyWhereTheQueueTookItsHeartbeat(t *testing.T) {
	t.Parallel()
	nothing := func(*replica, *testing.T) {}
	for name, row := range map[string]struct {
		before, after   func(*replica, *testing.T)
		writes, answers int
	}{
		"its own subscription, which has ended since": {nothing, (*replica).share, 1, 0},
		"both":      {(*replica).joinQueue, nothing, 2, 1},
		"the queue": {(*replica).share, nothing, 1, 1},
	} {
		t.Run("taken by "+name, func(t *testing.T) {
			t.Parallel()
			s := startHeldStore(t)
			r := startReplica(t, s.url)
			session := signIn(t, s.url, sessionA)
			r.advance(t, catchup.ApartFor-time.Second)
			row.before(r, t)
			answered := session.begin(t, "a1")
			var writes []*natsgo.Msg
			for range row.writes {
				writes = append(writes, testwait.Receive(t, "a write to reach the store", s.writes))
			}
			row.after(r, t)
			for _, write := range writes {
				require.NoError(t, write.Respond([]byte(`{"error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`)))
			}
			r.awaitOutcomes(t, "unavailable", float64(row.writes))
			require.NoError(t, r.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
			require.Equal(t, row.answers, session.heard(t))
			if row.answers > 0 {
				requireUnavailable(t, testwait.Receive(t, "the answer to a write that failed", answered).answer)
			}
		})
	}
}

func TestAReplicaWithNoPlaceSendsASessionAwayOnlyWhereTheQueueTookItsHeartbeat(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		before  func(*replica, *testing.T)
		answers int
	}{
		"its own subscription": {func(*replica, *testing.T) {}, 0},
		"the queue":            {(*replica).share, 1},
	} {
		t.Run("taken by "+name, func(t *testing.T) {
			t.Parallel()
			s := startHeldStore(t)
			r := startReplica(t, s.url)
			row.before(r, t)
			session := signIn(t, s.url, sessionA)
			for i := range writesAtOnce {
				session.begin(t, fmt.Sprint(i))
			}
			var writes []*natsgo.Msg
			for range writesAtOnce {
				writes = append(writes, testwait.Receive(t, "a write to reach the store", s.writes))
			}
			above := session.begin(t, "above")
			const placeTimeout = time.Second
			r.clock.AwaitArmedAt(t, "the wait of the heartbeat above the limit for a place", r.clock.Now().Add(placeTimeout))
			r.advance(t, placeTimeout)
			r.awaitOutcomes(t, "no_place", 1)
			require.NoError(t, r.service.AnsweringLogin().FlushWithContext(testnats.Context(t)))
			require.Equal(t, row.answers, session.heard(t))
			if row.answers > 0 {
				requireUnavailable(t, testwait.Receive(t, "the answer of the heartbeat above the limit", above).answer)
			}
			for _, write := range writes {
				confirm(t, write)
			}
		})
	}
}

func TestAReplicaCountsWhatASubscriptionDroppedBeforeItEnds(t *testing.T) {
	t.Parallel()
	const counter = "envoy_catchup_heartbeats_dropped_total"
	s := startHeldStore(t)
	r := startReplica(t, s.url)
	r.joinQueue(t)
	release := r.service.HoldRequests()
	defer release()
	require.NoError(t, r.service.LimitPending(1))
	for range 4 {
		require.NoError(t, s.admin.Publish(heartbeatSubject(t, sessionA), []byte("{}")))
	}
	for _, conn := range []*natsgo.Conn{s.admin, r.service.AnsweringLogin()} {
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
	}
	dropped := r.service.Dropped()
	require.Positive(t, dropped)
	require.Zero(t, r.metric(t, counter), "the replica counted before its own subscription ended")
	r.advance(t, overlap)
	r.awaitQueues(t, shares...)
	require.EqualValues(t, dropped, r.metric(t, counter))
	require.ErrorContains(t, r.service.Failure(), "the replica dropped heartbeats", "what was dropped has to hold the service's record back")
}

func TestAnOldLoginSendsNoSessionAwayWhileTheNextTakesEveryHeartbeat(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, hubUsers(t, natsgrant.CatchupAnswer()), nil, true)
	s := heldStoreOf(t, url)
	r := startReplica(t, url)
	session := signIn(t, url, sessionA)
	r.advance(t, r.untilRenewal()-31*time.Second)
	r.lose(t, url, server)
	r.advance(t, r.untilRenewal()-time.Second)
	session.begin(t, "a1")
	testwait.Receive(t, "the write that stays unconfirmed", s.writes)
	r.advance(t, time.Second)
	r.awaitOverlap(t)
	require.Equal(t, apart, r.service.Queues())
	r.advance(t, overlap)
	s.awaitOneReplica(t)
	r.advance(t, storeTimeout-overlap)
	r.awaitOutcomes(t, "unavailable", 1)
	r.awaitClosed(t, 2)
	require.Zero(t, session.heard(t))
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

func TestAStopAfterTheAnsweringConnectionIsClosedForGoodEndsAtOnceAndSaysSo(t *testing.T) {
	t.Parallel()
	for name, joined := range map[string]bool{"before it joins the queue": false, "with both subscriptions": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := startReplica(t, startHeldStore(t).url)
			if joined {
				r.joinQueue(t)
			}
			r.service.CloseAnsweringLogin()
			r.awaitAttending(t, false)
			began := time.Now()
			require.ErrorIs(t, r.stop(t), natsgo.ErrConnectionClosed)
			require.Less(t, time.Since(began), catchup.StopLimit/2)
		})
	}
}

func TestAReplicaThatLosesBothRightsToHeartbeatsEnds(t *testing.T) {
	t.Parallel()
	server, url := testnats.StartConfig(t, hubUsers(t, natsgrant.CatchupAnswer()), nil, true)
	heldStoreOf(t, url)
	r := startReplica(t, url)
	r.joinQueue(t)
	lacking := natsgrant.CatchupAnswer()
	lacking.Subscribe = []string{"nowhere"}
	require.NoError(t, server.Reload(t, hubUsers(t, lacking)))
	err := testwait.Receive(t, "the replica to end", r.ended)
	r.ended <- err
	require.ErrorIs(t, err, natsgo.ErrPermissionViolation)
	require.ErrorContains(t, err, "using queue")
}

//nolint:paralleltest // it reads every goroutine of the process (awaitInWave, awaitIdle), and one of another test would count as its own.
func TestAGoodbyeThatTwoReplicasTakeEndsTheSessionWithinItsLiveWindow(t *testing.T) {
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
	awaitInWave(t, 2)
	require.Equal(t, 2, stored.count())
	left := s.clock.Now()
	s.clock.Advance(storeTimeout - time.Second)
	testwait.Receive(t, "the wave of the second replica", waves)()
	second.awaitOutcomes(t, "stands", 1)
	second.awaitOutcomes(t, "ended", 1)

	awaitIdle(t)
	for range 30 {
		s.clock.Advance(noteEvery)
	}
	awaitIdle(t)
	for _, r := range []*replica{first, second} {
		_, err := presence.Write(testnats.Context(t), r.service.StorageLogin(), string(sessionB), presenceOf(sessionB, "b1"))
		require.NoError(t, err)
	}
	require.Equal(t, 4+2, stored.count(), "a replica writes the presence of a session that has left again")
	if at, looksLive := stored.last(string(sessionA)); looksLive {
		require.LessOrEqual(t, at.Sub(left), storeTimeout, "how long after the session left its presence was stored last, and it looks live for %s from then", contracts.SessionLiveWindow)
	}
}
