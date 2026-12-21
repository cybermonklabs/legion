package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testwait"
)

// detachContextEntry reports the first wait (Done) or flush (Deadline) a Detach
// reaches. flushWithin reads the parent's Deadline (clock.WithShownDeadline) before
// its child context reads Done, so a Detach that begins its flush reports Deadline.
type detachContextEntry struct {
	context.Context
	once    sync.Once
	entered chan string
}

func (c *detachContextEntry) Deadline() (time.Time, bool) {
	c.once.Do(func() { c.entered <- "Deadline" })
	return c.Context.Deadline()
}

func (c *detachContextEntry) Done() <-chan struct{} {
	c.once.Do(func() { c.entered <- "Done" })
	return c.Context.Done()
}

// A Detach waiting for another caller's Drain initiation remains cancellable,
// and no successful caller may reuse a PONG from before that Drain queued UNSUB.
// The per-pull wrapper holds the real Drain before it runs. The next caller's
// context reports whether it first waits (Done) or starts flushing (Deadline).
// If it flushes first, Drain stays held until that flush answers, so cancellation
// cannot hide an early confirmation. A live caller then joins the same drain;
// both live Detach calls must succeed, with every confirmation after the real
// Drain returned. Release must still return the message to the next pull.
func TestAConcurrentDetachWaitsForDrainInitiationBeforeConfirming(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
	holdDetachClock(t, consumers)
	pullsGetOnlyDeliveries(t, consumers)
	const session = "ses_concurrent_detach"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	stored := publishStored(t, owner, agent, "held for the next pull")
	pull := pullSession(t, consumers, session)
	waitForQueued(t, pull, 1)

	drainEntered := make(chan struct{})
	beginDrain := make(chan struct{})
	drainReturned := make(chan struct{})
	letDrainGo := sync.OnceFunc(func() { close(beginDrain) })
	t.Cleanup(letDrainGo)
	pull.drain = func() error {
		close(drainEntered)
		<-beginDrain
		err := pull.sub.Drain()
		close(drainReturned)
		return err
	}
	type confirmation struct {
		end         SessionPullFlushEnd
		beforeDrain bool
	}
	flushed := make(chan confirmation, 3)
	pull.flushEnded = func(end SessionPullFlushEnd) {
		beforeDrain := true
		select {
		case <-drainReturned:
			beforeDrain = false
		default:
		}
		flushed <- confirmation{end, beforeDrain}
	}

	first := make(chan error, 1)
	firstCtx := rowWait(t)
	go func() { first <- pull.Detach(firstCtx) }()
	testwait.Receive(t, "the first Detach to reach the held Drain initiation", drainEntered)

	waiting, cancelWaiting := context.WithCancelCause(rowWait(t))
	t.Cleanup(func() { cancelWaiting(nil) })
	waitingCtx := &detachContextEntry{Context: waiting, entered: make(chan string, 1)}
	cancelled := make(chan error, 1)
	go func() { cancelled <- pull.Detach(waitingCtx) }()
	var confirmations []confirmation
	if entry := testwait.Receive(t, "the concurrent Detach to wait or begin flushing", waitingCtx.entered); entry == "Deadline" {
		confirmations = append(confirmations, testwait.Receive(t, "a flush begun before Drain to answer before cancellation", flushed))
	}
	cancelWaiting(errTestCallerStopped)
	if err := testwait.Receive(t, "the waiting Detach to return its cancellation while Drain is still held", cancelled); !errors.Is(err, errTestCallerStopped) {
		t.Fatalf("the waiting Detach returned %v, want its caller's cause (%v) before Drain begins", err, errTestCallerStopped)
	}

	liveCtx := &detachContextEntry{Context: rowWait(t), entered: make(chan string, 1)}
	live := make(chan error, 1)
	go func() { live <- pull.Detach(liveCtx) }()
	if entry := testwait.Receive(t, "the live concurrent Detach to wait or begin flushing", liveCtx.entered); entry == "Deadline" {
		confirmations = append(confirmations, testwait.Receive(t, "the live caller's flush begun before Drain to answer", flushed))
	}
	letDrainGo()
	if err := testwait.Receive(t, "the initiating Detach to finish the real drain", first); err != nil {
		t.Fatalf("the initiating Detach returned: %v", err)
	}
	if err := testwait.Receive(t, "the live concurrent Detach to finish the same drain", live); err != nil {
		t.Fatalf("the live concurrent Detach returned: %v", err)
	}
	for collecting := true; collecting; {
		select {
		case got := <-flushed:
			confirmations = append(confirmations, got)
		default:
			collecting = false
		}
	}
	if len(confirmations) == 0 {
		t.Fatal("both Detach calls succeeded without a flush confirming the drain's UNSUB")
	}
	for _, got := range confirmations {
		if got.end != SessionPullFlushAnswered || got.beforeDrain {
			t.Fatalf("Detach calls succeeded with a flush that ended %s, before the real Drain returned: %t; want every confirming PONG after Drain queued UNSUB", got.end, got.beforeDrain)
		}
	}

	if returned, err := pull.Release(rowWait(t)); err != nil || returned != 1 {
		t.Fatalf("Release after concurrent Detach returned %d messages, %v; want the one held message and no error", returned, err)
	}
	again := pullSession(t, consumers, session)
	msg := next(t, again)
	if msg.StreamSeq != stored || msg.Delivered != 2 {
		t.Fatalf("the next pull got sequence %d, delivery %d; want sequence %d as a second delivery", msg.StreamSeq, msg.Delivered, stored)
	}
	if err := msg.Ack(); err != nil {
		t.Fatalf("ack the returned message: %v", err)
	}
}

