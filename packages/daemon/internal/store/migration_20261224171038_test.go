package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/store/migrations"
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
	store := emptyStore(t)
	migrateThrough(t, store, reviewHeadsSHA256Version-1)
	tables := []string{"review_assignments", "submitted_reviews"}
	for _, table := range tables {
		if check := headCheck(t, store, table); !strings.Contains(check, "{40}") || strings.Contains(check, "{64}") {
			t.Fatalf("%s_head_check before the widening = %s, want only the 40-digit head", table, check)
		}
	}
	if applied := migrateThrough(t, store, reviewHeadsSHA256Version); applied != 1 {
		t.Fatalf("migrate through the review-head widening applied %d migrations, want this one", applied)
	}
	for _, table := range tables {
		if check := headCheck(t, store, table); !strings.Contains(check, "{40}") || !strings.Contains(check, "{64}") {
			t.Errorf("%s_head_check on a migrated store = %s, want the 40-or-64 head", table, check)
		}
	}
}

// The rollback past 20261224171038 leaves every review row of either width, both widened checks
// and the version row as they stand: the migration carries no way back, so a composed rollback
// leaves the schema of the release before plus this widening, which that release writes and reads
// under (TestTheWayBackOfTheComposedCoreLeavesOnlyRowsTheReleaseBeforeDecodes).
func TestTheReviewHeadMigrationCarriesNoWayBackAndARollbackKeepsEveryReviewOfEitherWidth(t *testing.T) {
	t.Parallel()
	store := emptyStore(t)
	migrateThrough(t, store, reviewHeadsSHA256Version)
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
	checks := make(map[string]string, 2)
	for _, table := range []string{"review_assignments", "submitted_reviews"} {
		check := headCheck(t, store, table)
		if !strings.Contains(check, "{40}") || !strings.Contains(check, "{64}") {
			t.Fatalf("%s_head_check before the rollback = %s, want the widened check", table, check)
		}
		checks[table] = check
	}
	if block, err := migrations.WayBack(reviewHeadsSHA256Version); !errors.Is(err, migrations.ErrNoWayBack) {
		t.Fatalf("the way back of %d = %q, %v; want none: the migration carries no way back", reviewHeadsSHA256Version, block, err)
	}
	through := migrations.ExplicitNonMergingTasks
	above := len(migrationsThrough(t, through)) - len(migrationsThrough(t, reviewHeadsSHA256Version))
	if applied := migrateThrough(t, store, through); applied != above {
		t.Fatalf("migrate through explicit non-merging tasks applied %d migrations, want the %d above the review-head widening", applied, above)
	}
	if got := timesRecorded(t, store, through); got != 1 {
		t.Fatalf("before the rollback %d is recorded %d times, want 1", through, got)
	}
	runTheWaysBack(t, openWayBackConn(t, store), reviewHeadsSHA256Version-1, through, "LEGION")
	if got := timesRecorded(t, store, through); got != 0 {
		t.Fatalf("after the rollback %d is recorded %d times, want 0: its way back ran", through, got)
	}
	if got := timesRecorded(t, store, reviewHeadsSHA256Version); got != 1 {
		t.Fatalf("after the rollback %d is recorded %d times, want 1: a migration with no way back stays recorded", reviewHeadsSHA256Version, got)
	}
	if got := rowsAsText(t, store, reviews); !slices.Equal(got, want) {
		t.Fatalf("the reviews after the rollback = %q, want %q: every assignment and submission of either width kept, each submission with its GitHub review id", got, want)
	}
	for table, want := range checks {
		if check := headCheck(t, store, table); check != want {
			t.Errorf("%s_head_check after the rollback = %s, want %s", table, check, want)
		}
	}
}
