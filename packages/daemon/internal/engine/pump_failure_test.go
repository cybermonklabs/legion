package engine_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A failed backoff write must delay another delivery even if another commit wakes the pump.
func TestFailedBackoffStillWaitsBeforeRetrying(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create function refuse_message_backoff() returns trigger language plpgsql as $$ begin raise exception 'refused'; end $$;
		create trigger refuse_message_backoff before update on messages for each row execute function refuse_message_backoff();`)
	if _, err := st.Pool().Exec(context.Background(), `insert into messages (project, key, kind, payload) values ('p', 'tree/B', 'ping', '{}')`); err != nil {
		t.Fatal(err)
	}
	var calls atomic.Int32
	e := newEngine(t, engine.Config{Pool: st.PG(), Project: "p", Messages: []engine.MessageHandler{{Kind: pingKind, Owner: "test",
		Handle: func(context.Context, pg.Tx, engine.Key, []byte) error {
			calls.Add(1)
			return errors.New("failed handler")
		},
	}}})
	stop := pump(t, e)
	testwait.Eventually(t, "the failing handler runs", func() bool { return calls.Load() == 1 })
	// Allow the backoff update to hit the rejecting trigger, then wake the pump with another kind.
	time.Sleep(150 * time.Millisecond)
	_, err := e.Submit(context.Background(), engine.Task{Name: "wake", Keys: []engine.Key{engine.Tree("A")}, Root: engine.NoTree(),
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			return engine.Outcome{}, engine.Send(ctx, tx, engine.Tree("C"), "unhandled", []byte(`{}`))
		})})
	if err != nil {
		t.Fatal(err)
	}
	time.Sleep(400 * time.Millisecond)
	stop()
	if got := calls.Load(); got != 1 {
		t.Fatalf("handler ran %d times within the first retry interval after a failed backoff write; want 1", got)
	}
}

// A later message for the same key cannot pass one whose delivery failed and is waiting to retry.
func TestMessagesOnAKeyWaitBehindAFailedDelivery(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table handled (id bigint generated always as identity, v text not null)`)
	var failedOnce atomic.Bool
	e := newEngine(t, engine.Config{Pool: st.PG(), Project: "p", Messages: []engine.MessageHandler{{Kind: pingKind, Owner: "test",
		Handle: func(ctx context.Context, tx pg.Tx, _ engine.Key, payload []byte) error {
			if strings.Contains(string(payload), `"n": 1`) && failedOnce.CompareAndSwap(false, true) {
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
	if !strings.Contains(first, `"n": 1`) {
		t.Fatalf("second message overtook the failed first message: first delivered %s", first)
	}
}
