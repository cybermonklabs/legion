//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/consumernames"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAPullWaitsForNoReturnedMessageBehindANewerOne(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_none_returned"
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	waitForAckPending(t, consumers, session, 1)
	consumers.SetRequeueFault(func() bool { return true })
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.Requeued != 1 {
		t.Fatalf("RestartAtFloor = %+v, %v; want one message to put back", start, err)
	}
	later := publishStored(t, owner, filters[0], "later")
	again := pullSession(t, consumers, session)
	if came, err := again.AwaitRequeued(ctx, start); err != nil || came != 0 {
		t.Fatalf("AwaitRequeued = %d, %v; want 0: the server put nothing back", came, err)
	}
	requireNext(t, again, later, "the newer message, kept for the first Next")
}

func TestARestartWhoseConsumerIsRemovedUnderItLosesNoMessage(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		plant func(*SessionConsumers, func())
	}{
		{"before its first update", func(s *SessionConsumers, remove func()) {
			s.SetRequeueFault(func() bool { remove(); return false })
		}},
		{"between its two updates", func(s *SessionConsumers, remove func()) {
			s.SetRequeueHold(func(context.Context) error { remove(); return nil })
		}},
	} {
		for _, mode := range []string{"fixed", "fresh"} {
			t.Run(row.name+"/"+mode, func(t *testing.T) {
				t.Parallel()
				var owner *Client
				var consumers *SessionConsumers
				if mode == "fresh" {
					owner, consumers, _ = freshSessionConsumersOnStream(t)
				} else {
					owner, consumers = sessionConsumersOnStream(t)
				}
				ctx := testwait.Context(t)
				const session = "ses_removed_under_restart"
				filters := []string{contracts.LegacyAgentSubject(session)}
				created, err := consumers.Ensure(ctx, session, filters, 0)
				if err != nil {
					t.Fatalf("ensure: %v", err)
				}
				held := publishStored(t, owner, filters[0], "held")
				pull := pullSessionNamed(t, consumers, session, created.Name)
				requireNext(t, pull, held, "the message stored for the session")
				pull.Stop()
				waitForAckPending(t, consumers, session, 1)
				row.plant(consumers, func() {
					if err := owner.JS().DeleteConsumer(Stream, created.Name); err != nil {
						t.Errorf("remove the consumer under the restart: %v", err)
					}
				})
				start, err := consumers.RestartAtFloor(ctx, session, filters)
				if err != nil || !start.Created || start.StartSeq != held {
					t.Fatalf("RestartAtFloor = %+v, %v; want the consumer created again at the unconfirmed message %d", start, err, held)
				}
				requireNext(t, pullSessionNamed(t, consumers, session, start.Name), held, "the unconfirmed message, which the removed consumer still owed")
			})
		}
	}
}

func TestARestartLeavesNoShortAckWaitUnderAnotherRelaysPull(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_pull_after_check"
	filters := []string{contracts.LegacyAgentSubject(session)}
	created, err := consumers.Ensure(ctx, session, filters, 0)
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := publishStored(t, owner, filters[0], "held")
	pull := pullSession(t, consumers, session)
	requireNext(t, pull, held, "the message stored for the session")
	pull.Stop()
	checked := waitForAckPending(t, consumers, session, 1)

	other := pullSessionNamed(t, consumers, session, created.Name)
	waitUntil(t, "the other relay's pull request to wait", func() (bool, string) {
		waiting := consumerInfo(t, consumers, session).NumWaiting
		return waiting > 0, fmt.Sprintf("NumWaiting %d", waiting)
	})
	if _, cause, past, err := consumers.keepAtFloor(ctx, session, created.Name, checked, SessionConsumerFilters(SessionOwnSubjects(session), filters), consumers.joinStreamRead()); err != nil || cause != recreateWaitingRequest || past != nil {
		t.Fatalf("keepAtFloor, whose check read no waiting request before another relay's pull came = %q, %+v, %v; want the consumer made again for %q", cause, past, err, recreateWaitingRequest)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	later := publishStored(t, owner, filters[0], "later")
	for again := 0; ; again++ {
		if msg := next(t, other); msg.StreamSeq == later {
			break
		}
		if again == 2 {
			t.Fatalf("the other relay was handed the unacknowledged message %d times more, want at most twice", again+1)
		}
	}
	other.Stop()

	stopped, stop := context.WithCancel(ctx)
	defer stop()
	consumers.SetRequeueHold(func(ctx context.Context) error {
		stop()
		return context.Cause(ctx)
	})
	waitUntil(t, "the other relay's pull request to go", func() (bool, string) {
		waiting := consumerInfo(t, consumers, session).NumWaiting
		return waiting == 0, fmt.Sprintf("NumWaiting %d", waiting)
	})
	if start, err := consumers.RestartAtFloor(stopped, session, filters); !errors.Is(err, context.Canceled) {
		t.Fatalf("RestartAtFloor stopped between its two updates = %+v, %v; want its caller's cancellation", start, err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
}

func TestARestartThatOutlivesItsRelayKeepsATopicAnotherListenerAdded(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"fixed", "fresh"} {
		t.Run(mode, func(t *testing.T) {
			t.Parallel()
			var owner *Client
			var consumers *SessionConsumers
			var options []ConnectOption
			if mode == "fresh" {
				owner, consumers, _ = freshSessionConsumersOnStream(t)
				options = append(options, WithConsumerNames(consumernames.ModeFresh))
			} else {
				owner, consumers = sessionConsumersOnStream(t)
			}
			other, err := ConnectSessionConsumers([]string{testnats.URL(t)}, 0, nil, answered(t, options...)...)
			if err != nil {
				t.Fatalf("connect the other listener's session consumers: %v", err)
			}
			t.Cleanup(other.Close)
			other.ackWait = consumers.ackWait
			ctx := testwait.Context(t)
			session := "ses_topic_added_" + mode
			filters := []string{contracts.LegacyAgentSubject(session)}
			wider := append(slices.Clone(filters), "notifications.github.example.repository.pr.1")
			created, err := consumers.Ensure(ctx, session, filters, 0)
			if err != nil {
				t.Fatalf("ensure: %v", err)
			}
			held := publishStored(t, owner, filters[0], "held")
			pull := pullSessionNamed(t, consumers, session, created.Name)
			requireNext(t, pull, held, "the message stored for the session")
			pull.Stop()
			waitForAckPending(t, consumers, session, 1)

			relay, end := context.WithCancel(ctx)
			defer end()
			var added error
			consumers.SetRequeueHold(func(relay context.Context) error {
				added = other.UpdateFilter(ctx, session, wider)
				end()
				return context.Cause(relay)
			})
			start, err := consumers.RestartAtFloor(relay, session, filters)
			if added != nil {
				t.Fatalf("the other listener's topic: %v", added)
			}
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("RestartAtFloor of a relay that ended between its two updates = %+v, %v; want its caller's cancellation", start, err)
			}
			want := SessionConsumerFilters(SessionOwnSubjects(session), wider)
			if got := consumerInfo(t, other, session).Config.FilterSubjects; !slices.Equal(got, want) {
				t.Errorf("after the ended relay's second update the consumer filters on %v, want the other listener's %v", got, want)
			}
			requireAckWait(t, other, session, consumers.ackWait)
		})
	}
}

func TestARestartThatOutlivesItsRelayKeepsItsPlaceWhereItsConsumerIsGone(t *testing.T) {
	t.Parallel()
	const session = "ses_gone_under_ended_relay"
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	filters := []string{contracts.LegacyAgentSubject(session)}
	if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	held := holdOneUnderAWaitingPull(t, owner, consumers, session, filters[0])
	relay, end := context.WithCancel(ctx)
	defer end()
	var removed error
	consumers.SetRequeueHold(func(relay context.Context) error {
		removed = owner.JS().DeleteConsumer(Stream, fixedName(t, session))
		end()
		return context.Cause(relay)
	})
	if start, err := consumers.RestartAtFloor(relay, session, filters); err == nil || removed != nil {
		t.Fatalf("RestartAtFloor of a relay that ended as its consumer was removed (%v) = %+v, want an error", removed, start)
	}
	consumers.SetRequeueHold(nil)

	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("the next relay's RestartAtFloor = %+v, %v; want the consumer created at the unconfirmed message %d", start, err, held)
	}
	requireNext(t, pullSession(t, consumers, session), held, "the unconfirmed message, which the removed consumer still owed")
}

