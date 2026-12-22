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

// A corerun apply opens its transaction through the scoped runner (store.TransactScoped), so the
// leader gate refuses it as it refuses every write: on a gated store before the boot's epoch take, the
// apply is refused (pg.ErrNoEpoch) and the server receives no statement of it. After the take the
// same apply commits, so the refusal is the gate's and not the apply's own failure.
//
// Control: let a gated pool write before its take (drop admitWrite's ErrNoEpoch refusal), and the
// apply before the take commits its tally: the test fails.
func TestACorerunApplyBeforeTheEpochTakeIsRefusedBeforeItIsSent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	raw := tallyPool(t)
	sent := &sentText{}
	const project = "LEGION"
	st, err := store.OpenGated(ctx, raw.Config().ConnString(), pg.Gate{Project: project, Deposed: func(*pg.DeposedError) {}}, sent)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	st.Pool().UseProject(project)
	r := corerun.NewComposed[tallyState, tallyEvent, tallyEffect](st.Pool(), tally{}).WithClock(clocktest.New(epoch))
	before := sent.len()
	if _, err := r.Apply(ctx, "s", "add-before-take", tallyEvent{Kind: "add", N: 5}); !errors.Is(err, pg.ErrNoEpoch) {
		t.Fatalf("a corerun apply before the epoch take = %v, want pg.ErrNoEpoch", err)
	}
	if got := sent.since(before); len(got) != 0 {
		t.Fatalf("the refused apply sent %q, want nothing", got)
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
	if n := count(t, raw, `select count(*) from corerun_tallies where total = 5`); n != 1 {
		t.Fatalf("the apply after the take left %d tally rows of total 5, want 1", n)
	}
	gated := 0
	for _, sql := range sent.since(afterTake) {
		if strings.Contains(sql, "pg_advisory_xact_lock_shared(1208002") {
			gated++
		}
	}
	if gated == 0 {
		t.Fatalf("the apply after the take sent no gate lock: %q", sent.since(afterTake))
	}
}
