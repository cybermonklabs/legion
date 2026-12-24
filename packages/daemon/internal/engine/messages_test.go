package engine_test

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const pingKind engine.MessageKind = "ping"

// messageEngine is an engine of project p over st whose ping handler writes the payload's key to
// handled, or fails while fail answers an error.
func messageEngine(t *testing.T, st *store.Store, fail func() error) *engine.Engine {
	t.Helper()
	return newEngine(t, engine.Config{Pool: st.PG(), Project: "p", Messages: []engine.MessageHandler{{
		Kind: pingKind, Owner: "workflow",
		Handle: func(ctx context.Context, tx pg.Tx, to engine.Key, payload []byte) error {
			if fail != nil {
				if err := fail(); err != nil {
					return err
				}
			}
			return insert(ctx, tx, "handled", to.String()+" "+string(payload))
		},
	}}})
}

// pump runs e's pump until the returned stop is called, which waits for the pump to return.
func pump(t *testing.T, e *engine.Engine) (stop func()) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	returned := make(chan error, 1)
	go func() { returned <- e.Pump(ctx) }()
	var once bool
	stop = func() {
		if once {
			return
		}
		once = true
		cancel()
		if err := testwait.Receive(t, "the pump's return", returned); err != nil {
			t.Errorf("Pump returned %v, want nil once its context ended", err)
		}
	}
	t.Cleanup(stop)
	return stop
}

// send commits a task on from whose body sends one ping to to, due at due (zero: at once).
func send(t *testing.T, e *engine.Engine, st *store.Store, from, to engine.Key, payload string, due time.Time) {
	t.Helper()
	_, err := e.Submit(context.Background(), engine.Task{Name: "send", Keys: []engine.Key{from}, Root: engine.RootOf(from),
		Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
			if due.IsZero() {
				return engine.Outcome{}, engine.Send(ctx, tx, to, pingKind, []byte(payload))
			}
			return engine.Outcome{}, engine.SendAt(ctx, tx, to, pingKind, []byte(payload), due)
		})})
	if err != nil {
		t.Fatalf("the sending task: %v", err)
	}
}

// A message whose sender committed and whose wake was lost with its engine is delivered once by
// the next engine's pump. A third engine's pump then delivers a later message to the same key and
// does not deliver the first again: a pump delivers a key's messages in order, so the later one
// comes after any earlier one still there.
func TestAMessageIsDeliveredOnceAcrossACrashBeforeTheWake(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table handled (v text not null)`)
	first := messageEngine(t, st, nil)
	engine.DropWakes(first)
	send(t, first, st, engine.Tree("A"), engine.Tree("B"), `{"n":1}`, time.Time{})
	if got := count(t, st, `select count(*) from messages where project = 'p'`); got != 1 {
		t.Fatalf("the committed send left %d messages, want 1", got)
	}
	stop := pump(t, messageEngine(t, st, nil))
	testwait.Eventually(t, "the second engine delivers the message", func() bool {
		return count(t, st, `select count(*) from handled`) == 1
	})
	stop()
	third := messageEngine(t, st, nil)
	stop = pump(t, third)
	send(t, third, st, engine.Tree("A"), engine.Tree("B"), `{"n":2}`, time.Time{})
	testwait.Eventually(t, "the third engine delivers a later message to the key", func() bool {
		return count(t, st, `select count(*) from handled where v = 'tree/B {"n":2}'`) == 1
	})
	stop()
	if got := count(t, st, `select count(*) from handled where v = 'tree/B {"n":1}'`); got != 1 {
		t.Fatalf("the message was handled %d times across three engines, want once", got)
	}
	if got := count(t, st, `select count(*) from messages`); got != 0 {
		t.Fatalf("%d messages remain after their delivery, want 0", got)
	}
}

// A message is delivered while another transaction holds the outbox table locked: the messages
// table is apart from the outbox.
func TestAnOutboxOutageDelaysNoMessage(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table handled (v text not null)`)
	ctx := context.Background()
	outage, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = outage.Rollback(ctx) }()
	if _, err := outage.Exec(ctx, `lock table outbox in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	e := messageEngine(t, st, nil)
	pump(t, e)
	send(t, e, st, engine.Tree("A"), engine.Tree("B"), `{}`, time.Time{})
	testwait.WithinPolling(t, 2*time.Second, 20*time.Millisecond, "the message is handled during the outbox outage", func() bool {
		return count(t, st, `select count(*) from handled`) == 1
	})
}

// A timer whose engine stopped before it fell due is delivered once by the next engine, and not
// before it is due. That engine then delivers a later message to the same key and does not deliver
// the timer again: a pump delivers a key's messages in order, so the later one comes after the
// timer if it were still there.
func TestADueTimerIsDeliveredOnceAcrossACrash(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table handled (v text not null, at timestamptz not null default clock_timestamp())`)
	first := messageEngine(t, st, nil)
	stop := pump(t, first)
	due := time.Now().Add(300 * time.Millisecond)
	send(t, first, st, engine.Tree("A"), engine.Tree("B"), `{}`, due)
	stop()
	if got := count(t, st, `select count(*) from messages`); got != 1 {
		t.Fatalf("the stopped engine left %d timers, want its one timer kept", got)
	}
	second := messageEngine(t, st, nil)
	pump(t, second)
	testwait.Eventually(t, "the timer is delivered", func() bool { return count(t, st, `select count(*) from handled`) == 1 })
	if got := count(t, st, `select count(*) from handled where at < $1`, due); got != 0 {
		t.Fatal("the timer was delivered before it was due")
	}
	send(t, second, st, engine.Tree("A"), engine.Tree("B"), `{"n":2}`, time.Time{})
	testwait.Eventually(t, "a later message to the key is delivered", func() bool {
		return count(t, st, `select count(*) from handled where v = 'tree/B {"n":2}'`) == 1
	})
	if got := count(t, st, `select count(*) from handled where v = 'tree/B {}'`); got != 1 {
		t.Fatalf("the timer was delivered %d times, want once", got)
	}
}

