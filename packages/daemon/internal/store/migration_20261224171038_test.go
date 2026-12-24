package store

import (
	"slices"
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

func TestTheReviewHeadWayBackKeepsEverySubmittedReviewOfEitherWidth(t *testing.T) {
	t.Parallel()
	store := migratedStore(t)
	sha1, sha256 := strings.Repeat("a1", 20), strings.Repeat("b2", 32)
	execAll(t, store,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
			('LEGION-208', 'LEGION-208', 'LEGION', 'sha1', 'implementing', 1, 'in_progress', 'A', 1),
			('LEGION-209', 'LEGION-209', 'LEGION', 'sha256', 'implementing', 1, 'in_progress', 'B', 1)`,
		`insert into review_assignments (issue, generation, tree_generation, own_pull_request, repo, number, head, assigned_by, assigned_at) values
			('LEGION-208', 1, 0, 7, 'acme/widgets', 8, '`+sha1+`', 'architect', now()),
			('LEGION-209', 1, 0, 9, 'acme/proofs', 10, '`+sha256+`', 'architect', now())`,
		`insert into submitted_reviews (request, issue, repo, number, head, event, claim, session, entry, review_id, submitted_at, recorded_at) values
			('`+strings.Repeat("1", 64)+`', 'LEGION-208', 'acme/widgets', 8, '`+sha1+`', 'approve', 'legion-LEGION-208-reviewer', 'ses_1', 1, 101, now(), now()),
			('`+strings.Repeat("2", 64)+`', 'LEGION-209', 'acme/proofs', 10, '`+sha256+`', 'approve', 'legion-LEGION-209-reviewer', 'ses_2', 1, 102, now(), now())`)
	const reviews = `select 'assignment ' || issue || ' ' || head from review_assignments
		union all select 'submission ' || issue || ' ' || head || ' ' || review_id::text from submitted_reviews order by 1`
	want := []string{
		"assignment LEGION-208 " + sha1, "assignment LEGION-209 " + sha256,
		"submission LEGION-208 " + sha1 + " 101", "submission LEGION-209 " + sha256 + " 102",
	}
	if got := rowsAsText(t, store, reviews); !slices.Equal(got, want) {
		t.Fatalf("control: the seeded reviews = %q, want %q", got, want)
	}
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
	kept := []string{
		"assignment LEGION-208 " + sha1,
		"submission LEGION-208 " + sha1 + " 101", "submission LEGION-209 " + sha256 + " 102",
	}
	if got := rowsAsText(t, store, reviews); !slices.Equal(got, kept) {
		t.Fatalf("the reviews after the way back = %q, want %q: every submission of either width kept with its GitHub review id, "+
			"and the 64-digit assignment the release before cannot launch gone", got, kept)
	}
	for _, table := range []string{"review_assignments", "submitted_reviews"} {
		if check := headCheck(t, store, table); !strings.Contains(check, "{40}") || !strings.Contains(check, "{64}") {
			t.Errorf("%s_head_check after the way back = %s, want the widened check the release before writes under", table, check)
		}
	}
	applyVersion(t, store, reviewHeadsSHA256Version)
	if got := timesRecorded(t, store, reviewHeadsSHA256Version); got != 1 {
		t.Fatalf("after the roll forward %d is recorded %d times, want 1", reviewHeadsSHA256Version, got)
	}
	if got := rowsAsText(t, store, reviews); !slices.Equal(got, kept) {
		t.Fatalf("the reviews after the roll forward = %q, want %q", got, kept)
	}
}
