package store

import (
	"context"
	"testing"
	"time"
)

// stateSnapshotPartsVersion is the version of 20261211234937_state_snapshot_parts.up.sql.
const stateSnapshotPartsVersion = 20261211234937

// stateSnapshotSpent is what project's counted parts take that were counted after
// forgetAtOrBefore: the count ReserveStateSnapshotParts would find, read alone.
func stateSnapshotSpent(t *testing.T, st *Store, project string, forgetAtOrBefore time.Time) int64 {
	t.Helper()
	var spent int64
	if err := st.Pool().QueryRow(context.Background(), `select coalesce(sum(bytes), 0)::bigint from state_snapshot_parts where project = $1 and published_at > $2`,
		project, forgetAtOrBefore).Scan(&spent); err != nil {
		t.Fatalf("read the stream budget spent by the snapshots of %s: %v", project, err)
	}
	return spent
}

// The migration adds the snapshot parts' table to a database at the version before it, and a
// count the daemon makes there is read back.
func TestTheStateSnapshotPartsMigrationAddsItsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, stateSnapshotPartsVersion-1)
	if tableExists(t, st, "public.state_snapshot_parts") {
		t.Fatalf("state_snapshot_parts already exists before migration %d applies", stateSnapshotPartsVersion)
	}
	migrateThrough(t, st, stateSnapshotPartsVersion)
	if !tableExists(t, st, "public.state_snapshot_parts") {
		t.Fatalf("migration %d left no state_snapshot_parts", stateSnapshotPartsVersion)
	}
	at := time.Date(2026, 12, 11, 21, 4, 12, 0, time.UTC)
	reservation, err := st.ReserveStateSnapshotParts(ctx, StateSnapshotParts{Project: "LEGION", Request: "5b0e8c1d-2f3a-4b6c-8d9e-0a1b2c3d4e5f",
		Stored: []int64{900}, At: at, ForgetAtOrBefore: at.Add(-time.Hour), Budget: 1000})
	if err != nil || !reservation.Reserved || reservation.Spent != 0 {
		t.Fatalf("the first count on the migrated database = %+v, %v; want it counted over nothing", reservation, err)
	}
	if spent := stateSnapshotSpent(t, st, "LEGION", at.Add(-time.Hour)); spent != 900 {
		t.Fatalf("the spent budget read back = %d; want 900", spent)
	}
}

// A count takes an answer's parts only where they fit the budget beside the project's parts
// counted after the forget moment, which it deletes: a second answer that would pass the budget
// counts nothing; another project's parts are counted apart; and a part counted at or before the
// forget moment leaves the count. A stopped answer's parts after the last one it may have
// published are taken off again.
func TestAStateSnapshotCountTakesOnlyWhatFitsItsBudget(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 11, 21, 4, 12, 0, time.UTC)
	reserve := func(project, request string, stored []int64, at, forget time.Time) StateSnapshotReservation {
		t.Helper()
		reservation, err := st.ReserveStateSnapshotParts(ctx, StateSnapshotParts{Project: project, Request: request, Stored: stored, At: at, ForgetAtOrBefore: forget, Budget: 1000})
		if err != nil {
			t.Fatalf("count request %s of %s: %v", request, project, err)
		}
		return reservation
	}
	const first, second, third = "00000000-0000-4000-8000-000000000001", "00000000-0000-4000-8000-000000000002", "00000000-0000-4000-8000-000000000003"
	if got := reserve("LEGION", first, []int64{300, 300}, at, at.Add(-time.Hour)); !got.Reserved || got.Spent != 0 {
		t.Fatalf("the first answer's count = %+v, want it counted over nothing", got)
	}
	if got := reserve("LEGION", second, []int64{300, 200}, at.Add(time.Minute), at.Add(-time.Hour)); got.Reserved || got.Spent != 600 {
		t.Fatalf("the second answer's count = %+v, want it refused beside the first's 600", got)
	}
	if got := reserve("OTHER", second, []int64{900}, at, at.Add(-time.Hour)); !got.Reserved || got.Spent != 0 {
		t.Fatalf("another project's count = %+v, want it counted apart from LEGION's", got)
	}
	if err := st.ForgetStateSnapshotParts(ctx, "LEGION", first, 1); err != nil {
		t.Fatalf("take the first answer's part 2 off: %v", err)
	}
	if spent := stateSnapshotSpent(t, st, "LEGION", at.Add(-time.Hour)); spent != 300 {
		t.Fatalf("LEGION's spent budget after its part 2 was taken off = %d; want 300", spent)
	}
	if got := reserve("LEGION", third, []int64{1000}, at.Add(2*time.Hour), at); !got.Reserved || got.Spent != 0 {
		t.Fatalf("a count past the first answer's forget moment = %+v, want it counted over nothing", got)
	}
	if spent := stateSnapshotSpent(t, st, "OTHER", at.Add(-time.Hour)); spent != 900 {
		t.Fatalf("OTHER's spent budget = %d; want its 900, which LEGION's forget leaves", spent)
	}
}
