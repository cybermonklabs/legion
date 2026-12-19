package record

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestQueuedSeedStepsSelectsBothKindsInItsProject(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []struct {
			issue   string
			kind    OutboxKind
			payload string
		}{
			{"LEGION-1", OutboxKindGateSeed, `{}`},
			{"LEGION-1", OutboxKindGateSeed, `{}`},
			{"LEGION-2", OutboxKindPendingBasisSeed, `{"step":"criteria"}`},
			{"OTHER-1", OutboxKindGateSeed, `{"step":"criteria"}`},
			{"LEGION-3", OutboxKindNotice, `{}`},
		} {
			if _, err := tx.Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ($1, $2, $3::jsonb, 0, now(), '')`, string(row.kind), row.issue, row.payload); err != nil {
				t.Fatal(err)
			}
		}
		got, err := NewStore().QueuedSeedSteps(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatal(err)
		}
		want := map[SeedStep]struct{}{
			{Issue: "LEGION-1", Kind: OutboxKindGateSeed, Step: DesignStepSpec}:             {},
			{Issue: "LEGION-2", Kind: OutboxKindPendingBasisSeed, Step: DesignStepCriteria}: {},
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("QueuedSeedSteps = %v, want %v", got, want)
		}
	})
}
