package engine_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A failed backoff write must delay another delivery even if another commit wakes the pump: the
// handler runs again no sooner than PumpRetryFirst after it failed, though a wake came between.
func TestFailedBackoffStillWaitsBeforeRetrying(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create function refuse_message_backoff() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
		create trigger refuse_message_backoff before update on messages for each row execute function refuse_message_backoff();`)
	if _, err := st.Pool().Exec(context.Background(), `insert into messages (project, key, kind, payload) values ('p', 'tree/B', 'ping', '{}')`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	ran := make(chan time.Time, 2)
	failures := make(roundFailures, 1)
	e := newEngine(t, engine.Config{Pool: st.PG(), Project: "p", Log: slog.New(failures), Messages: []engine.MessageHandler{{Kind: pingKind, Owner: "test",
		Handle: func(context.Context, pg.Tx, engine.Key, []byte) error {
			if calls.Add(1) <= 2 {
				ran <- time.Now()
			}
			return errors.New("failed handler")
		},
	}}})
	stop := pump(t, e)
	failed := testwait.Receive(t, "the failing handler runs", ran)
	if failure := testwait.Receive(t, "the pump round whose backoff write the trigger refuses", failures); !strings.Contains(failure, "write message backoff") {
		t.Fatalf("the pump round failed with %q, want its backoff write refused", failure)
	}
	// The pump now waits after its failed round; wake it with another kind.
	_, err := e.Submit(context.Background(), engine.Task{Name: "wake", Keys: []engine.Key{engine.Tree("A")}, Root: engine.NoTree(),
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, engine.Send(ctx, tx, engine.Tree("C"), "unhandled", []byte(`{}`))
		})})
	if err != nil {
		t.Fatal(err)
	}
	again := testwait.Receive(t, "the handler runs again", ran)
	stop()
	if waited := again.Sub(failed); waited < engine.PumpRetryFirst {
		t.Fatalf("the handler ran again %s after its delivery failed, within the first retry interval (%s) after a failed backoff write", waited, engine.PumpRetryFirst)
	}
}

// A later message for the same key cannot pass one whose delivery failed and is waiting to retry.
func TestMessagesOnAKeyWaitBehindAFailedDelivery(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table handled (id bigint generated always as identity, v text not null)`)
	var failedOnce atomic.Bool
	e := newEngine(t, engine.Config{Pool: st.PG(), Project: "p", Messages: []engine.MessageHandler{{Kind: pingKind, Owner: "test",
		Handle: func(ctx context.Context, tx pg.Tx, _ engine.Key, payload []byte) error {
			if strings.Contains(string(payload), `"n":1`) && failedOnce.CompareAndSwap(false, true) {
				return errors.New("first delivery fails")
			}
			return insert(ctx, tx, "handled", string(payload))
		},
	}}})
	_, err := e.Submit(context.Background(), engine.Task{Name: "send two", Keys: []engine.Key{engine.Tree("A")}, Root: engine.NoTree(),
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			if err := engine.Send(ctx, tx, engine.Tree("B"), pingKind, []byte(`{"n":1}`)); err != nil {
				return engine.Outcome{}, err
			}
			return engine.Outcome{}, engine.Send(ctx, tx, engine.Tree("B"), pingKind, []byte(`{"n":2}`))
		})})
	if err != nil {
		t.Fatal(err)
	}
	pump(t, e)
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "both messages are delivered", func() bool {
		return count(t, st, `select count(*) from handled`) == 2
	})
	var first string
	if err := st.Pool().QueryRow(context.Background(), `select v from handled order by id limit 1`).Scan(&first); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(first, `"n":1`) {
		t.Fatalf("second message overtook the failed first message: first delivered %s", first)
	}
}
