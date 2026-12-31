//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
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
	if _, cause, past, err := consumers.keepAtFloor(ctx, session, created.Name, checked, SessionConsumerFilters(SessionOwnSubjects(session), filters), consumers.joinStreamRead(), restartOptions{}); err != nil || cause != recreateWaitingRequest || past != nil {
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

func TestAnAdoptingRestartReadsAgainAConsumerWhoseLastDeliveryTrailsItsPendingMessages(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t, "ses_adopt_unapplied")
	ctx := testwait.Context(t)
	stored := []uint64{publishStored(t, r.owner, r.filters[0], "first"), publishStored(t, r.owner, r.filters[0], "second")}
	lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
	for i, seq := range stored {
		requireNext(t, lost, seq, fmt.Sprintf("message %d the lost relay takes", i+1))
	}
	if info := waitForAckPending(t, r.adopter, r.session, 2); info.NumWaiting == 0 {
		t.Fatal("the lost relay leaves no request waiting, want one: its second asks for two messages")
	}
	var trailed int
	r.adopter.SetRestartRead(func(info *jetstream.ConsumerInfo) {
		trailed++
		info.Delivered = info.AckFloor
	})
	pull := pullSessionNamed(t, r.adopter, r.session, r.name, PullInbox(r.inbox), PullDeferred())
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
	if err != nil {
		t.Fatalf("restart: %v", err)
	}
	if trailed != 1 || start.Created || start.HeldThrough != 2 || start.ReadDelivered != 2 {
		t.Fatalf("the restart whose first read (%d such) reports no delivery above the ack floor while 2 messages await an ack = created %v, held through %d, read delivered %d; want the consumer kept, held through 2, read delivered 2",
			trailed, start.Created, start.HeldThrough, start.ReadDelivered)
	}
	if err := pull.Adopt(ctx, start, r.copiesOf(0, start.HeldThrough)); err != nil {
		t.Fatalf("adopt: %v", err)
	}
	for i, seq := range stored {
		requireNext(t, pull, seq, fmt.Sprintf("message %d of those stored before the restart", i+1))
	}
	quiet, cancel := context.WithTimeout(ctx, 500*time.Millisecond)
	defer cancel()
	if msg, err := pull.Next(quiet); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the pull then handed on the message stored at %d (%v), want nothing more", msg.StreamSeq, err)
	}
}

func TestAnAdoptingRestartWhoseRereadFindsTheConsumerGoneMakesItAgain(t *testing.T) {
	t.Parallel()
	r := newAdoptRig(t, "ses_adopt_reread_gone")
	ctx := testwait.Context(t)
	first := publishStored(t, r.owner, r.filters[0], "first")
	lost := pullSessionNamed(t, r.lost, r.session, r.name, PullInbox(r.inbox))
	if err := requireNext(t, lost, first, "the message the lost relay takes").Ack(); err != nil {
		t.Fatalf("ack the first message: %v", err)
	}
	waitForAckPending(t, r.adopter, r.session, 0)
	var trailed int
	r.adopter.SetRestartRead(func(info *jetstream.ConsumerInfo) {
		trailed++
		info.Delivered.Consumer = info.AckFloor.Consumer - 1
		if _, err := r.lost.delete(context.Background(), r.name); err != nil {
			t.Errorf("delete the consumer between the restart's reads: %v", err)
		}
	})
	start, err := r.adopter.RestartAtFloorDroppingRequests(ctx, r.session, r.filters, RestartAdopting(r.heldCopies))
	if err != nil || trailed != 1 || !start.Created || start.AdoptedRequests {
		t.Fatalf("the restart whose first read (%d such) trails its ack floor and whose reread finds the consumer gone = created %v, adopted requests %v (%v); want the consumer made again, adopting nothing",
			trailed, start.Created, start.AdoptedRequests, err)
	}
	second := publishStored(t, r.owner, r.filters[0], "second")
	requireNext(t, pullSession(t, r.adopter, r.session), second, "the message stored after the restart made the consumer again")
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
