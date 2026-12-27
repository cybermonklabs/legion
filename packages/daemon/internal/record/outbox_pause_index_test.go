package record

import (
	"context"
	"encoding/json"
	"slices"
	"testing"
)

func TestPauseDueIndexMatchesPauseHolds(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	var predicate string
	if err := st.Pool().QueryRow(ctx, `select pg_get_expr(i.indpred, i.indrelid)
		from pg_index i join pg_class c on c.oid = i.indexrelid
		where c.relname = 'outbox_pause_due'`).Scan(&predicate); err != nil {
		t.Fatal(err)
	}
	kinds := []OutboxKind{"unknown_fixture"}
	for _, lane := range laneKinds {
		kinds = append(kinds, lane...)
	}
	ops := []SuperviseOp{"", "start", "stop", "retire_task"}
	for _, hold := range pauseHolds {
		if !slices.Contains(kinds, hold.kind) {
			kinds = append(kinds, hold.kind)
		}
		if hold.op != "" && !slices.Contains(ops, hold.op) {
			ops = append(ops, hold.op)
		}
	}
	for _, kind := range kinds {
		for _, op := range ops {
			want := false
			for _, hold := range pauseHolds {
				if hold.kind == kind && (hold.op == "" || hold.op == op) {
					want = true
				}
			}
			fields := map[string]string{}
			if op != "" {
				fields["op"] = string(op)
			}
			payload, err := json.Marshal(fields)
			if err != nil {
				t.Fatal(err)
			}
			var got bool
			query := `select coalesce((` + predicate + `), false) from (select $1::text as kind, $2::jsonb as payload) outbox`
			if err := st.Pool().QueryRow(ctx, query, string(kind), string(payload)).Scan(&got); err != nil {
				t.Fatalf("kind %q op %q: %v", kind, op, err)
			}
			if got != want {
				t.Errorf("kind %q op %q: pause index predicate = %t, pauseHolds = %t", kind, op, got, want)
			}
		}
	}
}
