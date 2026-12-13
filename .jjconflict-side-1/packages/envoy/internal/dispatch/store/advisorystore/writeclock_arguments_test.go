package advisorystore_test

import (
	"context"
	"runtime"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/store/advisorystore"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest/argumentbytes"
	"github.com/sjawhar/envoy/internal/testwait"
)

// A batch tracer sees the opening T0 argument before pgx calls its rewriter. Walking that
// argument must not reach the part's context or takes, even while the context's value changes.
func TestAnOpeningClockArgumentReachesNoPartContextState(t *testing.T) {
	t.Parallel()
	texts := [2]string{"live context text", "another live context text"}
	data := [2][]byte{[]byte("live context bytes"), []byte("other live context bytes")}
	live := &struct {
		slice []string
		table map[string][]byte
	}{
		slice: []string{texts[0]},
		table: map[string][]byte{"context-map-key": data[0]},
	}
	type contextKey struct{}
	ctx := context.WithValue(context.Background(), contextKey{}, live)
	var batch pgx.Batch
	var locks advisorystore.Batch
	locks.Queue(&batch, advisorystore.LockIssueRank("OPENING-CLOCK-CONTEXT"))
	sender := &openingClockSender{}
	locks.Send(ctx, sender, &batch)
	opening := sender.opening
	const clockSQL = `select clock_timestamp()`
	if opening.SQL != clockSQL {
		t.Fatalf("the opening query is %q, want the T0 statement %q", opening.SQL, clockSQL)
	}
	if len(opening.Arguments) != 1 {
		t.Fatalf("the opening T0 has %d arguments, want one rewriter", len(opening.Arguments))
	}

	argumentBytes := func() int {
		bytes := 0
		for _, arg := range opening.Arguments {
			bytes += argumentbytes.Held(arg)
		}
		return bytes
	}
	if bytes := argumentBytes(); bytes != 0 {
		t.Fatalf("the opening T0 arguments reach %d string/byte bytes, want none from the part's context or takes", bytes)
	}
	if _, ok := opening.Arguments[0].(pgx.QueryRewriter); !ok {
		t.Errorf("the opening T0 argument is %T, want a pgx.QueryRewriter", opening.Arguments[0])
	}

	started, stop, stopped := make(chan struct{}), make(chan struct{}), make(chan struct{})
	t.Cleanup(func() {
		close(stop)
		testwait.Receive(t, "the context value's mutator to stop", stopped)
	})
	go func() {
		defer close(stopped)
		close(started)
		for index := 0; ; index ^= 1 {
			select {
			case <-stop:
				return
			default:
			}
			live.slice[0] = texts[index]
			live.table["context-map-key"] = data[index]
			runtime.Gosched()
		}
	}()
	testwait.Receive(t, "the context value's mutator to start", started)
	bytes := 0
	for range 100 {
		bytes += argumentBytes()
		runtime.Gosched()
	}
	if bytes != 0 {
		t.Errorf("the opening T0 arguments reach %d string/byte bytes while the context changes, want none", bytes)
	}
}

// openingClockSender records the opening query before pgx rewriting, without sending it.
type openingClockSender struct{ opening *pgx.QueuedQuery }

func (s *openingClockSender) SendBatch(_ context.Context, batch *pgx.Batch) pgx.BatchResults {
	s.opening = batch.QueuedQueries[0]
	return nil
}
