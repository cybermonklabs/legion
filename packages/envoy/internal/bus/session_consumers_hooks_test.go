//go:build testhooks

package bus

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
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
