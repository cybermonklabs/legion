package catchup

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
)

func TestATurnEntryGoesWithItsLastRequest(t *testing.T) {
	s := &Service{}
	ctx := testwait.Context(t)
	release, err := s.takeContextTurn(ctx, "one")
	if err != nil {
		t.Fatal(err)
	}
	waiting, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() {
		next, err := s.takeContextTurn(waiting, "one")
		if err == nil {
			next()
		}
		done <- err
	}()
	testwait.Until(t, "the second request to wait for its context", func() (int, bool) {
		s.turnMu.Lock()
		defer s.turnMu.Unlock()
		n := s.turns["one"].requests
		return n, n == 2
	})
	cancel()
	if err := testwait.Receive(t, "the canceled waiter", done); !errors.Is(err, context.Canceled) {
		t.Fatalf("canceled waiter = %v", err)
	}
	other, err := s.takeContextTurn(ctx, "two")
	if err != nil {
		t.Fatal(err)
	}
	other()
	release()
	if len(s.turns) != 0 {
		t.Fatalf("finished contexts left %d turn entries", len(s.turns))
	}
	ended, stop := context.WithCancel(ctx)
	stop()
	if release, err := s.takeContextTurn(ended, "three"); err == nil {
		release()
		t.Fatal("an ended request took a turn")
	}
	if len(s.turns) != 0 {
		t.Fatalf("an ended request left %d turn entries", len(s.turns))
	}
}

func TestUnavailableAnswersKeepTheirRetryAndCountTheirReason(t *testing.T) {
	s := &Service{registry: metrics.New()}
	s.unavailableAnswers = s.registry.NewCounter(UnavailableAnswersSeries, "Unavailable answers by reason.")
	err := fmt.Errorf("held context: %w", &unavailableError{reason: "context_held", retry: 10 * time.Second})
	for _, refusal := range []*listenerwire.CatchupRefusal{s.operationRefusal(err, "context", "request"), s.readRefusal(err, "read", "request")} {
		if refusal.Code != listenerwire.CatchupRefusalUnavailable || refusal.RetryAfterMs == nil || *refusal.RetryAfterMs != 10000 {
			t.Fatalf("held refusal = %+v, want unavailable and 10000 ms", refusal)
		}
	}
	got := contextRefusal("change", err)
	if got.Refused != "unavailable" || got.RetryAfterMs != 10000 {
		t.Fatalf("context refusal = %+v, want unavailable and 10000 ms", got)
	}
	fractional := contextRefusal("change", &unavailableError{reason: "context_rate", retry: 1001 * time.Microsecond})
	if fractional.RetryAfterMs != 2 {
		t.Fatalf("fractional retry = %d ms, want 2", fractional.RetryAfterMs)
	}
	if text := string(s.registry.Text(UnavailableAnswersSeries)); !strings.Contains(text, `envoy_catchup_unavailable_answers_total{reason="context_held"} 2`) {
		t.Fatalf("reason count after two answers: %s", text)
	}
}

func TestAQueuedChangeGetsItsWholeActiveRequestTime(t *testing.T) {
	s := &Service{settings: Values{RequestTime: 40 * time.Second}}
	release, err := s.takeContextTurn(testwait.Context(t), "one")
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan time.Duration, 1)
	ctx := testwait.Context(t)
	go func() {
		queued, cancelQueue := context.WithCancel(ctx)
		defer cancelQueue()
		next, err := s.takeContextTurn(queued, "one")
		if err != nil {
			done <- 0
			return
		}
		defer next()
		active, cancel := headWriteContext(s.headWriteBound(context.WithoutCancel(ctx)))
		defer cancel()
		deadline, _ := active.Deadline()
		done <- time.Until(deadline)
	}()
	testwait.Until(t, "the second change waiting", func() (int, bool) {
		s.turnMu.Lock()
		defer s.turnMu.Unlock()
		n := s.turns["one"].requests
		return n, n == 2
	})
	release()
	if remaining := testwait.Receive(t, "the new active deadline", done); remaining < 39*time.Second || remaining > 40*time.Second {
		t.Fatalf("active request has %s left, want a fresh 40s rather than its queue deadline", remaining)
	}
}
