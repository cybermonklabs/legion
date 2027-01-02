package asof_test

import (
	"context"
	"encoding/json"
	"reflect"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/asof"
)

func TestEveryWorkflowRecordShadowAnswersEveryColumnOfItsTable(t *testing.T) {
	w := newWorld(t)
	cut := mustCut(t, "2026-11-10T00:00:00Z").WithWorkflowRecords()
	for _, table := range []string{"workflow_nodes", "workflow_tuples"} {
		want := catalogColumns(t, w.database.Pool, "public", table)
		if len(want) == 0 {
			t.Fatalf("information_schema holds no column of public.%s", table)
		}
		for _, problem := range compareColumns(want, shadowColumns(t, w, cut, table)) {
			t.Errorf("the %s shadow of a read of workflow records: %s", table, problem)
		}
	}
}

func TestAWorkflowNodeAtACutHoldsTheValuesWrittenByThen(t *testing.T) {
	w := newWorld(t)
	who := w.encode(alice)
	w.exec(`insert into workflow_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values ('step', 'run-1', 'step', 'project', 'live',
			'{"task":"work","generation":2,"result":"passed","ended_at":"2026-11-10T12:00:00Z"}'::jsonb, $1, $2, 0)`,
		when(t, "2026-11-10T09:00:00Z"), who)
	for _, tuple := range []struct{ kind, toKind, to, at string }{
		{"part_of", "issue", "ASOF-1", "2026-11-10T09:00:00Z"},
		{"task", "value", "work", "2026-11-10T09:00:00Z"},
		{"generation", "value", "1", "2026-11-10T09:00:00Z"},
		{"generation", "value", "2", "2026-11-10T12:00:00Z"},
		{"result", "value", "passed", "2026-11-10T12:00:00Z"},
		{"ended_at", "value", "2026-11-10T12:00:00Z", "2026-11-10T12:00:00Z"},
	} {
		w.exec(`insert into workflow_tuples (from_kind, from_id, kind, to_kind, to_id, at, who, source_event)
			values ('step', 'run-1', $1, $2, $3, $4, $5, 0)`, tuple.kind, tuple.toKind, tuple.to, when(t, tuple.at), who)
	}
	for _, read := range []struct {
		at         string
		attributes map[string]any
		tuples     int64
	}{
		{"2026-11-10T08:00:00Z", nil, 0},
		{"2026-11-10T11:00:00Z", map[string]any{"task": "work", "generation": 1.0}, 3},
		{"2026-11-10T12:00:00Z", map[string]any{"task": "work", "generation": 2.0, "result": "passed", "ended_at": "2026-11-10T12:00:00Z"}, 6},
	} {
		ctx := asof.WithCut(context.Background(), mustCut(t, read.at).WithWorkflowRecords())
		rows, err := w.database.Pool.Query(ctx, `select attributes::text as attributes from workflow_nodes where id = 'run-1'`)
		var got map[string]any
		for _, row := range scanAll(t, rows, err) {
			if err := json.Unmarshal([]byte(row["attributes"].(string)), &got); err != nil {
				t.Fatalf("decode the attributes at %s: %v", read.at, err)
			}
		}
		if !reflect.DeepEqual(got, read.attributes) {
			t.Errorf("the run at %s holds %v, want %v", read.at, got, read.attributes)
		}
		var tuples int64
		if err := w.database.Pool.QueryRow(ctx, `select count(*) from workflow_tuples where from_id = 'run-1'`).Scan(&tuples); err != nil {
			t.Fatalf("count the tuples at %s: %v", read.at, err)
		}
		if tuples != read.tuples {
			t.Errorf("the run at %s has %d tuples, want %d", read.at, tuples, read.tuples)
		}
	}
}