func TestAnAcknowledgementOfAnEarlierDeliveryHidesNoMissingMessage(t *testing.T) {
	t.Parallel()
	const returned, missing = 0, 1
	for _, row := range []struct {
		name  string
		acked []int
		want  int
	}{
		{name: "no acknowledgement", want: 1},
		{name: "of the one that came", acked: []int{returned}, want: 1},
		{name: "of the missing one, which a leader answers too whose replicas have yet to store that of the other", acked: []int{missing}, want: 1},
		{name: "of both", acked: []int{returned, missing}, want: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			const session = "ses_late_ack"
			filters := []string{contracts.LegacyAgentSubject(session)}
			if _, err := consumers.Ensure(ctx, session, filters, 0); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			stored := []uint64{returned: publishStored(t, owner, filters[0], "returned"), missing: publishStored(t, owner, filters[0], "missing")}
			pull := pullSession(t, consumers, session, PullRequeued(len(stored)))
			var held []SessionMessage
			for _, want := range stored {
				held = append(held, requireNext(t, pull, want, "the messages stored for the session"))
			}
			pull.Stop()
			if err := held[returned].NakWithDelay(0); err != nil {
				t.Fatalf("return the message at %d: %v", stored[returned], err)
			}
			waitForAckPending(t, consumers, session, len(stored))
			consumers.SetRequeueFault(func() bool { return true })
			start, err := consumers.RestartAtFloor(ctx, session, filters)
			if err != nil || start.Requeued != len(stored) {
				t.Fatalf("RestartAtFloor = %+v, %v; want %d messages to put back", start, err, len(stored))
			}
			came, err := pullSession(t, consumers, session, PullRequeued(start.Requeued)).AwaitRequeued(ctx, start)
			if err != nil || came != 1 {
				t.Fatalf("AwaitRequeued = %d, %v; want only the one at %d", came, err, stored[returned])
			}
			for _, acked := range row.acked {
				if err := owner.Conn.Publish(held[acked].SessionAcker.(sessionAck).msg.Reply, nil); err != nil {
					t.Fatalf("acknowledge the first delivery of the message at %d: %v", stored[acked], err)
				}
			}
			waitForAckPending(t, consumers, session, len(stored)-len(row.acked))

			if got, err := consumers.NotReturned(ctx, start, came); err != nil || got != row.want {
				t.Errorf("NotReturned = %d, %v; want %d", got, err, row.want)
			}
		})
	}
}

func TestARestartWaitsForASecondUpdateThatTakesTheServerThreeSeconds(t *testing.T) {
	t.Parallel()
	const session, took = "ses_slow_second_update", 3100 * time.Millisecond
	ctx := testwait.Context(t)
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, relay.URL(), WithClock(fake))
	filters := []string{contracts.LegacyAgentSubject(session)}
	held := leaveOneUnconfirmed(t, owner, consumers, session, filters)

	holding, release := make(chan struct{}), make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	consumers.SetRequeueHold(func(ctx context.Context) error {
		relay.HoldNext(release)
		close(holding)
		return clock.Real().Sleep(ctx, requeueWait)
	})
	var start SessionConsumerStart
	ended := make(chan error, 1)
	go func() {
		var err error
		start, err = consumers.RestartAtFloor(ctx, session, filters)
		ended <- err
	}()
	testwait.Receive(t, "the server to answer the first update", holding)
	awaitSent(t, relay, 1, "the second update")
	if end, armed := fake.Now().Add(SessionConsumerCallTimeout), fake.Armed(); !slices.ContainsFunc(armed, end.Equal) {
		t.Fatalf("the second update's wait for its answer is not among the timers %v, want one at %v", armed, end)
	}
	fake.Advance(took)
	unhold()
	if err := testwait.Receive(t, "the restart to end once the server made its second update", ended); err != nil {
		t.Fatalf("the restart whose second update took the server %s = %v, want it done: each restart sends that update again, so the session would receive nothing", took, err)
	}
	consumers.SetRequeueHold(nil)
	if start.Created || !start.Redeliver || start.Requeued != 1 {
		t.Fatalf("the restart = %+v, want the consumer kept with its one message put back", start)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	requirePutBack(t, consumers, session, filters, start, held)
}

func TestARestartAfterOneWhoseFirstUpdateIsStillUnderWayPutsTheAckWaitBack(t *testing.T) {
	t.Parallel()
	const session = "ses_late_first_update"
	ctx := testwait.Context(t)
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, relay.URL(), WithClock(fake))
	filters := []string{contracts.LegacyAgentSubject(session)}
	held := leaveOneUnconfirmed(t, owner, consumers, session, filters)

	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	relay.HoldNext(release)
	giveUpUpdate(t, fake, func() { awaitSent(t, relay, 1, "the first update") }, func(call context.Context) error {
		_, err := consumers.RestartAtFloor(call, session, filters)
		return err
	})
	requireAckWait(t, consumers, session, consumers.ackWait)

	land := sync.OnceFunc(func() {
		unhold()
		testwait.Until(t, "the held update to land", func() (time.Duration, bool) {
			wait := consumerInfo(t, consumers, session).Config.AckWait
			return wait, wait == requeueAckWait
		})
	})
	consumers.SetRequeueFault(func() bool {
		land()
		return false
	})
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	if err != nil || start.Created || !start.Redeliver || start.Requeued != 1 {
		t.Fatalf("the next restart = %+v, %v; want the consumer kept with its one message put back", start, err)
	}
	land()
	requireAckWait(t, consumers, session, consumers.ackWait)
	pull := requirePutBack(t, consumers, session, filters, start, held)
	if err := clock.Real().Sleep(ctx, requeueWait); err != nil {
		t.Fatalf("give the server the time in which a short ack wait delivers the message again: %v", err)
	}
	later := publishStored(t, owner, filters[0], "later")
	requireNext(t, pull, later, "the new message, with no second copy of the unconfirmed one before it")
}

