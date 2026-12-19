package bus

import (
	"context"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"
)

// sendsOfARead is a read sent again (ReadAgain) that answers each of its sends as answer says, by
// the send's number from 0, and records the context each send was made under and when it began.
// No server is behind it.
type sendsOfARead struct {
	answer func(ctx context.Context, n int) (string, error)
	mu     sync.Mutex
	ctxs   []context.Context
	began  []time.Time
}

func (s *sendsOfARead) read(ctx context.Context) (string, error) {
	s.mu.Lock()
	n := len(s.ctxs)
	s.ctxs = append(s.ctxs, ctx)
	s.began = append(s.began, time.Now())
	s.mu.Unlock()
	return s.answer(ctx, n)
}

// made is the context of each send and the moment it began, read once every other goroutine of
// the row's bubble is durably blocked or has returned (synctest.Wait), so a send abandoned at its
// limit has returned too.
func (s *sendsOfARead) made() ([]context.Context, []time.Time) {
	synctest.Wait()
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.ctxs), slices.Clone(s.began)
}

// unansweredSend is a send the server never answers: it returns once its context ends, with that
// context's error, as nats.go returns a request whose context ended.
func unansweredSend(ctx context.Context) (string, error) {
	<-ctx.Done()
	return "", ctx.Err()
}

// readAgainRequest names the read of this file's rows.
const readAgainRequest = "ENVOY_READ_AGAIN STREAM.INFO"

// A read sent again (ReadAgain) whose first send the server leaves unanswered abandons that send at
// its read limit, firstReadLimit, with the context the send was made under ended there, and sends
// it again bucketAppliedInterval later. The answer of that second send is returned, and its own
// context has ended once ReadAgain returns. The row runs in a synctest bubble, whose clock is the
// wall clock a read whose context carries no run of reads arms its limits on (readLimitOf), and
// which moves to the limit once every goroutine of the bubble waits.
func TestAReadSentAgainEndsALostSendsContextAtItsLimitAndSendsAgain(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const second = "the second send's answer"
		sends := &sendsOfARead{answer: func(ctx context.Context, n int) (string, error) {
			if n == 0 {
				return unansweredSend(ctx)
			}
			return second, nil
		}}
		start := time.Now()
		got, err := ReadAgain(t.Context(), slog.New(slog.DiscardHandler), readAgainRequest, sends.read)
		returned := time.Now()
		ctxs, began := sends.made()
		resent := start.Add(firstReadLimit + bucketAppliedInterval)
		switch {
		case err != nil || got != second:
			t.Fatalf("ReadAgain = %q, %v; want %q", got, err, second)
		case len(ctxs) != 2:
			t.Fatalf("ReadAgain made %d sends, want 2: the lost one and the one that answered", len(ctxs))
		case !began[0].Equal(start) || !began[1].Equal(resent) || !returned.Equal(resent):
			t.Fatalf("the sends began %v and %v into the read, which returned %v into it; want 0, %v and %v",
				began[0].Sub(start), began[1].Sub(start), returned.Sub(start), resent.Sub(start), resent.Sub(start))
		}
		if deadline, ok := ctxs[0].Deadline(); !ok || !deadline.Equal(start.Add(firstReadLimit)) || !errors.Is(ctxs[0].Err(), context.DeadlineExceeded) {
			t.Fatalf("the lost send's context has the deadline %v into the read (%t) and ended with %v; want it ended at its read limit, %v",
				deadline.Sub(start), ok, ctxs[0].Err(), firstReadLimit)
		}
		if !errors.Is(ctxs[1].Err(), context.Canceled) {
			t.Fatalf("the answered send's context ended with %v once ReadAgain returned, want context.Canceled", ctxs[1].Err())
		}
	})
}

