package bus

import (
	"context"
	"errors"
	"strconv"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

// holdDetachClock has every pull consumers starts after it time its Detach's confirmation bound,
// the drain's start plus sessionPullFlushBound, on a fake that holds still until the test's give-up
// (movedAtTheGiveUp), for a row that needs the server's answer to a Detach's or a Release's flush:
// on the real clock a slow machine can pass that bound between the drain's start and the answer,
// and the row would fail on a bound of no one's making. A row that never gets the answer fails at
// the give-up, where the move ends the flush.
func holdDetachClock(t *testing.T, consumers *SessionConsumers) {
	t.Helper()
	consumers.detachClock = movedAtTheGiveUp(t, clocktest.New(time.Now()))
}

// Detach arms the bound of its confirmation flush, the drain's start plus sessionPullFlushBound,
// on the session consumers' detach clock (detachClock). On a fake that holds still, the flush on a
// frozen link stays open however long the machine takes, and it ends, unanswered, when the row
// moves the fake to that bound. The Detach's caller has the shared wait's deadline, so only the
// bound can end the flush (SessionPullFlushEndedOtherwise). The row thaws the link once the flush
// has ended, so nats.go's own drain ends, and Detach answers that the server did not confirm the
// drain, with the bound's deadline as the flush's error.
func TestADetachEndsItsConfirmationFlushAtTheBoundOnItsDetachClock(t *testing.T) {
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
	pullsGetOnlyDeliveries(t, consumers)
	detachClock := movedAtTheGiveUp(t, clocktest.New(time.Now()))
	consumers.detachClock = detachClock
	flushed := make(chan SessionPullFlushEnd, 1)
	consumers.SetFlushObserver(func(end SessionPullFlushEnd) { flushed <- end })
	ctx := testwait.Context(t)
	const session = "ses_detach_clock_bound"
	agent := contracts.LegacyAgentSubject(session)
	if err := madeAgainOnceBack(ctx, func() error {
		_, err := consumers.Ensure(ctx, session, []string{agent}, 0)
		return err
	}); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	for i := range 2 {
		publishStored(t, owner, agent, strconv.Itoa(i))
	}
	pull := pullSession(t, consumers, session)
	waitForQueued(t, pull, 2)
	thaw := srv.Freeze(t)
	t.Cleanup(thaw)

	bound := detachClock.Now().Add(sessionPullFlushBound)
	detached := make(chan error, 1)
	go func() { detached <- pull.Detach(rowWait(t)) }()
	detachClock.AwaitArmedAt(t, "the bound of the Detach's confirmation flush, on the detach clock", bound)
	detachClock.Set(bound)
	if end := testwait.Receive(t, "the Detach's flush to end at its bound on the detach clock", flushed); end != SessionPullFlushEndedOtherwise {
		t.Fatalf("the Detach's flush ended %s at its bound on the detach clock, want %s", end, SessionPullFlushEndedOtherwise)
	}
	thaw()
	err = testwait.Receive(t, "the Detach to return once nats.go ended the drain", detached)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("the Detach whose flush its bound ended returned %v, want the server's confirmation missing, with the bound's deadline", err)
	}
}
