package record

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// The two counters this release adds to phases, a table the release before also writes,
// states_serial and return_to, are nullable with a default of 0. A migration that a rolling
// release runs adds only tables, nullable columns and non-unique indexes, so the release before
// still runs on the migrated database during a roll or a rollback. A step that holds no value
// reads as 0, the value its default gives, while a serial that holds no value reads as none, never
// as 0: a test record's serial of 0 is a serial, and the testing move decides on no row whose
// serial is none. Each column still refuses a negative number.
func TestTheCountersAddedToSharedTablesAreNullableAndReadNoSerialAsNone(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-286")
	inTx(t, st, func(tx pgx.Tx) {
		must(t, writeIssue(ctx, tx, records, issue))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: "legion-286-tester", StatesSerial: new(int64(5)), ReturnTo: 2}))
	})
	for _, column := range []string{"states_serial", "return_to"} {
		var nullable, fallback string
		must(t, st.Pool().QueryRow(ctx, `select is_nullable::text, coalesce(column_default, '')::text from information_schema.columns
			where table_schema = current_schema() and table_name = 'phases' and column_name = $1`, column).Scan(&nullable, &fallback))
		if nullable != "YES" || fallback != "0" {
			t.Fatalf("phases.%s: is_nullable %q, default %q; want YES and 0", column, nullable, fallback)
		}
	}
	inTx(t, st, func(tx pgx.Tx) {
		phases, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		if len(phases) != 1 || phases[0].StatesSerial == nil || *phases[0].StatesSerial != 5 || phases[0].ReturnTo != 2 {
			t.Fatalf("the phases as written = %#v, want the tester's row at serial 5 and step 2", phases)
		}
	})
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: issue.Key, Role: claim.RoleTester, Claim: "legion-286-tester", StatesSerial: new(int64(0))}))
		phases, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		if len(phases) != 1 || phases[0].StatesSerial == nil || *phases[0].StatesSerial != 0 {
			t.Fatalf("the phases written at serial 0 = %#v, want the tester's row holding serial 0", phases)
		}
	})
	if _, err := st.Pool().Exec(ctx, `update phases set states_serial = null, return_to = null where issue = $1`, issue.Key); err != nil {
		t.Fatalf("clear the tester's serial and step: %v", err)
	}
	inTx(t, st, func(tx pgx.Tx) {
		phases, err := records.Phases(ctx, tx, issue.Key)
		must(t, err)
		if len(phases) != 1 || phases[0].StatesSerial != nil || phases[0].ReturnTo != 0 {
			t.Fatalf("the phases with no serial and no step = %#v, want the tester's row at no serial and step 0", phases)
		}
	})
	if _, err := st.Pool().Exec(ctx, `update phases set states_serial = -1 where issue = $1`, issue.Key); err == nil {
		t.Fatal("phases.states_serial took -1, want its check to refuse it")
	}
	if _, err := st.Pool().Exec(ctx, `update phases set return_to = -1 where issue = $1`, issue.Key); err == nil {
		t.Fatal("phases.return_to took -1, want its check to refuse it")
	}
}
