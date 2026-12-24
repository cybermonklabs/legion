package record

import (
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

func TestUnfinishedLanesPassOverAKindNoLaneHolds(t *testing.T) {
	t.Parallel()
	st := migratedStore(t)
	const later = OutboxKind("a_later_releases_kind")
	if lane := LaneOf(later); lane != "" {
		t.Fatalf("LaneOf(%s) = %q, want no lane: the test needs a kind this binary does not know", later, lane)
	}
	lifecycle := LaneOf(OutboxKindSupervise)
	if lifecycle == "" {
		t.Fatalf("LaneOf(supervise) names no lane, so the known row below would prove nothing")
	}
	inTx(t, st, func(tx pgx.Tx) {
		for _, row := range []struct {
			issue string
			kind  OutboxKind
		}{{"LEGION-1", later}, {"LEGION-1", OutboxKindSupervise}, {"LEGION-2", later}} {
			if _, err := tx.Exec(t.Context(), `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
				values ($1, $2, '{"written": "by another release"}', 0, now(), '')`, string(row.kind), row.issue); err != nil {
				t.Fatalf("queue a %s row of %s: %v", row.kind, row.issue, err)
			}
		}
		lanes, err := NewStore().UnfinishedLanes(t.Context(), tx, "LEGION")
		if err != nil {
			t.Fatalf("UnfinishedLanes: %v", err)
		}
		if want := []LaneKey{{Issue: "LEGION-1", Lane: lifecycle}}; !reflect.DeepEqual(lanes, want) {
			t.Fatalf("UnfinishedLanes = %+v, want %+v: a kind no lane holds starts no lane, and holds back no other", lanes, want)
		}
	})
}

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