func TestARestartWhoseConsumerAnEarlierDeleteRemovesMakesItAgain(t *testing.T) {
	t.Parallel()
	const session = "ses_late_delete"
	ctx := testwait.Context(t)
	uri, name := testnats.URL(t), fixedName(t, session)
	deletes := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("DELETE", name))
	updates := testnats.StartUnansweredRelayOn(t, deletes.URL(), consumerAPI("CREATE", name))
	fake := clocktest.New(time.Now())
	owner, consumers := sessionConsumersThrough(t, uri, updates.URL(), WithClock(fake))
	filters := []string{contracts.LegacyAgentSubject(session)}
	held := leaveOneUnconfirmed(t, owner, consumers, session, filters)
	restart := func(call context.Context) error {
		_, err := consumers.RestartAtFloor(call, session, filters)
		return err
	}
	awaitRequests := func(what string, holds func(waiting int) bool) {
		t.Helper()
		waitUntil(t, what, func() (bool, string) {
			waiting := consumerInfo(t, consumers, session).NumWaiting
			return holds(waiting), fmt.Sprintf("NumWaiting %d", waiting)
		})
	}

	pull := pullSession(t, consumers, session)
	awaitRequests("a pull request to wait on the consumer", func(waiting int) bool { return waiting > 0 })
	deletes.Arm(1)
	giveUpUpdate(t, fake, func() { awaitSent(t, deletes, 1, "the delete of a consumer that a pull request waits on") }, restart)
	pull.Stop()
	awaitRequests("the stopped pull to leave no request", func(waiting int) bool { return waiting == 0 })
	updates.PassThenDrop(0, 1)
	giveUpUpdate(t, fake, func() { awaitSent(t, updates, 1, "the first update") }, restart)

	land := sync.OnceFunc(func() {
		if err := owner.JS().DeleteConsumer(Stream, name); err != nil {
			t.Errorf("land the unanswered delete under the restart: %v", err)
		}
	})
	consumers.SetRequeueFault(func() bool {
		land()
		return false
	})
	start, err := consumers.RestartAtFloor(ctx, session, filters)
	land()
	if err != nil || !start.Created || start.StartSeq > held {
		t.Fatalf("the restart under which the delete landed = %+v, %v; want the consumer made again at or before %d, the unconfirmed message", start, err, held)
	}
	requireNext(t, pullSession(t, consumers, session), held, "the message that awaited its ack when the delete was sent")
}

//nolint:paralleltest // every read of the process shares the count of open repeats.
func TestAConsumerReadEndsWithItsBudgetWhileItsRepeatsAreStuckAtTheirPublish(t *testing.T) {
	r := newUnansweredRead(t, "ses_repeats_stuck", clocktest.New(time.Now()))
	r.relay.Arm(16)
	read := r.begin(t)
	awaitSent(t, r.relay, 1, "the first request")
	stuck, release := make(chan struct{}, 2), make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	publish := func(context.Context) {
		stuck <- struct{}{}
		<-release
	}
	r.client.beforeConfirmedPublish.Store(&publish)
	moveTo(t, r.fake, r.start.Add(2*time.Second), "the first repeat")
	testwait.Receive(t, "the first repeat to be stuck at its publish", stuck)
	moveTo(t, r.fake, r.start.Add(3*time.Second), "the second repeat")
	testwait.Receive(t, "the second repeat to be stuck at its publish", stuck)
	moveTo(t, r.fake, r.start.Add(5*time.Second), "the budget's end")
	if info, err := read.await(t, "the read to end with its budget while both repeats are stuck"); info != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the read = %+v, %v; want deadline exceeded", info, err)
	}
	if open := len(openConsumerReadRepeats); open != 2 {
		t.Errorf("%d repeats are counted open while two are stuck, want 2", open)
	}
	free()
	untilNoRepeatIsOpen(t)
	r.requireLine(t, 3, false)
}

func TestACreateThatFailedBeforeItsPublishLeavesNoneUnderWay(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, session string
		cut           bool
	}{
		{name: "its context ended", session: "ses_create_ended_unsent"},
		{name: "its connection was lost", session: "ses_create_cut_unsent", cut: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sessionConsumersOnStream(t)
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, row.session)))
			client := relayedClient(t, relay)
			consumers, conn := sessionConsumersOn(client, 0, nil), client.Connection()
			_, create, err := consumers.Prepare(testwait.Context(t), row.session, []string{contracts.LegacyAgentSubject(row.session)}, 0, 0, false)
			if err != nil || create == nil {
				t.Fatalf("plan the consumer = %+v, %v; want a create to send", create, err)
			}
			ctx, end := context.WithCancel(testwait.Context(t))
			defer end()
			reached := make(chan struct{})
			before := func(requestCtx context.Context) {
				if requestCtx.Value(requestSentKey{}) == nil {
					return
				}
				if row.cut {
					relay.Cut()
					testwait.Until(t, "the connection to read RECONNECTING once it was cut", func() (nats.Status, bool) {
						status := conn.Status()
						return status, status == nats.RECONNECTING
					})
				} else {
					end()
				}
				close(reached)
			}
			client.beforeConfirmedPublish.Store(&before)
			subscriptions := conn.NumSubscriptions()
			sending := runCall(func() (SessionConsumerStart, error) { return create.Send(ctx) })
			testwait.Receive(t, "the create to stand before its publish", reached)
			untilSubscriptions(t, conn, subscriptions, "the create's try to end its reply subscription")
			end()
			if start, err := sending.await(t, "the create to end"); err == nil || relay.Sent() != 0 || consumers.CreateUnderWay(row.session) {
				t.Fatalf("a create that failed before its publish = %+v, %v with %d sent, under way %t; want an error, none sent and none under way",
					start, err, relay.Sent(), consumers.CreateUnderWay(row.session))
			}
			client.beforeConfirmedPublish.Store(nil)
			relay.Restore()
			if _, err := create.Send(testwait.Context(t)); err != nil || relay.Sent() != 1 {
				t.Fatalf("the create sent next = %v with %d sent, want the consumer made by one", err, relay.Sent())
			}
		})
	}
}

