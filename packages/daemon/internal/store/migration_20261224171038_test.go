package store

import (
	"strings"
	"testing"
)

const reviewHeadsSHA256Version = 20261224171038

func headCheck(t *testing.T, store *Store, table string) string {
	t.Helper()
	got := rowsAsText(t, store, `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = '`+table+`'::regclass and conname = '`+table+`_head_check'`)
	if len(got) != 1 {
		t.Fatalf("%s holds %d checks named %s_head_check, want 1", table, len(got), table)
	}
	return got[0]
}

func TestAReviewAssignmentAndASubmittedReviewTakeASHA256Head(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	for _, table := range []string{"review_assignments", "submitted_reviews"} {
		if check := headCheck(t, store, table); !strings.Contains(check, "{40}") || !strings.Contains(check, "{64}") {
			t.Errorf("%s_head_check on a migrated store = %s, want the 40-or-64 head", table, check)
		}
	}
}

func TestTheReviewHeadWayBackRestoresThe40DigitChecks(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	wayBack := wayBackOf(t, reviewHeadsSHA256Version, "the release that takes a SHA-256 review head")
	conn := openWayBackConn(t, store)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, wayBack, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
	}
	if got := timesRecorded(t, store, reviewHeadsSHA256Version); got != 0 {
		t.Fatalf("after the way back %d is recorded %d times, want 0", reviewHeadsSHA256Version, got)
	}
	for _, table := range []string{"review_assignments", "submitted_reviews"} {
		if check := headCheck(t, store, table); strings.Contains(check, "{64}") || !strings.Contains(check, "{40}") {
			t.Errorf("%s_head_check after the way back = %s, want the validated 40-digit check", table, check)
		}
	}
}
