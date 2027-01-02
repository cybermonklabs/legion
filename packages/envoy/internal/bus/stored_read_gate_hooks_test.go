//go:build testhooks

package bus

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestReadsByNumberStartInEvenStepsWhateverTheNumbersHold(t *testing.T) {
	t.Parallel()
	const reads, lateEvery, late = 1_200, 100, 5 * storedReadStep
	fake := clocktest.New(time.Now())
	var behind atomic.Int64
	clk := clocktest.WithNow(fake, func() time.Time { return fake.Now().Add(time.Duration(behind.Load())) })
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	var numbers []uint64
	for i := range 3 {
		ack, err := owner.JS().Publish("notifications.agent.ses_gate", fmt.Appendf(nil, `{"n":%d}`, i))
		if err != nil {
			t.Fatalf("store message %d: %v", i, err)
		}
		numbers = append(numbers, ack.Sequence)
	}
	if err := owner.JS().DeleteMsg(Stream, numbers[1]); err != nil {
		t.Fatalf("delete the message at %d: %v", numbers[1], err)
	}
	starts := make(chan time.Time, reads)
	client := serverClient(t, testnats.URL(t), WithClock(clk), WithKeepClock(clocktest.New(fake.Now())), withBeforeRequestSend(func() { starts <- clk.Now() }))
	for len(starts) > 0 {
		<-starts
	}
	ctx := testwait.Context(t)
	asked, ended := make(chan uint64, reads), make(chan error, 2*StoredReadsAtOnce)
	for i := range reads {
		asked <- numbers[i%len(numbers)]
	}
	close(asked)
	for range 2 * StoredReadsAtOnce {
		go func() {
			var failed []error
			for number := range asked {
				if err := readByNumber(ctx, client, number); err != nil && !errors.Is(err, nats.ErrMsgNotFound) {
					failed = append(failed, err)
				}
			}
			ended <- errors.Join(failed...)
		}()
	}
	began := testwait.Receive(t, "the first read to start", starts)
	before := began
	for i := 1; i < reads; i++ {
		due, turn := fake.Now().Add(storedReadStep), before.Add(storedReadStep)
		fake.AwaitArmedWhere(t, "the next read to wait for its turn", func(armed []time.Time) bool {
			return len(starts) > 0 || slices.ContainsFunc(armed, due.Equal)
		})
		if len(starts) > 0 {
			t.Fatalf("read %d started %s after the one before it, want %s", i, (<-starts).Sub(before), storedReadStep)
		}
		if i%lateEvery == 0 {
			behind.Add(int64(late))
			turn = turn.Add(late)
		}
		fake.Set(due)
		if at := testwait.Receive(t, "the next read to start", starts); !at.Equal(turn) {
			t.Fatalf("read %d started at %s, want it at its turn %s", i, at, turn)
		}
		before = turn
	}
	for range 2 * StoredReadsAtOnce {
		if err := testwait.Receive(t, "the reads to end", ended); err != nil {
			t.Errorf("the reads of a stored and a deleted number: %v", err)
		}
	}
	if took, want := before.Sub(began), (reads-1)*storedReadStep+(reads-1)/lateEvery*late; took != want {
		t.Errorf("%d reads started over %s, want %s", reads, took, want)
	}
}

func TestAReadThatWasSentHoldsTheOthersWhereItEndsInAReconnect(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		waits string
		flush bool
	}{
		{waits: "the server's confirmation of its send", flush: true},
		{waits: "its answer"},
	} {
		t.Run("while it waits for "+row.waits, func(t *testing.T) {
			t.Parallel()
			fake := clocktest.New(time.Now())
			replies := testnats.StartReplyHold(t, testnats.URL(t))
			hold := testnats.StartHandshakeHold(t, replies.URL())
			client := serverClient(t, hold.URL(), WithClock(fake), WithRequestWait(storedMessageWait), WithStreamSubjectsRefresh(time.Hour))
			conn := client.Connection()
			ctx := testwait.Context(t)
			replies.Hold(storedMessageAPI)
			waits := make(chan struct{})
			if row.flush {
				flush := replies.HoldFlush(storedMessageAPI)
				go func() {
					<-flush.Withheld()
					close(waits)
				}()
			} else {
				begins := sync.OnceFunc(func() { close(waits) })
				client.replyWaitBegins.Store(&begins)
				t.Cleanup(func() { client.replyWaitBegins.Store(nil) })
			}
			end := fake.Now().Add(storedMessageWait)
			call := startHeldCall(func() error { return readByNumber(ctx, client, 1) })
			testwait.Receive(t, "the read to wait for "+row.waits, waits)
			fake.AwaitArmedAt(t, "the end of the read's wait", end)
			release := hold.HoldWriteLockUnfrozen(t, conn)
			fake.Set(end)
			err := answeredWhileHeld(t, conn, "a read by number that ends while it waits for "+row.waits, call)
			release()
			if !errors.Is(err, ErrStoredReadUnanswered) || errors.Is(err, ErrReconnecting) {
				t.Fatalf("a read that was sent ended with %v while nats.go held its lock, want %v and not %v, which says that it was not sent", err, ErrStoredReadUnanswered, ErrReconnecting)
			}
			if err := readByNumber(ctx, client, 2); !errors.Is(err, ErrStoredReadsHeld) {
				t.Errorf("a read after it ended with %v, want %v: the server may still work on the first", err, ErrStoredReadsHeld)
			}
		})
	}
}

