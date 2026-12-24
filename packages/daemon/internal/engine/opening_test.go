package engine_test

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/engine"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type openingTrace struct {
	mu    sync.Mutex
	trips []string
}

func (r *openingTrace) add(value string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.trips = append(r.trips, value)
}
func (r *openingTrace) take() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := r.trips
	r.trips = nil
	return out
}
func (r *openingTrace) TraceQueryStart(ctx context.Context, _ *pgx.Conn, q pgx.TraceQueryStartData) context.Context {
	r.add(q.SQL)
	return ctx
}
func (*openingTrace) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}
func (r *openingTrace) TraceBatchStart(ctx context.Context, _ *pgx.Conn, b pgx.TraceBatchStartData) context.Context {
	var texts []string
	for _, q := range b.Batch.QueuedQueries {
		texts = append(texts, q.SQL+" "+fmt.Sprint(q.Arguments))
	}
	r.add("batch: " + strings.Join(texts, " ; "))
	return ctx
}
func (*openingTrace) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}
func (*openingTrace) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData)     {}

// The opening batch contains both key locks in order, the message consume and the fact mark;
// outside the empty body, the only other round trip is COMMIT.
func TestTheOpeningBatchCarriesLocksConsumeAndMark(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	dsn := testpg.Clone(t, "legion_engine_opening")
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	var messageID int64
	if err := st.Pool().QueryRow(ctx, `insert into messages (project, key, kind, payload) values ('p', 'tree/a', 'probe', '{}') returning id`).Scan(&messageID); err != nil {
		t.Fatal(err)
	}
	trace := &openingTrace{}
	pool, err := pg.Open(ctx, dsn, pg.WithTracer(trace))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	const kind engine.Kind = "test.opening"
	e := newEngine(t, engine.Config{Pool: pool, Project: "p", Owners: finalFactOwners(t, kind)})
	task := engine.Task{
		Name: "opening", Keys: []engine.Key{engine.Tree("b"), engine.Tree("a")}, Root: engine.NoTree(),
		Fact: &engine.FactMark{Kind: kind, Repeat: engine.Final, Source: "test", EventID: "opening"},
		Open: engine.Write(pool, func(context.Context, pg.Tx, engine.Turn) (engine.Outcome, error) { return engine.Outcome{}, nil }),
	}
	engine.MessageTaskForTest(&task, messageID)
	trace.take()
	done, err := e.Submit(ctx, task)
	if err != nil || !done.Ran || !done.Turn.FirstSeen {
		t.Fatalf("Submit = %+v, %v; want a delivered first-seen fact", done, err)
	}
	trips := trace.take()
	if len(trips) != 2 {
		t.Fatalf("round trips = %q, want opening batch and COMMIT", trips)
	}
	opening := strings.ToLower(trips[0])
	if !strings.HasPrefix(opening, "batch: ") || !strings.EqualFold(trips[1], "commit") {
		t.Fatalf("round trips = %q, want batch and COMMIT", trips)
	}
	last := -1
	for _, statement := range []string{"begin", "pg_advisory_xact_lock(1208006", "order by h", "tree/a", "tree/b", "delete from messages", "insert into processed_events", "pg_current_xact_id"} {
		index := strings.Index(opening[last+1:], statement)
		if index < 0 {
			t.Fatalf("opening batch %q lacks %q after offset %d", opening, statement, last)
		}
		last += index + 1
	}
}
