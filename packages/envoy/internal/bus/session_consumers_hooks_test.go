//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/clock/clocktest"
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

	release := make(chan struct{})
	unhold := sync.OnceFunc(func() { close(release) })
	t.Cleanup(unhold)
	pull := pullSession(t, consumers, session)
	awaitRequests("a pull request to wait on the consumer", func(waiting int) bool { return waiting > 0 })
	deletes.HoldNext(release)
	giveUpUpdate(t, fake, func() { awaitSent(t, deletes, 1, "the delete of a consumer that a pull request waits on") }, restart)
	pull.Stop()
	awaitRequests("the stopped pull to leave no request", func(waiting int) bool { return waiting == 0 })
	updates.PassThenDrop(0, 1)
	giveUpUpdate(t, fake, func() { awaitSent(t, updates, 1, "the first update") }, restart)

	land := sync.OnceFunc(func() {
		unhold()
		testwait.Until(t, "the held delete to land", func() (string, bool) {
			_, err := owner.JS().ConsumerInfo(Stream, name)
			return fmt.Sprint(err), errors.Is(err, nats.ErrConsumerNotFound)
		})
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