func TestACreateThatWasSentStaysUnderWayWhenItsWindowEndsBeforeItsFlush(t *testing.T) {
	t.Parallel()
	const pastEveryBuffer = 900 << 10
	for _, row := range []struct {
		name, session string
		leftBehind    bool
	}{
		{name: "after its publish", session: "ses_create_sent_unflushed"},
		{name: "while its publish waits for the socket", session: "ses_create_left_behind", leftBehind: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			sessionConsumersOnStream(t)
			relay := testnats.StartUnansweredRelayOn(t, testnats.URL(t), consumerAPI("CREATE", fixedName(t, row.session)))
			proxy := testnats.StartProxy(t, relay.URL(), testnats.ProxySmallClientWindow())
			client, err := Connect([]string{proxy.URL()}, answered(t)...)
			if err != nil {
				t.Fatalf("connect through the proxy: %v", err)
			}
			t.Cleanup(client.Close)
			t.Cleanup(proxy.Restore)
			consumers := sessionConsumersOn(client, 0, nil)
			filters := []string{contracts.LegacyAgentSubject(row.session), "notifications.team." + strings.Repeat("t", pastEveryBuffer)}
			_, create, err := consumers.Prepare(testwait.Context(t), row.session, filters, 0, 0, false)
			if err != nil || create == nil {
				t.Fatalf("plan the consumer = %+v, %v; want a create to send", create, err)
			}
			smallSendBuffer(t, client)
			relay.Arm(1)
			caller, end := context.WithCancel(testwait.Context(t))
			defer end()
			window := &laggingContext{Context: caller, deadline: time.Now().Add(time.Hour)}
			began := make(chan time.Time, 1)
			before := func(requestCtx context.Context) {
				if requestCtx.Value(requestSentKey{}) == nil {
					return
				}
				proxy.Freeze()
				ends := time.Now().Add(time.Second)
				if !row.leftBehind {
					window.deadline = ends
				}
				began <- ends
			}
			client.beforeConfirmedPublish.Store(&before)
			sending := runCall(func() (SessionConsumerStart, error) { return create.Send(window) })
			ended, stop := context.WithDeadline(testwait.Context(t), testwait.Receive(t, "the create to stand before its publish", began))
			defer stop()
			<-ended.Done()
			if row.leftBehind {
				end()
			} else {
				proxy.Restore()
			}
			start, err := sending.await(t, "the create to end")
			var elapsed windowElapsed
			if errors.Is(err, ErrWindowEndedBeforePublish) || errors.As(err, &elapsed) == row.leftBehind || errors.Is(err, context.Canceled) != row.leftBehind {
				t.Fatalf("the create whose window ended in its publish = %+v, %v; want the window's end between the publish and its flush, or the caller's with the publish left behind", start, err)
			}
			if row.leftBehind && relay.Sent() != 0 {
				t.Fatalf("%d creates reached the server while the socket took nothing, want the publish left behind", relay.Sent())
			}
			proxy.Restore()
			client.beforeConfirmedPublish.Store(nil)
			awaitSent(t, relay, 1, "the create, which no server answers")
			if !consumers.CreateUnderWay(row.session) {
				t.Fatal("no create is under way though one was sent and brought no answer")
			}
			if _, err := create.Send(testwait.Context(t)); !errors.Is(err, ErrSessionConsumerCreating) || relay.Sent() != 1 {
				t.Fatalf("the next create = %v with %d creates sent; want ErrSessionConsumerCreating and one", err, relay.Sent())
			}
		})
	}
}
func TestRestartAtFloorWithNothingAwaitingAnAckKeepsTheConsumer(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_kept"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	written := publishStored(t, owner, agent, "written")
	pull := pullSession(t, consumers, session)
	if msg := next(t, pull); msg.StreamSeq != written {
		t.Fatalf("first message = %d, want %d", msg.StreamSeq, written)
	} else if err := msg.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	pull.Stop()
	waitForAckFloor(t, consumers, session, written)
	var before *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		before, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info: %v", err)
	}

	consumers.SetCreateFault(func(consumer string) error {
		t.Errorf("the restart created consumer %s", consumer)
		return errors.New("no create expected")
	})
	followed := []string{agent, "notifications.github.o.r.>"}
	var start SessionConsumerStart
	err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.RestartAtFloor(ctx, session, followed)
		return err
	})
	consumers.SetCreateFault(nil)
	if err != nil {
		t.Fatalf("restart at floor: %v", err)
	}
	kept := SessionConsumerStart{Name: fixedName(t, session), StartSeq: written + 1, StreamID: streamIDOf(t, consumers), AckFloor: written, FirstSeq: written, LastSeq: written,
		PriorDelivered: before.Delivered.Stream, PriorCreated: before.Created, PriorSent: before.Delivered.Consumer, CreatedAt: before.Created}
	if withoutPosition(start) != kept {
		t.Fatalf("RestartAtFloor with nothing awaiting an ack = %+v, want %+v, the consumer kept at %d", start, kept, written+1)
	}
	var after *jetstream.ConsumerInfo
	if err := madeAgainOnceBack(ctx, func() (err error) {
		after, err = consumers.Info(ctx, session)
		return err
	}); err != nil {
		t.Fatalf("info after the restart: %v", err)
	}
	if !after.Created.Equal(before.Created) {
		t.Fatalf("the consumer was created again at %s, want the one created at %s kept", after.Created, before.Created)
	}
	_, want, err := sessionConsumerTarget(session, followed)
	if err != nil {
		t.Fatalf("target: %v", err)
	}
	if got := slices.Sorted(slices.Values(after.Config.FilterSubjects)); !slices.Equal(got, want) {
		t.Fatalf("the kept consumer filters on %v, want %v", got, want)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)

	nextOne := publishStored(t, owner, "notifications.github.o.r.push", "next")
	again := pullSession(t, consumers, session)
	if msg := next(t, again); msg.StreamSeq != nextOne || msg.Delivered != 1 {
		t.Fatalf("after the restart got seq %d delivery %d, want seq %d delivery 1", msg.StreamSeq, msg.Delivered, nextOne)
	}
	requireMarkerNext(t, owner, again, agent)
}

type detachFlushes struct {
	mu   sync.Mutex
	ends []SessionPullFlushEnd
}

func (f *detachFlushes) add(end SessionPullFlushEnd) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ends = append(f.ends, end)
}

func (f *detachFlushes) seen() []SessionPullFlushEnd {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.ends)
}

