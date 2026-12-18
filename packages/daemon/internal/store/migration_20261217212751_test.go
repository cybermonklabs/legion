package store

import (
	"context"
	"strings"
	"testing"
)

// defectHeadSHA256Version is the version of the migration this file tests, which widens the check
// 20261201223437_done_by_checks writes on defects (defects_check) to a head of 40 or 64 digits.
const defectHeadSHA256Version = 20261217212751

// defectsCheck is the definition Postgres holds for defects_check.
func defectsCheck(t *testing.T, store *Store) string {
	t.Helper()
	got := rowsAsText(t, store, `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'defects'::regclass and conname = 'defects_check'`)
	if len(got) != 1 {
		t.Fatalf("defects holds %d checks named defects_check, want 1", len(got))
	}
	return got[0]
}

// A rollback past 20261201223437 runs the way back of every migration above it, 20261217212751's
// included, and then that migration's block B, which drops defects. The roll forward makes defects
// again with 20261201223437's check, a head of 40 digits alone, so it must apply 20261217212751
// again: its way back deletes the row schema_version records for it, and widens nothing back,
// since the release before writes only heads the widened check admits. After the roll forward the
// migration is recorded once and defects takes a defect at a 64-digit head.
//
// The fault it catches is a migration that says it carries no way back: WaysBackAbove skips it, it
// stays recorded through the rollback, the roll forward never applies it again, and defects_check
// is left at 40 digits, so the route takes a SHA-256 head that every insert then refuses.
func TestTheDefectHeadCheckComesBackAfterARollbackPastTheDefectsTable(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	if check := defectsCheck(t, store); !strings.Contains(check, "{64}") {
		t.Fatalf("control: defects_check on a migrated store = %s, want the 40-or-64 head", check)
	}

	conn := openWayBackConn(t, store)
	runTheWaysBack(t, conn, doneByChecksVersion, 0, "ACME")
	if got := timesRecorded(t, store, defectHeadSHA256Version); got != 0 {
		t.Fatalf("after the ways back above 20261201223437, %d is recorded %d times, want 0, so the roll forward applies it again", defectHeadSHA256Version, got)
	}
	_, blockB := doneByChecksWayBack(t)
	if _, err := conn.run(t, blockB, ""); err != nil {
		t.Fatalf("run 20261201223437's block B: %v", err)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward: %v", err)
	}
	if got := timesRecorded(t, store, defectHeadSHA256Version); got != 1 {
		t.Fatalf("after the roll forward %d is recorded %d times, want 1", defectHeadSHA256Version, got)
	}
	if check := defectsCheck(t, store); !strings.Contains(check, "{64}") {
		t.Fatalf("defects_check after the rollback and roll forward = %s, want the 40-or-64 head of 20261217212751", check)
	}
}

// The way back runs with no error a second time before a roll forward, and leaves defects_check
// as this release's: it narrows nothing, so the release before, which updates a defect's row when
// it carries, merges, withdraws or closes it, never meets a check its stored rows fail.
func TestTheDefectHeadWayBackNarrowsNothingAndRunsTwice(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	wayBack := wayBackOf(t, defectHeadSHA256Version, "the release that takes a SHA-256 defect head")
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, wayBack, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
	}
	if got := timesRecorded(t, store, defectHeadSHA256Version); got != 0 {
		t.Fatalf("after the way back %d is recorded %d times, want 0", defectHeadSHA256Version, got)
	}
	if check := defectsCheck(t, store); !strings.Contains(check, "{64}") {
		t.Fatalf("defects_check after the way back = %s, want the 40-or-64 head left in place", check)
	}
}