// A read sent again whose send the server answers with an error returns that error at once, named
// by its request and wrapping the server's own, with the value the send returned beside it, and
// sends nothing again: only a send the server leaves unanswered is sent again.
func TestAReadSentAgainReturnsTheServersErrorAtOnceWithItsValue(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		const partial = "the page before the refusal"
		refusal := errors.New("nats: API error: code=503 err_code=10008 description=JetStream system temporarily unavailable")
		sends := &sendsOfARead{answer: func(context.Context, int) (string, error) { return partial, refusal }}
		start := time.Now()
		got, err := ReadAgain(t.Context(), slog.New(slog.DiscardHandler), readAgainRequest, sends.read)
		took := time.Since(start)
		ctxs, _ := sends.made()
		switch {
		case !errors.Is(err, refusal) || !strings.HasPrefix(err.Error(), readAgainRequest+": ") || got != partial:
			t.Fatalf("ReadAgain = %q, %v; want %q and the server's error, named %q", got, err, partial, readAgainRequest)
		case len(ctxs) != 1 || took != 0:
			t.Fatalf("ReadAgain made %d sends over %v, want 1 at once: the server's error is an answer", len(ctxs), took)
		}
	})
}

// A read sent again that no send answers ends when its context does, at the deadline its caller
// gave the whole read, RequestTimeout here, and not before: each send is abandoned at its read
// limit, firstReadLimit and twice the one before after each, up to RequestTimeout, and sent again
// bucketAppliedInterval later, until the context ends during a send. Its error reads as unanswered
// and as the context's deadline, and the context of every send has ended. The row runs in a
// synctest bubble, whose clock moves to each limit and to the deadline once every goroutine waits.
func TestAReadSentAgainThatNoSendAnswersEndsAtItsContextsDeadline(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		sends := &sendsOfARead{answer: func(ctx context.Context, _ int) (string, error) { return unansweredSend(ctx) }}
		ctx, cancel := context.WithTimeout(t.Context(), RequestTimeout)
		defer cancel()
		start := time.Now()
		got, err := ReadAgain(ctx, slog.New(slog.DiscardHandler), readAgainRequest, sends.read)
		took := time.Since(start)
		ctxs, began := sends.made()
		if got != "" || !errors.Is(err, context.DeadlineExceeded) || !unanswered(err) || took != RequestTimeout {
			t.Fatalf("ReadAgain = %q, %v after %v; want no value and an unanswered deadline after %v", got, err, took, RequestTimeout)
		}
		var want []time.Duration
		for at, limit := time.Duration(0), firstReadLimit; at < RequestTimeout; at, limit = at+limit+bucketAppliedInterval, min(2*limit, RequestTimeout) {
			want = append(want, at)
		}
		offsets := make([]time.Duration, len(began))
		for i, at := range began {
			offsets[i] = at.Sub(start)
		}
		if !slices.Equal(offsets, want) {
			t.Fatalf("the sends began %v into the read, want %v: each at the limit of the one before, which doubles, after bucketAppliedInterval", offsets, want)
		}
		for i, sent := range ctxs {
			if sent.Err() == nil {
				t.Fatalf("send %d of %d still has a live context after ReadAgain returned", i+1, len(ctxs))
			}
		}
	})
}

// A cancelled read can settle after its caller returns and the next read starts using the same
// run. Concurrent losses, answers and reads of that run's limit must keep the existing bounds.
func TestSharedReadLimitConcurrentSettlementStaysWithinBounds(t *testing.T) {
	t.Parallel()
	limit := readLimitOf(WithReadLimit(t.Context()))
	start := make(chan struct{})
	var workers sync.WaitGroup
	for _, update := range []func(){
		limit.lost,
		func() { limit.answered(0) },
		func() { limit.answered(time.Second) },
		func() { limit.answered(RequestTimeout) },
	} {
		workers.Go(func() {
			<-start
			for range 1000 {
				update()
				if got := limit.current(); got < firstReadLimit || got > RequestTimeout {
					t.Errorf("shared read limit = %v, want between %v and %v", got, firstReadLimit, RequestTimeout)
					return
				}
			}
		})
	}
	close(start)
	workers.Wait()
	limit.answered(RequestTimeout)
	limit.lost()
	if got := limit.current(); got != RequestTimeout {
		t.Fatalf("a lost read at the cap sets the limit to %v, want %v", got, RequestTimeout)
	}
	limit.answered(0)
	if got := limit.current(); got != firstReadLimit {
		t.Fatalf("an immediate answer sets the limit to %v, want %v", got, firstReadLimit)
	}
	limit.lost()
	if got := limit.current(); got != 2*firstReadLimit {
		t.Fatalf("a lost read at the floor sets the limit to %v, want %v", got, 2*firstReadLimit)
	}
}
