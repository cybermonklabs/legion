package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/corerun/workflowcore"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// INFRA-6532: this file is the one part of the held-release test (held_release_test.go) that
// differs between cybermonklabs/legion#10082 and main. This is #10082's.

// heldReleaseDuePoints runs, as the outbox's core-point lane does (internal/daemon's
// deliverCorePoint), each core_point row of key that is due at engine's clock: the point it
// carries, handed to the workflow core's runner over engine (corerun.Runner.DeliverPoint), and the
// row finished. It lists again until no due row is left, and answers each point the runner applied
// as "<obligation kind> <subject> <point>".
func heldReleaseDuePoints(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) []string {
	t.Helper()
	runner := workflowcore.Runner(countedFixturePool(pool), workflowcore.New(adapterStore(engine), engine)).WithClock(engine)
	var applied []string
	for {
		now := engine.Now()
		ran := false
		for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindCorePoint)) {
			payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindCorePoint, Issue: key, Payload: row.payload})
			if err != nil {
				t.Fatalf("decode the core_point row %d of %s: %v", row.id, key, err)
			}
			carried := payload.(record.CorePoint)
			if time.UnixMilli(carried.Due).After(now) {
				continue
			}
			point, err := workflowcore.PointOf(key, carried)
			if err != nil {
				t.Fatalf("read the point of the core_point row %d of %s: %v", row.id, key, err)
			}
			delivered, err := runner.DeliverPoint(t.Context(), point)
			if err != nil {
				t.Fatalf("deliver the %s point of %s %s: %v", carried.Point, carried.Obligation.Kind, carried.Obligation.Subject, err)
			}
			if _, err := pool.Exec(t.Context(), `delete from outbox where id = $1`, row.id); err != nil {
				t.Fatalf("finish the core_point row %d of %s: %v", row.id, key, err)
			}
			ran = true
			if delivered {
				applied = append(applied, fmt.Sprintf("%s %s %s", carried.Obligation.Kind, carried.Obligation.Subject, carried.Point))
			}
		}
		if !ran {
			return applied
		}
	}
}

// heldReleaseObligations is the kind of each obligation the workflow core holds open for task of
// key, and the point each core_point row of key carries.
func heldReleaseObligations(t *testing.T, pool *pgxpool.Pool, key, task string) string {
	t.Helper()
	var points []string
	for _, row := range issueOutboxOf(t, pool, key, string(record.OutboxKindCorePoint)) {
		payload, err := record.DecodeOutboxPayload(record.OutboxRow{ID: row.id, Kind: record.OutboxKindCorePoint, Issue: key, Payload: row.payload})
		if err != nil {
			t.Fatalf("decode the core_point row %d of %s: %v", row.id, key, err)
		}
		p := payload.(record.CorePoint)
		points = append(points, fmt.Sprintf("%s %s %s due %s", p.Obligation.Kind, p.Obligation.Subject, p.Point, time.UnixMilli(p.Due).UTC().Format(time.RFC3339)))
	}
	return fmt.Sprintf("%v; core points queued: [%s]", obligationsOf(t, pool, key, task), strings.Join(points, "; "))
}
