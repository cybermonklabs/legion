package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/corerun/workflowcore"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func heldReleaseDuePoints(t *testing.T, pool *pgxpool.Pool, engine *Engine, key string) []string {
	t.Helper()
	runner := workflowcore.Runner(corePool(pool), workflowcore.New(adapterStore(engine), engine)).WithClock(engine)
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