// If this test fails because it is brittle, delete it.
func TestADetachCancelledBeforeTheServerConfirmedIsConfirmedByTheNextCaller(t *testing.T) {
	t.Parallel()
	srv, uri := testnats.Start(t)
	owner, err := ConnectOwningStream([]string{uri}, answered(t)...)
	if err != nil {
		t.Fatalf("connect the stream's owner: %v", err)
	}
	t.Cleanup(func() { closeClient(t, owner) })
	consumers, err := ConnectSessionConsumers([]string{uri}, 0, nil, answered(t)...)
	if err != nil {
		t.Fatalf("connect session consumers: %v", err)
	}
	t.Cleanup(consumers.Close)
	consumers.ackWait = pastTheDeadline(t)
	flushes := &detachFlushes{}
	consumers.SetFlushObserver(flushes.add)
	drainBegun := make(chan struct{}, 1)
	consumers.SetDrainObserver(func() { drainBegun <- struct{}{} })
	ctx := testwait.Context(t)
	const session = "ses_drain_cancelled_unconfirmed"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	var stored []uint64
	for i := range 2 {
		stored = append(stored, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	pull := pullSession(t, consumers, session, PullRequeued(2))
	waitForQueued(t, pull, 2)
	waitForAckPending(t, consumers, session, 2)
	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	first, cancelFirst := context.WithCancelCause(rowWait(t))
	t.Cleanup(func() { cancelFirst(nil) })
	detached := make(chan error, 1)
	go func() { detached <- pull.Detach(first) }()
	testwait.Receive(t, "the first Detach to begin the drain the frozen link holds", drainBegun)
	cancelFirst(errTestCallerStopped)
	err = testwait.Receive(t, "the first Detach to return once its caller stopped waiting", detached)
	if !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("the first Detach returned %v, want its own caller's cause (%v)", err, errTestCallerStopped)
	}
	if ends := flushes.seen(); len(ends) != 1 || ends[0] != SessionPullFlushEndedByCaller {
		t.Fatalf("the first Detach's flushes ended %v, want one, %s", ends, SessionPullFlushEndedByCaller)
	}
	thaw()

	returned, err := pull.Release(rowWait(t))
	if err != nil {
		t.Fatalf("a Release after a Detach cancelled before the server confirmed returned: %v; want the drain confirmed by the Release's own flush, and no error", err)
	}
	if returned != len(stored) {
		t.Fatalf("Release returned %d messages, want the %d the pull held", returned, len(stored))
	}
	again := pullSession(t, consumers, session)
	back := map[uint64]uint64{}
	for range stored {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != 2 || back[stored[0]] != 2 || back[stored[1]] != 2 {
		t.Fatalf("after Release the next pull got %v, want %d and %d back, each as a second delivery", back, stored[0], stored[1])
	}
	want := []SessionPullFlushEnd{SessionPullFlushEndedByCaller, SessionPullFlushAnswered}
	if ends := flushes.seen(); !slices.Equal(ends, want) {
		t.Fatalf("the Detach calls' flushes ended %v, want %v: the cancelled caller's, then the Release's own", ends, want)
	}
}

// If this test fails because it is brittle, delete it.
func TestADetachCancelledAfterTheServerConfirmedIsFinishedByTheNextCaller(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	first, cancelFirst := context.WithCancelCause(context.Background())
	t.Cleanup(func() { cancelFirst(nil) })
	flushes := &detachFlushes{}
	flushed := make(chan SessionPullFlushEnd, 1)
	consumers.SetFlushObserver(func(end SessionPullFlushEnd) {
		flushes.add(end)
		select {
		case flushed <- end:
		default:
		}
		cancelFirst(errTestCallerStopped)
	})
	ctx := testwait.Context(t)
	const session = "ses_drain_cancelled_confirmed"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	requireAckWait(t, consumers, session, consumers.ackWait)
	pull := pullSession(t, consumers, session, PullRequeued(2))
	pull.mu.Lock()
	letReceiveGo := sync.OnceFunc(pull.mu.Unlock)
	t.Cleanup(letReceiveGo)
	var stored []uint64
	for i := range 2 {
		stored = append(stored, publishStored(t, owner, agent, strconv.Itoa(i)))
	}
	testwait.Until(t, "nats.go to hold both messages for the held receive, none of them queued", func() (string, bool) {
		pending, _, err := pull.sub.Pending()
		return fmt.Sprintf("pending %d, error %v, queued %d", pending, err, len(pull.queue)), err == nil && pending >= 2 && len(pull.queue) == 0
	})

	detached := make(chan error, 1)
	go func() { detached <- pull.Detach(first) }()
	if end := testwait.Receive(t, "the first Detach's flush to end", flushed); end != SessionPullFlushAnswered {
		t.Fatalf("flush confirmation did not answer: the first Detach's flush, under a context with no deadline, ended %s", end)
	}
	err := testwait.Receive(t, "the first Detach to return once the flush observer ended its context", detached)
	if err == nil {
		t.Fatal("Detach returned before held deliveries drained: it answered nil while nats.go still held both messages for the held receive")
	}
	if !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("the first Detach returned %v, want its own caller's cause (%v)", err, errTestCallerStopped)
	}

	type answer struct {
		returned int
		err      error
	}
	live := rowWait(t)
	released := make(chan answer, 1)
	go func() {
		returned, err := pull.Release(live)
		released <- answer{returned, err}
	}()
	letReceiveGo()
	got := testwait.Receive(t, "the Release to end once receive has taken what nats.go held", released)
	if got.err != nil {
		t.Fatalf("a Release after a Detach cancelled once the server had confirmed returned: %v; want the drain finished with no error", got.err)
	}
	if got.returned != len(stored) {
		t.Fatalf("Release returned %d messages, want the %d the pull held", got.returned, len(stored))
	}
	again := pullSession(t, consumers, session)
	back := map[uint64]uint64{}
	for range stored {
		msg := next(t, again)
		back[msg.StreamSeq] = msg.Delivered
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	if len(back) != 2 || back[stored[0]] != 2 || back[stored[1]] != 2 {
		t.Fatalf("after Release the next pull got %v, want %d and %d back, each as a second delivery", back, stored[0], stored[1])
	}
	if ends := flushes.seen(); len(ends) != 1 || ends[0] != SessionPullFlushAnswered {
		t.Fatalf("the Detach calls' flushes ended %v, want one, answered: the Release resumes the confirmed drain without a flush of its own", ends)
	}
}

func TestADeleteThatFindsNoConsumerRecordsThePendingStartItDrops(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	ctx := testwait.Context(t)
	const session = "ses_delete_missing"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	acked := publishStored(t, owner, agent, "acked")
	held := publishStored(t, owner, agent, "held")
	pull := pullSession(t, consumers, session)
	first := next(t, pull)
	if first.StreamSeq != acked {
		t.Fatalf("first message = %d, want %d", first.StreamSeq, acked)
	}
	if err := first.Ack(); err != nil {
		t.Fatalf("ack: %v", err)
	}
	if msg := next(t, pull); msg.StreamSeq != held {
		t.Fatalf("second message = %d, want %d left unacked", msg.StreamSeq, held)
	}
	waitForAckPending(t, consumers, session, 1)
	waitForAckFloor(t, consumers, session, acked)
	waitForStoredState(t, owner, session)

	consumers.SetCreateFault(func(string) error { return errors.New("the create faulted") })
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.RestartAtFloor(ctx, session, []string{agent})
		return err
	}); err == nil {
		t.Fatal("RestartAtFloor whose create faulted reported no error")
	}
	consumers.SetCreateFault(nil)
	if start, ok := consumers.pendingStart("s-" + session); !ok || start != held {
		t.Fatalf("the pending start after the faulted create = %d, %t; want %d", start, ok, held)
	}
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Info(ctx, session)
		return err
	}); !errors.Is(err, ErrSessionConsumerNotFound) {
		t.Fatalf("the consumer's info after the faulted restart = %v, want it deleted", err)
	}

	deleted, err := deleteOnceBack(ctx, consumers, session, nil)
	if want := (SessionConsumerDelete{Floor: held - 1}); err != nil || deleted != want {
		t.Fatalf("a delete that found no consumer = %+v, %v; want %+v, the floor it recorded, the sequence before the pending start it dropped, and no consumer deleted", deleted, err, want)
	}
	streamID := streamIDOf(t, consumers)
	var floor uint64
	var recorded bool
	if err := madeAgainOnceBack(ctx, func() (err error) {
		floor, recorded, err = consumers.resumeFloor(ctx, session, streamID)
		return err
	}); err != nil || !recorded || floor != deleted.Floor {
		t.Fatalf("the resume record after a delete that found no consumer = %d, %t, %v; want the floor %d it answered", floor, recorded, err, deleted.Floor)
	}
	if start, ok := consumers.pendingStart("s-" + session); ok {
		t.Fatalf("the pending start after the delete = %d, want none: the next registration would undo the delete", start)
	}
	away := publishStored(t, owner, agent, "stored while the session was away")
	var start SessionConsumerStart
	if err := madeAgainOnceBack(ctx, func() (err error) {
		start, err = consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil || !start.Created || start.StartSeq != held {
		t.Fatalf("Ensure after the delete = %+v, %v; want the consumer created at %d, the sequence after the recorded floor", start, err, held)
	}
	again := pullSession(t, consumers, session)
	for _, want := range []uint64{held, away} {
		msg := next(t, again)
		if msg.StreamSeq != want {
			t.Fatalf("after the delete got seq %d, want %d", msg.StreamSeq, want)
		}
		if err := msg.Ack(); err != nil {
			t.Fatalf("ack %d: %v", msg.StreamSeq, err)
		}
	}
	requireMarkerNext(t, owner, again, agent)

	const never = "ses_never_had_a_consumer"
	if deleted, err := deleteOnceBack(ctx, consumers, never, nil); err != nil || deleted != (SessionConsumerDelete{}) {
		t.Fatalf("Delete of a session that never had a consumer = %+v, %v; want the floor 0, nothing deleted and no error", deleted, err)
	}
	if err := madeAgainOnceBack(ctx, func() (err error) {
		_, recorded, err = consumers.resumeFloor(ctx, never, streamID)
		return err
	}); err != nil || recorded {
		t.Fatalf("the resume lane of a session that never had a consumer holds a record = %t, %v; want none written", recorded, err)
	}
}

func TestAPlanTheConsumerStillShowsIsSentWhileAnEarlierUpdateIsUnanswered(t *testing.T) {
	t.Parallel()
	const session = "ses_late_update"
	ctx := testwait.Context(t)
	uri := testnats.URL(t)
	relay := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("CREATE", fixedName(t, session)))
	fake := clocktest.New(time.Now())
	_, consumers := sessionConsumersThrough(t, uri, relay.URL(), WithClock(fake))
	if _, err := consumers.Ensure(ctx, session, twoFollows, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	followed := consumerInfo(t, consumers, session).Config.FilterSubjects

	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	relay.HoldNext(release)
	giveUpUpdate(t, fake, func() {
		testwait.Until(t, "the update without the left topic to be sent", func() (int, bool) {
			sent := relay.Sent()
			return sent, sent == 1
		})
	}, func(call context.Context) error { return consumers.UpdateFilter(call, session, twoFollows[1:]) })

	land := sync.OnceFunc(func() {
		unhold()
		testwait.Until(t, "the held update to land", func() ([]string, bool) {
			shown := consumerInfo(t, consumers, session).Config.FilterSubjects
			return shown, len(shown) < len(followed)
		})
	})
	consumers.SetUpdateFault(func(string) error {
		land()
		return nil
	})
	start, err := consumers.Ensure(ctx, session, twoFollows, 0)
	if err != nil {
		t.Fatalf("ensure the topic followed again: %v", err)
	}
	land()
	if shown := consumerInfo(t, consumers, session).Config.FilterSubjects; !slices.Equal(shown, followed) {
		t.Fatalf("the consumer filters on %v once the update that got no answer has landed, want %v: the call after it answered that the topics are in place", shown, followed)
	}
	if !start.Updated {
		t.Fatalf("Ensure over an unanswered update = %+v, want it to say that it sent an update", start)
	}
	again, err := consumers.Ensure(ctx, session, twoFollows, 0)
	if sent := relay.Sent(); err != nil || again.Updated || sent != 2 {
		t.Fatalf("Ensure of the same topics once more = %+v, %v, with %d updates sent since the first; want the held one and the one over it alone", again, err, sent)
	}
}

// TestAPullWhoseRequestsNoServerTakesEndsStalledAtTwoHeartbeatIntervals holds a pull whose reads of
// its consumer never find it gone to the bound on untaken requests: two heartbeat intervals since
// the first 503, on the pull's clock. Where each read is refused at once, the waits between the
// requests double from 50 ms, and the last one ends at the bound, with no request after it. Where
// no server answers a read, each read ends at its own bound of a second, and the pull ends stalled
// once a read ends past the bound. Either way the error names the read's failure, and a caller
// that checks for its own context's deadline cannot take it for one.
func TestAPullWhoseRequestsNoServerTakesEndsStalledAtTwoHeartbeatIntervals(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		refused       error
		steps         []time.Duration
		requests      uint64
		read          string
	}{
		{
			name: "the read of the consumer is refused", session: "ses_untaken_refused",
			refused: errors.New("the read of the consumer was refused"),
			steps:   refusedSteps, requests: 6, read: "the read of the consumer was refused",
		},
		{
			name: "no server answers the read of the consumer", session: "ses_untaken_unanswered",
			steps:    []time.Duration{time.Second, 1050 * time.Millisecond, 2050 * time.Millisecond},
			requests: 2, read: context.DeadlineExceeded.Error(),
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := startUntakenPull(t, tc.session, tc.refused)
			rig.advance(t, rig.answered, rig.beats.Now(), tc.steps)
			got := testwait.Receive(t, "the end of the pull whose requests went untaken for two heartbeat intervals", rig.answered)
			if !errors.Is(got.err, ErrSessionPullStalled) || errors.Is(got.err, context.DeadlineExceeded) || !strings.Contains(fmt.Sprint(got.err), tc.read) {
				t.Fatalf("Next of a pull no server takes = %+v, %v; want ErrSessionPullStalled naming the read's failure %q, and no deadline of the caller's", got.msg, got.err, tc.read)
			}
			if rig.pull.requests != tc.requests {
				t.Fatalf("the pull sent %d requests, want %d: the first, and one after each wait that ended before two heartbeat intervals had passed since the first 503", rig.pull.requests, tc.requests)
			}
		})
	}
}

