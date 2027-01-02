package store

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func TestTheStalledMergeWayBackLeavesOnlyTheTargetTickUnmarked(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	insert := func(project string, marked bool) record.OutboxRow {
		t.Helper()
		row, err := record.NewOutboxRow(project, record.ControllerNotice{Kind: record.TickNotice, OpenCapabilities: []string{"secrets"}}, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if marked {
			var fields map[string]any
			if err := json.Unmarshal(row.Payload, &fields); err != nil {
				t.Fatal(err)
			}
			fields["stalledMerges"] = []map[string]any{{"issue": project + "-10", "task": "default", "repo": "acme/widgets", "number": 41}}
			if row.Payload, err = json.Marshal(fields); err != nil {
				t.Fatal(err)
			}
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 2, $4, 'retry') returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt).Scan(&row.ID); err != nil {
			t.Fatal(err)
		}
		return row
	}
	read := func(row record.OutboxRow) record.OutboxRow {
		t.Helper()
		if err := st.Pool().QueryRow(ctx, `select payload, attempts, last_error from outbox where id = $1`, row.ID).
			Scan(&row.Payload, &row.Attempts, &row.LastError); err != nil {
			t.Fatal(err)
		}
		return row
	}
	marked := read(insert("LEGION", true))
	unmarked := read(insert("LEGION", false))
	other := read(insert("LEGIONX", true))
	decodeBefore := func(row record.OutboxRow) error {
		return decodeWithout(row.Payload, record.ControllerNotice{}, nil)
	}
	if err := decodeBefore(marked); err == nil || !strings.Contains(err.Error(), `unknown field "stalledMerges"`) {
		t.Fatalf("the marked tick no longer exercises the old decoder: %v", err)
	}
	if err := decodeBefore(unmarked); err != nil {
		t.Fatalf("the old decoder cannot read an unmarked tick: %v", err)
	}
	statement := procedureSQL(t, "stalled_merge_way_back.sql", "LEGION")
	for _, wantRows := range []int64{1, 0} {
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil || tag.RowsAffected() != wantRows {
			t.Fatalf("way back changed %d rows, want %d: %v", tag.RowsAffected(), wantRows, err)
		}
		for i, before := range []record.OutboxRow{marked, unmarked, other} {
			after := read(before)
			want := before.Payload
			if i == 0 {
				want = unmarked.Payload
				if err := decodeBefore(after); err != nil {
					t.Fatalf("the old decoder still refuses the target tick: %v", err)
				}
			}
			if !bytes.Equal(after.Payload, want) || after.Attempts != before.Attempts || after.LastError != before.LastError {
				t.Errorf("way back changed the wrong fields of tick %d: got %+v, want payload %s and the original retry state", before.ID, after, want)
			}
		}
	}
}