// A Detach that reaches the drain's end after a concurrent Detach recorded the drain's outcome
// answers that outcome, and so does every later Detach. The pull's flush observer holds the first
// Detach once the server has answered its flush, before that Detach records the answer. A second
// Detach then confirms the drain with a flush of its own, waits for nats.go to end the real drain
// and returns nil. Only then does the row close the pull's connection, the one this row's
// SessionConsumers dialled, so the held Detach, released, finds it closed. The close came after
// the drain ended and takes back nothing the drain handed over, so the held Detach and a later one
// must both answer the nil recorded first.
func TestAConcurrentDetachThatEndsLastAnswersTheOutcomeAlreadyRecorded(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	holdDetachClock(t, consumers)
	const session = "ses_concurrent_detach_outcome"
	agent := contracts.LegacyAgentSubject(session)
	if _, err := consumers.Ensure(context.Background(), session, []string{agent}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSession(t, consumers, session)

	held := make(chan SessionPullFlushEnd, 1)
	resume := make(chan struct{})
	letFirstGo := sync.OnceFunc(func() { close(resume) })
	t.Cleanup(letFirstGo)
	// The first flush to end takes the one hold; every later flush passes.
	hold := make(chan struct{}, 1)
	hold <- struct{}{}
	pull.flushEnded = func(end SessionPullFlushEnd) {
		select {
		case <-hold:
			held <- end
			<-resume
		default:
		}
	}

	first := make(chan error, 1)
	firstCtx := rowWait(t)
	go func() { first <- pull.Detach(firstCtx) }()
	if end := testwait.Receive(t, "the first Detach's flush to end and be held", held); end != SessionPullFlushAnswered {
		t.Fatalf("the first Detach's flush ended %s, want answered before the row holds it", end)
	}
	second := make(chan error, 1)
	secondCtx := rowWait(t)
	go func() { second <- pull.Detach(secondCtx) }()
	if err := testwait.Receive(t, "the second Detach to end the drain while the first is held", second); err != nil {
		t.Fatalf("the second Detach returned %v while the first was held; want the drain it confirmed to end with nil", err)
	}

	// Without its closed handler the client starts no recovery (onClosed), which would dial a
	// replacement, so the close is the row's only connection event.
	conn := pull.watch.conn
	conn.SetClosedHandler(nil)
	conn.Close()
	letFirstGo()
	if err := testwait.Receive(t, "the held Detach to end once released", first); err != nil {
		t.Fatalf("the held Detach returned %v once released, over the outcome the concurrent Detach recorded first (nil); want that recorded outcome", err)
	}
	if err := pull.Detach(rowWait(t)); err != nil {
		t.Fatalf("a later Detach returned %v; want the outcome recorded first (nil)", err)
	}
}
