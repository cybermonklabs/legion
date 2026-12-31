package admit

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

// keyStatements counts the statements a run addresses to one issue, which a key as the first
// argument names. A read of many issues in one statement passes an array instead, and counts none.
type keyStatements struct {
	prefix string
	mu     sync.Mutex
	sent   int
}

func (k *keyStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) != 0 {
		if key, ok := data.Args[0].(string); ok && strings.HasPrefix(key, k.prefix) {
			k.mu.Lock()
			k.sent++
			k.mu.Unlock()
		}
	}
	return ctx
}

func (*keyStatements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (k *keyStatements) count() int {
	k.mu.Lock()
	defer k.mu.Unlock()
	return k.sent
}

func (k *keyStatements) reset() {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.sent = 0
}

func tracedPool(t *testing.T, pool *pgxpool.Pool, tracer pgx.QueryTracer) *pgxpool.Pool {
	t.Helper()
	config := pool.Config()
	config.ConnConfig.Tracer = multitracer.New(config.ConnConfig.Tracer, tracer)
	traced, err := pgxpool.NewWithConfig(context.Background(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(traced.Close)
	return traced
}

func recoverHolding(t *testing.T, pool *pgxpool.Pool, admission *Admission, listed []intake.DispatchIssue, target int64) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Recover(ctx, tx, listed, intake.BarrierAt(heldSource, target), intake.DispatchConsumerPosition{}); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("Recover: %v", err)
	}
	drainRank(t, pool, admission)
}

func applyPosition(t *testing.T, pool *pgxpool.Pool, admission *Admission, position intake.DispatchConsumerPosition) {
	t.Helper()
	if err := store.Transact(pg.InClass(context.Background(), pg.ClassFacts), testpg.ForProject(pool), func(ctx context.Context, tx pgx.Tx) error {
		if err := testpg.TakeExclusive(ctx, tx); err != nil {
			return err
		}
		ctx, settle := intake.OpenSettlers(ctx, admission)
		if _, err := admission.Apply(ctx, tx, position); err != nil {
			return err
		}
		return settle(ctx, tx)
	}); err != nil {
		t.Fatalf("apply the consumer's position: %v", err)
	}
}

// TestTheReleaseOfHeldClosedSummariesAddressesNoIssueOfItsOwn: while the Dispatch consumer is
// behind, a recovery holds every unrecorded closed summary of its listing. The release runs inside
// the transaction that holds the project's event-processing lock, so its reads bound how long every
// other event waits: a read of each held issue and of each applied sequence is two statements a
// key, and a daemon that holds 350,000 closed issues would send 700,000 of them under that lock.
// The release reads them in two statements over the whole set instead, and addresses no statement
// to a single held issue.
//
// The reading is the count of statements whose first argument is one of these keys, so a run that
// held nothing would count none. The control against that is the hold itself, which the test reads
// before the release, and the count the same instrument takes while the holds are made.
func TestTheReleaseOfHeldClosedSummariesAddressesNoIssueOfItsOwn(t *testing.T) {
	t.Parallel()
	const prefix = "LEGION-84"
	const held = 128
	const target = 5
	pool := migratedPool(t)
	counted := &keyStatements{prefix: prefix}
	traced := tracedPool(t, pool, counted)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	listed := make([]intake.DispatchIssue, 0, held)
	for n := range held {
		listed = append(listed, intake.DispatchIssue{Key: fmt.Sprintf("%s%03d", prefix, n), Seq: 3,
			Status: record.DoneStatus, Listed: true})
	}
	recoverHolding(t, traced, admission, listed, target)

	version, _ := admission.HoldBarrier()
	if !admission.HoldsIssue(listed[0].Key) || !admission.HoldsIssue(listed[held-1].Key) {
		t.Fatalf("the recovery holds %d summaries, want the %d it listed: the release would read nothing", version, held)
	}
	if made := counted.count(); made != 0 {
		t.Logf("the holds themselves sent %d statements addressed to one issue", made)
	}
	counted.reset()

	applyPosition(t, traced, admission, intake.DispatchConsumerPosition{CoveredThrough: target, HoldVersion: version, Source: heldSource})

	if admission.HoldsIssue(listed[0].Key) {
		t.Fatalf("%s is still held after the consumer caught up, so the release ran nothing", listed[0].Key)
	}
	if sent := counted.count(); sent != 0 {
		t.Errorf("the release of %d held closed summaries sent %d statements addressed to one issue, want none: "+
			"it reads the whole set in two statements", held, sent)
	}
}
