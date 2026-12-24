package engine_test

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// sentTrace keeps the text of each statement and batch a pool sends.
type sentTrace struct {
	mu   sync.Mutex
	sent []string
}

func (s *sentTrace) add(text string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, strings.ToLower(text))
}

// holding is each text sent so far that holds part.
func (s *sentTrace) holding(part string) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	var found []string
	for _, text := range s.sent {
		if strings.Contains(text, part) {
			found = append(found, text)
		}
	}
	return found
}

func (s *sentTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	s.add(q.SQL)
	return ctx
}
func (*sentTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (s *sentTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, b pgx.TraceBatchStartData) context.Context {
	for _, q := range b.Batch.QueuedQueries {
		s.add(q.SQL)
	}
	return ctx
}
func (*sentTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*sentTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

// roundFailures is a log handler that sends each "pump round failed" record's error on its channel.
type roundFailures chan string

func (roundFailures) Enabled(context.Context, slog.Level) bool { return true }
func (r roundFailures) Handle(_ context.Context, record slog.Record) error {
	if strings.Contains(record.Message, "the pump round failed") {
		var failure string
		record.Attrs(func(a slog.Attr) bool {
			if a.Key == "error" {
				failure = a.Value.String()
			}
			return true
		})
		select {
		case r <- failure:
		default:
		}
	}
	return nil
}
func (r roundFailures) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r roundFailures) WithGroup(string) slog.Handler      { return r }

// Every write the engine sends is a gated write. On a pool that holds the project's leader gate,
// before the boot's epoch take, a queued task, a task under Alone, and the pump's delivery of a due
// message with its backoff are each refused before anything of them is sent. After the take the
// same writes commit. Once another boot of the project takes a newer epoch, a task commits nothing
// and the pool reports its deposal.
func TestEveryEngineWriteIsAGatedWrite(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testpg.Clone(t, "legion_engine_test")
	var deposed atomic.Int32
	open := func(tracer pgx.QueryTracer) *store.Store {
		st, err := store.OpenGated(ctx, dsn, pg.Gate{Project: "p", Deposed: func(*pg.DeposedError) { deposed.Add(1) }}, tracer)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(st.Close)
		return st
	}
	fixture, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(fixture.Close)
	if _, err := fixture.Pool().Exec(ctx, `create table written (v text not null);
		insert into messages (project, key, kind, payload) values ('p', 'tree/B', 'ping', '{"n":1}')`); err != nil {
		t.Fatal(err)
	}
	sent := &sentTrace{}
	gated := open(sent)
	failures := make(roundFailures, 1)
	const kind engine.Kind = "test.gate"
	owners := finalFactOwners(t, kind)
	e := newEngine(t, engine.Config{Pool: gated.PG(), Project: "p", Owners: owners, Log: slog.New(failures),
		Messages: []engine.MessageHandler{{Kind: pingKind, Owner: "test",
			Handle: func(ctx context.Context, tx pg.Tx, _ engine.Key, _ []byte) error {
				return insert(ctx, tx, "written", "message")
			}}}})
	fact := func(submitter engine.Submitter, event string) error {
		_, err := submitter.Submit(ctx, engine.Task{Name: event, Keys: []engine.Key{engine.Tree("A")}, Root: engine.TreeRoot("A"),
			Fact: &engine.FactMark{Kind: kind, Repeat: engine.Final, Source: "test", EventID: event},
			Open: engine.Write(gated.PG(), func(ctx context.Context, tx pg.Tx, _ engine.Turn) (engine.Outcome, error) {
				return engine.Outcome{}, insert(ctx, tx, "written", event)
			})})
		return err
	}
	written := func(v string) int { return count(t, fixture, `select count(*) from written where v = $1`, v) }
	attempts := func() int {
		return count(t, fixture, `select coalesce(sum(attempts), -1)::int from messages where project = 'p'`)
	}

	if err := fact(e, "queued before"); !errors.Is(err, pg.ErrNoEpoch) {
		t.Fatalf("a queued task before the take = %v, want %v", err, pg.ErrNoEpoch)
	}
	if err := fact(engine.Alone(owners), "alone before"); !errors.Is(err, pg.ErrNoEpoch) {
		t.Fatalf("a task under Alone before the take = %v, want %v", err, pg.ErrNoEpoch)
	}
	stop := pump(t, e)
	failure := testwait.ReceiveWithin(t, 10*time.Second, "a pump round", "the pump delivers its due message", failures)
	stop()
	if !strings.Contains(failure, pg.ErrNoEpoch.Error()) {
		t.Fatalf("the pump round before the take failed with %q, want %v", failure, pg.ErrNoEpoch)
	}
	for _, part := range []string{"insert into written", "processed_events", "delete from messages", "update messages"} {
		if texts := sent.holding(part); len(texts) != 0 {
			t.Errorf("before the take the gated pool sent %q", texts)
		}
	}
	if marks := count(t, fixture, `select count(*) from processed_events where source = 'test'`); marks != 0 || written("queued before")+written("alone before") != 0 || attempts() != 0 {
		t.Fatalf("before the take: %d marks, rows queued %d, alone %d, message attempts %d; want nothing written and the message waiting",
			marks, written("queued before"), written("alone before"), attempts())
	}

	if _, err := gated.PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fact(e, "queued after"); err != nil {
		t.Fatalf("a queued task after the take: %v", err)
	}
	if err := fact(engine.Alone(owners), "alone after"); err != nil {
		t.Fatalf("a task under Alone after the take: %v", err)
	}
	stop = pump(t, e)
	testwait.WithinPolling(t, 10*time.Second, 20*time.Millisecond, "the pump delivers the message after the take", func() bool {
		return written("message") == 1
	})
	stop()
	if written("queued after") != 1 || written("alone after") != 1 || attempts() != -1 {
		t.Fatalf("after the take: rows queued %d, alone %d, message attempts %d; want one row each and the message consumed",
			written("queued after"), written("alone after"), attempts())
	}

	if _, err := open(nil).PG().TakeEpoch(ctx); err != nil {
		t.Fatal(err)
	}
	if err := fact(e, "deposed"); !errors.Is(err, pg.ErrDeposed) {
		t.Fatalf("a task after another boot's take = %v, want %v", err, pg.ErrDeposed)
	}
	if written("deposed") != 0 || marked(t, fixture, "deposed") || deposed.Load() != 1 {
		t.Fatalf("after another boot's take: rows %d, marked %v, deposals %d; want nothing written and one deposal",
			written("deposed"), marked(t, fixture, "deposed"), deposed.Load())
	}
}
