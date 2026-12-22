package corerun_test

import (
	"context"
	"errors"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/clock/clocktest"
	"github.com/sjawhar/legion/daemon/internal/corerun"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store"
)

// sentText records each statement a store's connections send, each statement of a batch among
// them (pgx.QueryTracer, pgx.BatchTracer): a write's BEGIN is the first statement of its opening
// batch.
type sentText struct {
	mu  sync.Mutex
	sql []string
}

func (s *sentText) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sql = append(s.sql, data.SQL)
	return ctx
}

func (*sentText) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (s *sentText) TraceBatchStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, query := range data.Batch.QueuedQueries {
		s.sql = append(s.sql, query.SQL)
	}
	return ctx
}

func (*sentText) TraceBatchQuery(context.Context, *pgx.Conn, pgx.TraceBatchQueryData) {}

func (*sentText) TraceBatchEnd(context.Context, *pgx.Conn, pgx.TraceBatchEndData) {}

func (s *sentText) since(n int) []string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]string(nil), s.sql[n:]...)
}

func (s *sentText) len() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.sql)
}

// Both standalone core openers use the scoped transaction runner. Before the epoch take, neither
// sends any SQL. After the take, both commit through the epoch gate and project barrier.
func TestACorerunApplyBeforeTheEpochTakeIsRefusedBeforeItIsSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw := pointPool(t)
	point := tallyPoint("s", 1)
	openObligation(t, raw, point)
	sent := &sentText{}
	const project = "LEGION"
	st, err := store.OpenGated(ctx, raw.Config().ConnString(), pg.Gate{Project: project, Deposed: func(*pg.DeposedError) {}}, sent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	r := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](st.Pool(), pointTally{}).WithClock(clocktest.New(epoch))
	before := sent.len()
	if _, err := r.Apply(ctx, "s", "add-before-take", tallyEvent{Kind: "add", N: 5}); !errors.Is(err, pg.ErrNoEpoch) {
		t.Fatalf("a corerun apply before the epoch take = %v, want pg.ErrNoEpoch", err)
	}
	if delivered, err := r.DeliverPoint(ctx, point); delivered || !errors.Is(err, pg.ErrNoEpoch) {
		t.Fatalf("a corerun point before the epoch take = %v, %v; want false, pg.ErrNoEpoch", delivered, err)
	}
	if got := sent.since(before); len(got) != 0 {
		t.Fatalf("the refused apply and point sent %q, want nothing", got)
	}
	if n := count(t, raw, `select count(*) from corerun_tallies`); n != 0 {
		t.Fatalf("the refused apply left %d tally rows, want none", n)
	}
	if _, err := st.PG().TakeEpoch(pg.Track(ctx, pg.ClassBoot)); err != nil {
		t.Fatal(err)
	}
	afterTake := sent.len()
	if _, err := r.Apply(ctx, "s", "add-after-take", tallyEvent{Kind: "add", N: 5}); err != nil {
		t.Fatalf("the same apply after the epoch take: %v", err)
	}
	if delivered, err := r.DeliverPoint(ctx, point); err != nil || !delivered {
		t.Fatalf("the same point after the epoch take = %v, %v; want true, nil", delivered, err)
	}
	if n := total(t, raw, "s"); n != 6 {
		t.Fatalf("the apply and point after the take left a total of %d, want 6", n)
	}
	gated, barriers := 0, 0
	for _, sql := range sent.since(afterTake) {
		if strings.Contains(sql, "pg_advisory_xact_lock_shared(1208002") {
			gated++
		}
		if strings.Contains(sql, "legion_take_exclusive(") || strings.Contains(sql, "legion_take_trees(") {
			barriers++
		}
	}
	if gated != 2 || barriers != 2 {
		t.Fatalf("apply and point took %d epoch locks and %d project barriers, want 2 each: %q", gated, barriers, sent.since(afterTake))
	}
}
