package store

import (
	"errors"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const flowEntriesVersion = 20261223192637

type flowEntryShape struct {
	kind          string
	run           bool
	force, resume bool
}

func (e flowEntryShape) String() string {
	return fmt.Sprintf("%s with run %t, force %t and resume %t", e.kind, e.run, e.force, e.resume)
}

func TestTheFlowEntriesTableRefusesFlagsItsKindDoesNotTake(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, flowEntriesVersion)
	var run int64
	if err := st.Pool().QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
		values ('LEGION', 'LEGION-501', now(), 'admission') returning id`).Scan(&run); err != nil {
		t.Fatal(err)
	}
	insert := func(entry flowEntryShape) error {
		var id *int64
		if entry.run {
			id = &run
		}
		_, err := st.Pool().Exec(t.Context(), `insert into admission_flow_entries
			(project, at, kind, issue, run_id, repo, in_flight, delivered, target_hours, flow_limit, holds_on, known, reasons, force, resume)
			values ('LEGION', now(), $1, 'LEGION-501', $2, 'acme/widgets', 0, 1, '24', '1', true, true, '{}', $3, $4)`,
			entry.kind, id, entry.force, entry.resume)
		return err
	}
	for _, entry := range []flowEntryShape{
		{kind: "start", run: true},
		{kind: "start", run: true, resume: true},
		{kind: "start", run: true, force: true},
		{kind: "hold"},
	} {
		if err := insert(entry); err != nil {
			t.Fatalf("%s: got %v, want the entry stored", entry, err)
		}
	}
	for _, entry := range []flowEntryShape{
		{kind: "start", run: true, force: true, resume: true},
		{kind: "hold", force: true},
		{kind: "hold", resume: true},
		{kind: "hold", force: true, resume: true},
	} {
		var refused *pgconn.PgError
		if err := insert(entry); !errors.As(err, &refused) || refused.Code != "23514" {
			t.Errorf("%s: got %v, want a check violation", entry, err)
		}
	}
}
