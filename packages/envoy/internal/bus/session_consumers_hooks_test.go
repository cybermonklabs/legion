//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strconv"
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
