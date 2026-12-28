package bus

import (
	"context"
	"log/slog"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

type deadlinePassedContext struct{ context.Context }

func (deadlinePassedContext) Deadline() (time.Time, bool) { return time.Now().Add(-time.Second), true }

func TestADialPastItsDeadlineReturnsAnError(t *testing.T) {
	t.Parallel()
	conn, err := connectWithContext(deadlinePassedContext{context.Background()}, newCallbackLines(slog.Default(), "deadline-test"), "deadline-test", []string{"nats://127.0.0.1:1"}, nil, nil, clock.Real(), connectCallbacks{}, nil)
	if err == nil {
		t.Fatalf("connectWithContext past its deadline returned conn=%v and no error", conn)
	}
	if conn != nil {
		t.Fatalf("connectWithContext past its deadline returned a connection with %v", err)
	}
}