// TestAPullWhoseConnectionIsLostAfterA503EndsWithTheLoss holds a pull to the loss of its connection
// while it answers a 503: during its read of the consumer, which no server answers, and during its
// wait before the next request, with the pull's clock held so that only the loss can end either.
// The pull ends with ErrSessionPullReconnected, the error with which a caller starts it again, and
// sends no request on the connection that replaced the lost one.
func TestAPullWhoseConnectionIsLostAfterA503EndsWithTheLoss(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		refused       error
	}{
		{name: "during the read of the consumer, which no server answers", session: "ses_untaken_lost_reading"},
		{name: "during the wait before the next request", session: "ses_untaken_lost_waiting", refused: errors.New("the read of the consumer was refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := startUntakenPull(t, tc.session, tc.refused)
			if tc.refused == nil {
				testwait.UntilBeforeAnswer(t, "the pull's read of the consumer to reach the relay that withholds it", "the pull's Next", rig.answered, rig.readWithheld)
			} else {
				at := rig.beats.Now().Add(50 * time.Millisecond)
				testwait.UntilBeforeAnswer(t, "the pull's wait after a 503 armed for "+at.Format(time.RFC3339Nano), "the pull's Next", rig.answered, armedFor(rig.beats, at))
			}
			if err := rig.consumers.ForceReconnect(); err != nil {
				t.Fatalf("reconnect: %v", err)
			}
			got := testwait.Receive(t, "the end of the pull whose connection was lost after a 503", rig.answered)
			if !errors.Is(got.err, ErrSessionPullReconnected) {
				t.Fatalf("Next of a pull whose connection was lost after a 503 = %+v, %v; want ErrSessionPullReconnected", got.msg, got.err)
			}
			if rig.pull.requests != 1 {
				t.Fatalf("the pull sent %d requests, want only the first, which the server answered 503", rig.pull.requests)
			}
		})
	}
}

