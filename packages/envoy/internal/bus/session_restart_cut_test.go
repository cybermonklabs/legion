package bus

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const restartTimeLimit = 5 * time.Second

func TestARestartCutOnItsKeptConsumerSkipsNoMessage(t *testing.T) {
	t.Parallel()
	const (
		firstAnswer  = "before the first update's answer"
		betweenBoth  = "between the two updates"
		secondAnswer = "before the second update's answer"
	)
	for i, row := range []struct {
		cut     string
		resumed bool
	}{
		{firstAnswer, false}, {firstAnswer, true},
		{betweenBoth, false}, {betweenBoth, true},
		{secondAnswer, false}, {secondAnswer, true},
	} {
		t.Run(fmt.Sprintf("%s, the next registration has a resume point %t", row.cut, row.resumed), func(t *testing.T) {
			t.Parallel()
			owner, following := sessionConsumersOnStream(t)
			hold := testnats.StartReplyHold(t, testnats.URL(t))
			ending, err := ConnectSessionConsumers([]string{hold.URL()}, 0, nil, answered(t, WithReconnectWait(cutReconnectWait))...)
			if err != nil {
				t.Fatalf("connect the listener that ends: %v", err)
			}
			t.Cleanup(ending.Close)
			ending.ackWait = following.ackWait
			ctx := testwait.Context(t)
			session, topic := fmt.Sprintf("ses_cut_kept_%d", i), "notifications.github.o.r.push"
			filters := []string{contracts.LegacyAgentSubject(session), topic}
			if _, err := ending.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, topic, "unseen")
			pull := pullSession(t, ending, session)
			requireNext(t, pull, unseen, "the message the session never sees")
			pull.Stop()
			waitForAckPending(t, ending, session, 1)

			cutAtTheAnswer := func() {
				update := hold.Hold(consumerAPI("CREATE", fixedName(t, session)))
				go func() {
					select {
					case <-update.Withheld():
						hold.Cut()
					case <-ctx.Done():
					}
				}()
			}
			left := requeueAckWait
			switch row.cut {
			case firstAnswer:
				cutAtTheAnswer()
			case betweenBoth:
				ending.SetRequeueHold(func(context.Context) error { hold.Cut(); return nil })
			case secondAnswer:
				left = following.ackWait
				ending.SetRequeueHold(func(context.Context) error { cutAtTheAnswer(); return nil })
			}
			if start, err := ending.RestartAtFloor(ctx, session, filters); err == nil {
				t.Fatalf("control: the restart cut %s = %+v, want an error", row.cut, start)
			}
			ending.Close()
			requireAckWait(t, following, session, left)

			asked := uint64(0)
			if row.resumed {
				asked = unseen + 1
			}
			if _, err := following.Ensure(ctx, session, filters, asked); err != nil {
				t.Fatalf("the registration at the next listener: %v", err)
			}
			later := publishStored(t, owner, topic, "later")
			if _, err := following.RestartAtFloor(ctx, session, filters); err != nil {
				t.Fatalf("the next listener's restart: %v", err)
			}
			requireAckWait(t, following, session, following.ackWait)
			again := pullSession(t, following, session)
			for _, seq := range []uint64{unseen, later} {
				requireNext(t, again, seq, "the next listener delivers what the session never saw, then the new message")
			}
		})
	}
}

func TestARestartStoppedBeforeItsCreateSkipsNoMessage(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name            string
		past, elsewhere bool
	}{
		{name: "the next registration has no resume point"},
		{name: "the next registration's resume point is past the unseen message", past: true},
		{name: "a registration at another listener comes between the delete and the create", past: true, elsewhere: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, stopping := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			session, topic := fmt.Sprintf("ses_stopped_before_create_%d", i), "notifications.github.o.r.push"
			filters := []string{contracts.LegacyAgentSubject(session), topic}
			if _, err := stopping.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, topic, "unseen")
			pull := pullSession(t, stopping, session)
			requireNext(t, pull, unseen, "the message the session never sees")
			asked := uint64(0)
			if row.past {
				finished := publishStored(t, owner, topic, "finished")
				if err := requireNext(t, pull, finished, "a later message the session finishes").Ack(); err != nil {
					t.Fatalf("ack: %v", err)
				}
				asked = finished + 1
			}
			pull.Stop()
			waitForAckPending(t, stopping, session, 1)

			following, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t)...)
			if err != nil {
				t.Fatalf("connect the next listener: %v", err)
			}
			t.Cleanup(following.Close)
			following.ackWait = pastTheDeadline(t)
			var registered error
			register := func() { _, registered = following.Ensure(ctx, session, filters, asked) }

			relay, stop := context.WithCancel(ctx)
			defer stop()
			stopping.SetDeleteAnswerFault(func(string) error {
				if row.elsewhere {
					register()
				} else {
					stop()
				}
				return nil
			})
			start, err := stopping.RestartAtFloor(relay, session, append(filters, "notifications.github.o.r.issue"))
			if !row.elsewhere {
				if !errors.Is(err, context.Canceled) {
					t.Fatalf("control: the restart stopped at its delete's answer = %+v, %v; want its relay's cancellation", start, err)
				}
				if _, err := stopping.Info(ctx, session); !errors.Is(err, ErrSessionConsumerNotFound) {
					t.Fatalf("control: the consumer after the stopped restart: %v; want none, so that the next registration creates it", err)
				}
				stopping.Close()
				register()
			}
			if registered != nil {
				t.Fatalf("the registration at the next listener: %v", registered)
			}
			publishStored(t, owner, topic, "later")
			requireNext(t, pullSession(t, following, session), unseen, "the next listener delivers the message the session never saw")
		})
	}
}

