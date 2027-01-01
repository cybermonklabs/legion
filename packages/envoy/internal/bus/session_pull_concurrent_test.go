//go:build testhooks

package bus

import (
	"context"
	"errors"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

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

func TestADetachThatLeavesItsDrainBehindAsksForNoConfirmation(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
	const session = "ses_drain_left_behind"
	if _, err := consumers.Ensure(testwait.Context(t), session, []string{contracts.LegacyAgentSubject(session)}, 0); err != nil {
		t.Fatalf("ensure: %v", err)
	}
	pull := pullSession(t, consumers, session)
	drainEntered, beginDrain := make(chan struct{}), make(chan struct{})
	letDrainGo := sync.OnceFunc(func() { close(beginDrain) })
	t.Cleanup(letDrainGo)
	pull.drain = func() error {
		close(drainEntered)
		<-beginDrain
		return pull.sub.Drain()
	}
	flushed := make(chan SessionPullFlushEnd, 2)
	pull.flushEnded = func(end SessionPullFlushEnd) { flushed <- end }

	leaving, leave := context.WithCancel(testwait.Context(t))
	defer leave()
	left := make(chan error, 1)
	go func() { left <- pull.Detach(leaving) }()
	testwait.Receive(t, "the first Detach to reach the held drain", drainEntered)
	leave()
	if err := testwait.Receive(t, "the first Detach to return its caller's cancel while its drain is held", left); !errors.Is(err, context.Canceled) {
		t.Fatalf("the first Detach answered %v, want its caller's cancel", err)
	}
	select {
	case end := <-flushed:
		t.Errorf("the first Detach flushed the connection (%v) before its drain was sent: an answer to that flush would confirm an end that the server never got", end)
	default:
	}

	letDrainGo()
	if err := pull.Detach(testwait.Context(t)); err != nil {
		t.Errorf("a later Detach answered %v, want the end of the drain that the first one left behind", err)
	}
	if end := testwait.Receive(t, "control: the later Detach to flush the connection", flushed); end != SessionPullFlushAnswered {
		t.Errorf("control: the later Detach's flush ended with %v, want the server's answer", end)
	}
}

func TestAConcurrentDetachWaitsForDrainInitiationBeforeConfirming(t *testing.T) {
	t.Parallel()
	owner, consumers := sessionConsumersOnStream(t)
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

	if returned, err := pull.Release(rowWait(t), nil); err != nil || returned != 1 {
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

func TestAConcurrentDetachThatEndsLastAnswersTheOutcomeAlreadyRecorded(t *testing.T) {
	t.Parallel()
	_, consumers := sessionConsumersOnStream(t)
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
