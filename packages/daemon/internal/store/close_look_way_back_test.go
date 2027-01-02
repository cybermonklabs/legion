package store

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const closeLookWayBackSQL = "close_look_way_back.sql"

func TestTheCloseLookWayBackDeletesOnlyItsProjectsRowsThatOnlyLook(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	insert := func(issue string, payload record.OutboxPayload) int64 {
		t.Helper()
		row, err := record.NewOutboxRow(issue, payload, time.Date(2026, 12, 30, 8, 0, 0, 0, time.UTC))
		if err != nil {
			t.Fatalf("build a row for %s: %v", issue, err)
		}
		var id int64
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '') returning id`, string(row.Kind), issue, row.Payload, row.NextAt).Scan(&id); err != nil {
			t.Fatalf("insert a row for %s: %v", issue, err)
		}
		return id
	}
	const reason = "Closed at its architect's request: the fix is on main"
	insert("LEGION-1", record.CloseLook(reason, 2))
	insert("LEGION-2", record.CloseLook(reason, 0))
	stay := []int64{
		insert("OTHER-1", record.CloseLook(reason, 2)),
		insert("LEGIONX-1", record.CloseLook(reason, 2)),
		insert("LEGION-1", record.CloseRequest("in_progress", reason, 2)),
		insert("LEGION-3", record.OrdinaryStatusWrite("in_progress", record.DoneStatus, "")),
		insert("LEGION-1", record.MessagePost{Body: reason}),
	}
	statement := procedureSQL(t, closeLookWayBackSQL, "LEGION")
	for run, want := range []int64{2, 0} {
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the close look way back: %v", run+1, err)
		}
		if tag.RowsAffected() != want {
			t.Errorf("run %d deleted %d rows, want %d", run+1, tag.RowsAffected(), want)
		}
		rows, err := st.Pool().Query(ctx, `select id from outbox order by id`)
		if err != nil {
			t.Fatalf("read the rows left after run %d: %v", run+1, err)
		}
		left, err := pgx.CollectRows(rows, pgx.RowTo[int64])
		if err != nil {
			t.Fatalf("read the rows left after run %d: %v", run+1, err)
		}
		if !slices.Equal(left, stay) {
			t.Errorf("the rows left after run %d = %v, want %v: another project's look, a real close request, a status over done and a comment stay", run+1, left, stay)
		}
	}
}