func holdOneUnderAWaitingPull(t *testing.T, owner *Client, consumers *SessionConsumers, session, subject string) uint64 {
	t.Helper()
	held := publishStored(t, owner, subject, "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message the restart finds awaiting an ack")
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	return held
}

func requireMadeAgain(t *testing.T, consumers *SessionConsumers, session string, filters []string) {
	t.Helper()
	start, err := consumers.RestartAtFloor(testwait.Context(t), session, append(filters, "notifications.github.o.r.push"))
	if err != nil || !start.Created {
		t.Fatalf("control: RestartAtFloor = %+v, %v; want the consumer made again", start, err)
	}
}

func TestALaterCreateAfterARestartHandsNoFinishedMessageAgain(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_restart_then_removed"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
	requireMadeAgain(t, consumers, session, filters)
	pull := pullSession(t, consumers, session)
	if err := requireNext(t, pull, held, "the message held across the restart").Ack(); err != nil {
		t.Fatalf("ack the held message: %v", err)
	}
	finished := publishStored(t, owner, filters[0], "finished")
	if err := requireNext(t, pull, finished, "a message the session finishes after the restart").Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckPending(t, consumers, session, 0)
	name, ok := SessionConsumerName(session)
	if !ok {
		t.Fatalf("no consumer name for %s", session)
	}
	if _, err := consumers.delete(ctx, name); err != nil {
		t.Fatalf("remove the consumer with no resume record written: %v", err)
	}
	later := publishStored(t, owner, filters[0], "later")
	if _, err := consumers.Ensure(ctx, session, filters, finished+1); err != nil {
		t.Fatalf("the later create: %v", err)
	}
	requireNext(t, pullSession(t, consumers, session), later, "the later create hands no finished message again")
}

func TestARestartLeavesAnotherWritersResumeRecord(t *testing.T) {
	t.Parallel()
	for i, row := range []struct {
		name             string
		duringTheRestart bool
	}{
		{"written before the restart", false},
		{"written after the restart's own", true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			session := fmt.Sprintf("ses_restart_keeps_record_%d", i)
			filters := []string{contracts.LegacyAgentSubject(session)}
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			publishStored(t, owner, contracts.LegacyAgentSubject("ses_restart_bystander"), "so that the floor is above 0")
			holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
			var written error
			write := func() { _, written = consumers.recordResumeFloorAt(ctx, session, 0) }
			if row.duringTheRestart {
				consumers.SetDeleteAnswerFault(func(string) error { write(); return nil })
			} else {
				write()
			}
			requireMadeAgain(t, consumers, session, filters)
			if written != nil {
				t.Fatalf("write the other record: %v", written)
			}
			state, err := consumers.streamState(ctx)
			if err != nil {
				t.Fatalf("stream state: %v", err)
			}
			if floor, ok, err := consumers.resumeFloor(ctx, session, state.id); err != nil || !ok || floor != 0 {
				t.Fatalf("the resume record after the restart = floor %d, held %t, %v; want the other writer's floor 0", floor, ok, err)
			}
		})
	}
}

func TestARestartThatCannotRecordItsFloorDeletesNothing(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_restart_unrecorded"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	before := waitForAckPending(t, consumers, session, 1)

	unwritten := errors.New("the resume record was not written")
	consumers.recordFault = func(string) error { return unwritten }
	if start, err := consumers.RestartAtFloor(ctx, session, append(filters, "notifications.github.o.r.push")); !errors.Is(err, unwritten) {
		t.Fatalf("RestartAtFloor whose record cannot be written = %+v, %v; want that failure", start, err)
	}
	if after := consumerInfo(t, consumers, session); !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer created at %s was made again at %s, want it left as it was", before.Created, after.Created)
	}
}