// TestAPullWhoseCallEndsAfterA503KeepsItsWaitAndItsBound ends a call of a pull by the call's
// context after a 503, with the pull's clock held: during the wait before the next request, with
// each read of the consumer refused at once, and during a read of the consumer that no server
// answers. The wait and the bound on untaken requests outlast that call. A later call before the
// bound sends no request until the wait is over, and the waits go on doubling up to the bound, as
// for a pull whose call no context ended. A later call after the bound ends with
// ErrSessionPullStalled and sends no request.
func TestAPullWhoseCallEndsAfterA503KeepsItsWaitAndItsBound(t *testing.T) {
	t.Parallel()
	refused := errors.New("the read of the consumer was refused")
	t.Run("the call ends during the wait, and a later call before the bound waits out the rest", func(t *testing.T) {
		t.Parallel()
		renewals := &countedRenewals{}
		rig := newUntakenPull(t, "ses_untaken_ended_waiting", refused, renewals)
		began := rig.beats.Now()
		first := began.Add(50 * time.Millisecond)
		rig.endCall(t, "the pull's wait after a 503 armed for "+first.Format(time.RFC3339Nano), armedFor(rig.beats, first))
		answered := rig.next(testwait.Context(t))
		rig.waitsBeforeRenewing(t, answered, renewals, first)
		rig.advance(t, answered, began, refusedSteps)
		got := testwait.Receive(t, "the end of the later call", answered)
		if !errors.Is(got.err, ErrSessionPullStalled) {
			t.Fatalf("the later Next = %+v, %v; want ErrSessionPullStalled", got.msg, got.err)
		}
		if rig.pull.requests != 6 {
			t.Fatalf("the pull sent %d requests, want 6, as a pull whose call no context ended", rig.pull.requests)
		}
	})
	t.Run("the call ends during the read, and a later call before the bound waits out the wait", func(t *testing.T) {
		t.Parallel()
		release := make(chan struct{})
		renewals := &countedRenewals{hold: release}
		rig := newUntakenPull(t, "ses_untaken_ended_reading", nil, renewals)
		began := rig.beats.Now()
		rig.endCall(t, "the pull's read of the consumer to reach the relay that withholds it", rig.readWithheld)
		answered := rig.next(testwait.Context(t))
		rig.waitsBeforeRenewing(t, answered, renewals, began.Add(50*time.Millisecond))
		// The move to the bound fires the wait at the wait's own time, and the pull may try a renewal
		// at that reading of its clock, before the move reaches the bound. The observer holds that try
		// until the move has ended, so the pull checks the bound after the move, at any speed of the
		// runner.
		rig.beats.Set(began.Add(2 * time.Second))
		close(release)
		got := testwait.Receive(t, "the end of the later call", answered)
		if !errors.Is(got.err, ErrSessionPullStalled) || errors.Is(got.err, context.Canceled) {
			t.Fatalf("the later Next = %+v, %v; want ErrSessionPullStalled, and not the ended call's context.Canceled", got.msg, got.err)
		}
		if rig.pull.requests != 1 {
			t.Fatalf("the pull sent %d requests, want only the first", rig.pull.requests)
		}
	})
	t.Run("the call ends during the wait, and a later call after the bound ends stalled", func(t *testing.T) {
		t.Parallel()
		rig := newUntakenPull(t, "ses_untaken_ended_late", refused, nil)
		began := rig.beats.Now()
		first := began.Add(50 * time.Millisecond)
		rig.endCall(t, "the pull's wait after a 503 armed for "+first.Format(time.RFC3339Nano), armedFor(rig.beats, first))
		rig.beats.Set(began.Add(2 * time.Second))
		got := testwait.Receive(t, "the end of the later call, after the bound", rig.next(testwait.Context(t)))
		if !errors.Is(got.err, ErrSessionPullStalled) || !strings.Contains(fmt.Sprint(got.err), refused.Error()) {
			t.Fatalf("the later Next = %+v, %v; want ErrSessionPullStalled naming the read's failure %q", got.msg, got.err, refused)
		}
		if rig.pull.requests != 1 {
			t.Fatalf("the pull sent %d requests, want only the first", rig.pull.requests)
		}
	})
}