// A delivery that fails counts an attempt and waits its backoff before it is delivered again.
func TestAFailingMessageWaitsItsBackoff(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table handled (v text not null)`)
	var attempts atomic.Int32
	errHandler := errors.New("the handler fails its first delivery")
	e := messageEngine(t, st, func() error {
		if attempts.Add(1) == 1 {
			return errHandler
		}
		return nil
	})
	pump(t, e)
	send(t, e, st, engine.Tree("A"), engine.Tree("B"), `{}`, time.Time{})
	testwait.Eventually(t, "the failed delivery counts its attempt", func() bool {
		return count(t, st, `select count(*) from messages where attempts = 1 and due_at > now()`) == 1
	})
	if testwait.Holds(700*time.Millisecond, 20*time.Millisecond, func() bool { return attempts.Load() > 1 }) {
		t.Fatal("the failed message was delivered again before its one-second backoff")
	}
	testwait.Eventually(t, "the message is delivered after its backoff", func() bool {
		return count(t, st, `select count(*) from handled`) == 1
	})
}

// Send refuses a payload over PayloadMax, a payload that is not JSON, a send from an engine with
// no project and a send outside a task.
func TestAPayloadOverItsBoundIsRefused(t *testing.T) {
	t.Parallel()
	st := storeRig(t, `create table handled (v text not null)`)
	try := func(e *engine.Engine, payload []byte) error {
		_, err := e.Submit(context.Background(), engine.Task{Name: "send", Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot("A"),
			Open: engine.Write(st.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
				return engine.Outcome{}, engine.Send(ctx, tx, engine.Tree("B"), pingKind, payload)
			})})
		return err
	}
	e := messageEngine(t, st, nil)
	over := []byte(`"` + strings.Repeat("x", 65_537-2) + `"`)
	if err := try(e, over); !errors.Is(err, engine.ErrPayloadTooLarge) {
		t.Fatalf("a payload of %d bytes returned %v, want ErrPayloadTooLarge", len(over), err)
	}
	if err := try(e, []byte(`{not json`)); err == nil {
		t.Fatal("a payload that is not JSON was sent")
	}
	if err := try(newEngine(t, engine.Config{Pool: st.PG()}), []byte(`{}`)); !errors.Is(err, engine.ErrNoProject) {
		t.Fatalf("a send from an engine with no project returned %v, want ErrNoProject", err)
	}
	if err := st.PG().Write(context.Background(), func(ctx context.Context, tx pg.Tx) error {
		if err := engine.Send(ctx, tx, engine.Tree("B"), pingKind, []byte(`{}`)); !errors.Is(err, engine.ErrNoTask) {
			t.Errorf("a send outside a task returned %v, want ErrNoTask", err)
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	if got := count(t, st, `select count(*) from messages`); got != 0 {
		t.Fatalf("refused sends left %d messages, want 0", got)
	}
}