func clusterSessionConsumers(t *testing.T, cluster *testnats.Cluster) (*Client, *SessionConsumers) {
	t.Helper()
	owner := startOnCluster(t, cluster, answered(t, WithReplicas(3))...)
	consumers, err := ConnectSessionConsumers(cluster.URLs(), 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	return owner, consumers
}

func restartOnACluster(t *testing.T, consumers *SessionConsumers, sessionID string, filters []string) SessionConsumerStart {
	t.Helper()
	ctx := testwait.Context(t)
	for {
		try, cancel := context.WithTimeout(ctx, restartTimeLimit)
		start, err := consumers.RestartAtFloor(try, sessionID, filters)
		unanswered := try.Err() != nil
		cancel()
		if err == nil {
			return start
		}
		if !unanswered || ctx.Err() != nil {
			t.Fatalf("restart at floor: %v", err)
		}
		t.Logf("the cluster left a call of the restart unanswered for %s, so it is made again: %v", restartTimeLimit, err)
	}
}

func pullOnACluster(t *testing.T, consumers *SessionConsumers, sessionID string) *SessionPull {
	t.Helper()
	testnats.AwaitConsumerCopies(t, consumers.client.JS(), Stream, fixedName(t, sessionID), 3)
	return pullSession(t, consumers, sessionID)
}

func TestRepliesAroundARestartThatMakesTheConsumerAgainLoseNoMessageAfterAChangeOfLeader(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	for _, tc := range []struct{ name, session, reply string }{
		{"progresses", "ses_stray_progress", "+WPI"},
		{"naks with a delay", "ses_stray_nak", `-NAK {"delay": 3600000000000}`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := clusterSessionConsumers(t, cluster)
			ctx := testwait.Context(t)
			agent := contracts.LegacyAgentSubject(tc.session)
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, []string{agent}, 0)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			lower, higher := publishStored(t, owner, agent, "lower"), publishStored(t, owner, agent, "higher")
			pull := pullOnACluster(t, consumers, tc.session)
			requireNext(t, pull, lower, "the message the session never sees")
			held := requireNext(t, pull, higher, "the message another listener still answers for")
			pull.Stop()
			before := waitForAckPending(t, consumers, tc.session, 2)

			reply := func() error {
				return errors.Join(
					owner.Conn.Publish(held.SessionAcker.(sessionAck).msg.Reply, []byte(tc.reply)),
					owner.Conn.FlushWithContext(ctx))
			}
			if err := reply(); err != nil {
				t.Fatalf("reply before the restart: %v", err)
			}
			restarting, end := context.WithCancel(ctx)
			defer end()
			replied := make(chan error, 1)
			go func() {
				var err error
				for err == nil && restarting.Err() == nil {
					err = reply()
				}
				replied <- errors.Join(err, reply())
			}()
			restartOnACluster(t, consumers, tc.session, []string{agent, "notifications.github.o.r.push"})
			end()
			if err := testwait.Receive(t, "the last reply after the restart", replied); err != nil {
				t.Fatalf("the replies during and after the restart: %v", err)
			}
			if after := consumerInfo(t, consumers, tc.session); after.Created.Equal(before.Created) {
				t.Fatalf("control: the restart kept the consumer created at %s, want it made again for the changed filter", before.Created)
			}
			moveConsumerLeader(t, owner.Conn, owner.JS(), fixedName(t, tc.session))

			later := publishStored(t, owner, agent, "later")
			again := pullOnACluster(t, consumers, tc.session)
			for _, seq := range []uint64{lower, higher, later} {
				requireNext(t, again, seq, "the session gets each message that it has not finished")
			}
		})
	}
}

func TestARestartAfterAChangeOfLeaderStartsAtItsConsumersOwnStart(t *testing.T) {
	t.Parallel()
	cluster := testnats.StartCluster(t, 3)
	for _, tc := range []struct {
		name, session, topic string
		follows              []string
		madeAgain            bool
	}{
		{name: "it keeps the consumer", session: "ses_leader_kept", topic: "notifications.github.o.kept.push"},
		{name: "it makes the consumer again for a changed filter", session: "ses_leader_again", topic: "notifications.github.o.again.push", follows: []string{"notifications.github.o.again.issue"}, madeAgain: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := clusterSessionConsumers(t, cluster)
			ctx := testwait.Context(t)
			filters := []string{contracts.LegacyAgentSubject(tc.session), tc.topic}
			var before uint64
			for i := range 3 {
				before = publishStored(t, owner, tc.topic, fmt.Sprintf("before the session's start %d", i))
			}
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, filters, before+1)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			unseen := publishStored(t, owner, tc.topic, "unseen")
			pull := pullOnACluster(t, consumers, tc.session)
			requireNext(t, pull, unseen, "the message the session never sees")
			pull.Stop()
			waitForAckPending(t, consumers, tc.session, 1)

			moveConsumerLeader(t, owner.Conn, owner.JS(), fixedName(t, tc.session))
			led := waitForAckPending(t, consumers, tc.session, 1)
			if led.AckFloor.Stream != 0 {
				t.Fatalf("control: the new leader reports the ack floor %d, want 0, as a leader does that does not hold the start of a consumer that never had an ack", led.AckFloor.Stream)
			}

			if start := restartOnACluster(t, consumers, tc.session, append(filters, tc.follows...)); start.StartSeq != before+1 {
				t.Fatalf("the restart = %+v; want the consumer's own start, %d", start, before+1)
			}
			if after := consumerInfo(t, consumers, tc.session); after.Created.Equal(led.Created) == tc.madeAgain {
				t.Fatalf("control: the consumer created at %s is now the one created at %s, want made again %t", led.Created, after.Created, tc.madeAgain)
			}
			requireNext(t, pullOnACluster(t, consumers, tc.session), unseen, "the session's first message; a start from the server's own floor delivers the ones stored before the session's start")
		})
	}
}
