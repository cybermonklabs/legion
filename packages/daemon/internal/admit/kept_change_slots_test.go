package admit

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

var ksBlockers = []string{"LEGION-750", "LEGION-751"}

func ksTick(t *testing.T, pool *pgxpool.Pool, admission *Admission, id string) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "controller", id, intake.ControllerTick{},
		Handlers(record.NewStore(), testProject, admission.engine, admission)...); err != nil {
		t.Fatalf("ApplyFact %s: %v", id, err)
	}
}

func ksOutboxMark(t *testing.T, pool *pgxpool.Pool) int64 {
	t.Helper()
	var mark int64
	if err := pool.QueryRow(context.Background(), `select coalesce(max(id), 0) from outbox`).Scan(&mark); err != nil {
		t.Fatalf("read the newest outbox row: %v", err)
	}
	return mark
}

type ksStart struct {
	issue string
	start record.SuperviseRequest
}

func ksDescribe(starts []ksStart) []string {
	described := make([]string, 0, len(starts))
	for _, s := range starts {
		described = append(described, fmt.Sprintf("%s %s phase %q needsSlot %t", s.issue, s.start.Role, s.start.Phase, s.start.NeedsSlot))
	}
	return described
}