// TestAPullWhoseObserverHoldsARequestPastTheBoundEndsStalledWithoutSendingIt holds a pull's next
// request after a 503 in an observer's BeforeRequest while the pull's clock passes the bound on
// untaken requests, with each read of the consumer refused at once. The pull checks the bound after
// the observer: it ends with ErrSessionPullStalled and sends no request past the bound.
func TestAPullWhoseObserverHoldsARequestPastTheBoundEndsStalledWithoutSendingIt(t *testing.T) {
	t.Parallel()
	var holding atomic.Bool
	release := make(chan struct{})
	observer := newRecordingObserver()
	observer.before = func(ctx context.Context, request PullRequest) {
		if request.Kind != PullRequestRenewal {
			return
		}
		holding.Store(true)
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	rig := newUntakenPull(t, "ses_untaken_held_renewal", errors.New("the read of the consumer was refused"), observer)
	answered := rig.next(testwait.Context(t))
	began := rig.beats.Now()
	rig.advance(t, answered, began, []time.Duration{50 * time.Millisecond})
	testwait.UntilBeforeAnswer(t, "the observer to hold the pull's renewal", "the pull's Next", answered, func() (string, bool) {
		held := holding.Load()
		return fmt.Sprintf("held: %v", held), held
	})
	rig.beats.Set(began.Add(2 * time.Second))
	close(release)
	got := testwait.Receive(t, "the end of the pull whose renewal the observer held past the bound", answered)
	if !errors.Is(got.err, ErrSessionPullStalled) {
		t.Fatalf("Next of a pull whose renewal an observer held past the bound = %+v, %v; want ErrSessionPullStalled", got.msg, got.err)
	}
	if rig.pull.requests != 1 {
		t.Fatalf("the pull sent %d requests, want only the first: the renewal that the observer held past the bound went out", rig.pull.requests)
	}
}

// TestAPullWhoseConnectionCameBackBeforeARenewalEndsWithoutSendingIt holds a pull to the loss of
// its connection after its first request was delivered in full and before it sends the next one,
// with no frame waiting for an answer, until the connection that replaced the lost one has
// connected: in the pull's hook before its next request, and in an observer's BeforeRequest, the
// last step before the pull sends a request. nats.go would send the renewal on the new connection,
// where the server would hold a request of a pull that has ended; the pull ends with
// ErrSessionPullReconnected instead, the error with which its caller starts it again, and sends no
// renewal. While NATS still reconnects, nats.go refuses the renewal, which
// TestAJetStreamSendWhileNATSReconnectsFailsByName holds.
func TestAPullWhoseConnectionCameBackBeforeARenewalEndsWithoutSendingIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, session string
		observed      bool
	}{
		{name: "in the hook before the next request", session: "ses_back_before_renewal"},
		{name: "in an observer's BeforeRequest", session: "ses_back_in_observer", observed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			owner, consumers := sessionConsumersOnStream(t)
			ctx := testwait.Context(t)
			agent := contracts.LegacyAgentSubject(tc.session)
			if err := madeAgainOnceBack(ctx, func() error {
				_, err := consumers.Ensure(ctx, tc.session, []string{agent}, 0)
				return err
			}); err != nil {
				t.Fatalf("ensure: %v", err)
			}
			stored := publishStored(t, owner, agent, "delivered by the pull's first request")
			var pull *SessionPull
			var lose atomic.Bool
			reconnect := func(where string) {
				if !lose.Load() {
					return
				}
				if err := consumers.ForceReconnect(); err != nil {
					t.Errorf("reconnect: %v", err)
					return
				}
				if err := testwait.InHelper(where, "the pull's connection life to end at the reconnect, and the connection to connect again", func() bool {
					return !lifeCurrent(pull.watch.life) && consumers.client.Connection().IsConnected()
				}); err != nil {
					t.Error(err)
				}
			}
			if tc.observed {
				observer := newRecordingObserver()
				observer.before = func(context.Context, PullRequest) { reconnect("the observer's BeforeRequest") }
				consumers.SetPullObserver(observer)
			} else {
				consumers.SetBeforeNextPull(func(string) { reconnect("the pull's beforeNextPull hook") })
			}
			pull = pullSession(t, consumers, tc.session)
			requireNext(t, pull, stored, "the pull's first request asks for one message, which the stream holds")
			lose.Store(true)
			msg, err := pull.Next(ctx)
			if !errors.Is(err, ErrSessionPullReconnected) {
				t.Fatalf("Next of a pull whose connection came back before its renewal = %+v, %v; want ErrSessionPullReconnected", msg, err)
			}
			if pull.requests != 1 {
				t.Fatalf("the pull counted %d requests, want only the first, which the stream answered before the loss", pull.requests)
			}
		})
	}
}

type untakenPull struct {
	consumers *SessionConsumers
	pull      *SessionPull
	beats     *clocktest.Fake
	reads     *testnats.UnansweredRelay
	answered  <-chan nextAnswer
}

var refusedSteps = []time.Duration{
	50 * time.Millisecond, 150 * time.Millisecond, 350 * time.Millisecond, 750 * time.Millisecond,
	1550 * time.Millisecond, 2 * time.Second,
}

func startUntakenPull(t *testing.T, session string, refused error) untakenPull {
	t.Helper()
	rig := newUntakenPull(t, session, refused, nil)
	rig.answered = rig.next(testwait.Context(t))
	return rig
}

func newUntakenPull(t *testing.T, session string, refused error, observer PullObserver) untakenPull {
	t.Helper()
	uri := testnats.URL(t)
	reads := testnats.StartUnansweredRelayOn(t, uri, consumerAPI("INFO", fixedName(t, session)))
	_, consumers := sessionConsumersThrough(t, uri, reads.URL())
	beats := clocktest.New(time.Now())
	consumers.pullClock, consumers.pullHeartbeat = beats, time.Second
	if observer != nil {
		consumers.SetPullObserver(observer)
	}
	if refused != nil {
		consumers.SetInfoFault(func(string) error { return refused })
	} else {
		reads.Arm(1 << 20)
	}
	return untakenPull{consumers: consumers, pull: pullSession(t, consumers, session), beats: beats, reads: reads}
}

func (rig untakenPull) next(ctx context.Context) <-chan nextAnswer {
	answered := make(chan nextAnswer, 1)
	go func() {
		msg, err := rig.pull.Next(ctx)
		answered <- nextAnswer{msg, err}
	}()
	return answered
}

func (rig untakenPull) advance(t *testing.T, answered <-chan nextAnswer, began time.Time, steps []time.Duration) {
	t.Helper()
	for _, step := range steps {
		at := began.Add(step)
		testwait.UntilBeforeAnswer(t, "a timer of the pull armed for "+at.Format(time.RFC3339Nano), "the pull's Next", answered, armedFor(rig.beats, at))
		rig.beats.Set(at)
	}
}

func (rig untakenPull) readWithheld() (string, bool) {
	sent := rig.reads.Sent()
	return fmt.Sprintf("%d reads withheld", sent), sent > 0
}

func (rig untakenPull) endCall(t *testing.T, fact string, reached func() (string, bool)) {
	t.Helper()
	ctx, cancel := context.WithCancel(testwait.Context(t))
	answered := rig.next(ctx)
	testwait.UntilBeforeAnswer(t, fact, "the pull's Next", answered, reached)
	cancel()
	got := testwait.Receive(t, "the end of the call whose context ended", answered)
	if !errors.Is(got.err, context.Canceled) {
		t.Fatalf("Next whose context ended after a 503 = %+v, %v; want context.Canceled", got.msg, got.err)
	}
}

func (rig untakenPull) waitsBeforeRenewing(t *testing.T, answered <-chan nextAnswer, renewals *countedRenewals, at time.Time) {
	t.Helper()
	armed := armedFor(rig.beats, at)
	testwait.UntilBeforeAnswer(t, "the later call's wait armed for "+at.Format(time.RFC3339Nano)+", or its renewal", "the pull's later Next", answered, func() (string, bool) {
		timers, waits := armed()
		sent := renewals.Load()
		return fmt.Sprintf("%s, %d renewals", timers, sent), waits || sent > 0
	})
	if tried := renewals.Load(); tried > 0 {
		t.Fatalf("the later call tried %d renewals before the wait that the ended call began was over", tried)
	}
}

// countedRenewals counts the renewals a pull tries, before the pull checks its bound for each. Where
// hold is set, each try waits in BeforeRequest until hold closes or the call's context ends.
type countedRenewals struct {
	atomic.Int32
	hold <-chan struct{}
}

func (c *countedRenewals) BeforeRequest(ctx context.Context, request PullRequest) {
	if request.Kind != PullRequestRenewal {
		return
	}
	c.Add(1)
	if c.hold == nil {
		return
	}
	select {
	case <-c.hold:
	case <-ctx.Done():
	}
}

func (c *countedRenewals) RequestSent(PullRequest, error) {}

func armedFor(beats *clocktest.Fake, at time.Time) func() (string, bool) {
	return func() (string, bool) {
		armed := beats.Armed()
		return fmt.Sprintf("timers armed for %v", armed), slices.ContainsFunc(armed, at.Equal)
	}
}