func TestAReadByNumberThatHeardARefusalIsNotSentAgain(t *testing.T) {
	t.Parallel()
	relayed, requests := readsInHandAt(t)
	hold := testnats.StartReplyHold(t, relayed)
	client := serverClient(t, hold.URL())
	flush := hold.HoldFlush(storedMessageAPI)
	dials := make(chan struct{}, 8)
	dialIn := func(context.Context) { dials <- struct{}{} }
	client.definiteDialIn.Store(&dialIn)
	ended := beginReads(testwait.Context(t), client, 1, 1)
	request := testwait.Receive(t, "the read by number", requests)
	if number := askedNumber(t, request); number != 1 {
		t.Fatalf("the read asked for %d, want 1", number)
	}
	testwait.Receive(t, "the flush after the read's publish to be withheld", flush.Withheld())
	hearPublishRefusal(client.Connection(), permissionsViolationOf(storedMessageAPI))
	testwait.Quiet(t, "a second copy of the read by number", requests, 3*time.Second,
		"a read by number is sent once, since the server can still work on the first copy that the refusal may not be about")
	err := testwait.Receive(t, "the read's end", ended)
	if !errors.Is(err, ErrStoredReadUnanswered) || !errors.Is(err, ErrPublishUncertain) {
		t.Fatalf("a read by number that heard a refusal of its subject ended with %v, want ErrStoredReadUnanswered and ErrPublishUncertain", err)
	}
	if len(dials) != 0 {
		t.Fatalf("a read by number that heard a refusal of its subject dialed %d connections for a definite answer, want none", len(dials))
	}
}

func TestAReadByNumberKeepsTheAnswerQueuedBeforeItsCallerEnded(t *testing.T) {
	t.Parallel()
	const reads = 40
	owner, err := ConnectOwningStream([]string{testnats.URL(t)}, answered(t, WithReplicas(1))...)
	if err != nil {
		t.Fatalf("connect owning the stream: %v", err)
	}
	t.Cleanup(owner.Close)
	stored, err := owner.JS().Publish("notifications.agent.ses_queued_read", []byte(`{"n":1}`))
	if err != nil {
		t.Fatalf("store the message to read: %v", err)
	}
	client := serverClient(t, testnats.URL(t), WithStreamSubjectsRefresh(time.Hour))
	monitor := testnats.Connect(t, testnats.URL(t))
	requests := make(chan *nats.Msg, 4*reads)
	if _, err := monitor.ChanSubscribe(storedMessageAPI, requests); err != nil {
		t.Fatalf("watch the reads by number: %v", err)
	}
	if err := monitor.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the watch of the reads by number: %v", err)
	}
	for read := range reads {
		ctx, cancel := context.WithCancel(testwait.Context(t))
		queued := func(_ context.Context, answered func() bool) {
			testwait.Eventually(t, "the read's answer to be queued before its caller ends", answered)
			cancel()
		}
		client.storedReadSelect.Store(&queued)
		_, err := client.StoredMessageExists(ctx, stored.Sequence)
		cancel()
		if err != nil {
			t.Fatalf("read %d of %d: a read by number whose answer was queued before its caller ended answered %v, want the queued answer", read+1, reads, err)
		}
	}
	if err := client.Connection().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the reader's connection: %v", err)
	}
	if err := monitor.FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("flush the watch of the reads by number: %v", err)
	}
	sends := 0
	for len(requests) > 0 {
		var asked struct {
			Sequence uint64 `json:"seq"`
		}
		if json.Unmarshal((<-requests).Data, &asked) == nil && asked.Sequence == stored.Sequence {
			sends++
		}
	}
	if sends != reads {
		t.Fatalf("%d reads by number of %d, each with its answer queued before its caller ended, sent %d requests for it, want exactly one each", reads, stored.Sequence, sends)
	}
}
