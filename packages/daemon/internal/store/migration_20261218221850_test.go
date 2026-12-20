package store

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/commitid"
)

// commitIDFormatsVersion is the version of the migration this file tests, which replaces the head
// checks 20261201223437_done_by_checks writes on defects, 20261213104702_review_assignments on
// review_assignments and 20261217084901_submitted_reviews on submitted_reviews.
const commitIDFormatsVersion = 20261218221850

// commitIDFormatsRelease names the release whose way back the migration's header carries, as a
// failure to read that block names it.
const commitIDFormatsRelease = "the release whose head checks take a commit id of either format"

// commitIDFormatsSeed is an issue a defect, a review assignment and a submitted review can name.
const commitIDFormatsSeed = `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('ACME-1', 'ACME-1', 'ACME', 'the root', 'verifying', 1, 'testing', 'A', 1)`

// commitIDFormatsDefect is the insert of a reported defect of ACME-1 at head.
func commitIDFormatsDefect(head string) string {
	return `insert into defects (issue, generation, kind, text, role, head, reported_at)
		values ('ACME-1', 1, 'defect', 'the export drops its header', 'implementer', '` + head + `', now())`
}

// commitIDFormatsAssignment is the insert of ACME-1's review assignment at head, replacing the one
// that stands.
func commitIDFormatsAssignment(head string) string {
	return `insert into review_assignments (issue, generation, tree_generation, own_pull_request, repo, number, head, assigned_by, assigned_at)
		values ('ACME-1', 1, 1, 0, 'acme/widgets', 42, '` + head + `', 'acme-acme-1-architect', now())
		on conflict (issue) do update set head = excluded.head`
}

// commitIDFormatsSubmission is the insert of a review of ACME-1's pull request submitted at head,
// its request the digest request names.
func commitIDFormatsSubmission(request, head string) string {
	return `insert into submitted_reviews (request, issue, repo, number, head, event, claim, session, entry, recorded_at)
		values ('` + request + `', 'ACME-1', 'acme/widgets', 42, '` + head + `', 'approve', 'acme-acme-1-reviewer', 'ses-reviewer', 1, now())`
}

// 20261218221850 lets a reported defect, a review assignment and a submitted review name a head
// of a SHA-256 repository, 64 lower-case hex digits, beside a SHA-1 repository's 40. On a store
// migrated to just below it, each 64-digit head is refused by its table's check (defects_check,
// review_assignments_head_check, submitted_reviews_head_check; SQLSTATE 23514) and each 40-digit
// head taken; once the migration applies, each table takes both.
func TestMigration20261218221850TakesASHA256Head(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, commitIDFormatsVersion-1)
	execAll(t, store, commitIDFormatsSeed)
	exec := func(sql string) error { _, err := store.Pool().Exec(ctx, sql); return err }
	sha1, sha256 := strings.Repeat("a", 40), strings.Repeat("0123456789abcdef", 4)

	if err := exec(commitIDFormatsDefect(sha256)); !refusedBy(err, "23514", "defects_check") {
		t.Fatalf("a defect at a SHA-256 head before the migration = %v, want defects_check to refuse it (23514)", err)
	}
	if err := exec(commitIDFormatsAssignment(sha256)); !refusedBy(err, "23514", "review_assignments_head_check") {
		t.Fatalf("an assignment at a SHA-256 head before the migration = %v, want review_assignments_head_check to refuse it (23514)", err)
	}
	if err := exec(commitIDFormatsSubmission(strings.Repeat("1", 64), sha256)); !refusedBy(err, "23514", "submitted_reviews_head_check") {
		t.Fatalf("a review submitted at a SHA-256 head before the migration = %v, want submitted_reviews_head_check to refuse it (23514)", err)
	}
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	for _, head := range []string{sha1, sha256} {
		if err := exec(commitIDFormatsDefect(head)); err != nil {
			t.Fatalf("a defect at a head of %d digits after the migration = %v, want it taken", len(head), err)
		}
		if err := exec(commitIDFormatsAssignment(head)); err != nil {
			t.Fatalf("an assignment at a head of %d digits after the migration = %v, want it taken", len(head), err)
		}
		if err := exec(commitIDFormatsSubmission(strings.Repeat(head[:1], 64), head)); err != nil {
			t.Fatalf("a review submitted at a head of %d digits after the migration = %v, want it taken", len(head), err)
		}
	}
	if got, want := rowsAsText(t, store, `select head from defects order by length(head)`), []string{sha1, sha256}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the defects' heads = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, store, `select head from review_assignments`), []string{sha256}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the assignment's head = %q, want %q", got, want)
	}
	if got, want := rowsAsText(t, store, `select head from submitted_reviews order by length(head)`), []string{sha1, sha256}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the submitted reviews' heads = %q, want %q", got, want)
	}
}

// Each check 20261218221850 writes spells commitid.Pattern out, and each must take exactly the
// heads commitid.Valid takes. Each check, as the store holds it (pg_get_constraintdef), is copied
// onto a temporary table of the columns it reads, and a row of each probe head is inserted there:
// lower-case hex of every length from 0 to headProbeDigits, and for each of the two empty trees,
// written out here, that id in upper case, with a `g` or a `-` in place of its last digit and
// with a trailing newline. No probe is read from commitid's table, so a length the table drops or
// gains is probed all the same. A row is taken exactly where commitid.Valid takes its head, so a
// check that drifts from the Go value, in either direction, fails.
func TestMigration20261218221850HoldsEachHeadCheckToCommitIDPattern(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	const headProbeDigits = 130
	var heads []string
	for n := 0; n <= headProbeDigits; n++ {
		heads = append(heads, strings.Repeat("a", n))
	}
	for _, id := range []string{
		"4b825dc642cb6eb9a060e54bf8d69288fbee4904",
		"6ef19b41225c5369f1c104d45d8d85efa9b057b53b14b4b9b939dd74decc5321",
	} {
		last := len(id) - 1
		heads = append(heads, id, strings.ToUpper(id), id[:last]+"g", id[:last]+"-", id+"\n")
	}
	// A temporary table is its session's alone, so every statement runs on one connection.
	conn := openWayBackConn(t, store).conn
	for _, tc := range []struct {
		table, check, columns, insert string
	}{
		{table: "defects", check: "defects_check", columns: "kind text, head text", insert: "insert into copied (kind, head) values ('defect', $1)"},
		{table: "review_assignments", check: "review_assignments_head_check", columns: "head text", insert: "insert into copied (head) values ($1)"},
		{table: "submitted_reviews", check: "submitted_reviews_head_check", columns: "head text", insert: "insert into copied (head) values ($1)"},
	} {
		t.Run(tc.check, func(t *testing.T) {
			var definition string
			if err := conn.QueryRow(ctx, `select pg_get_constraintdef(oid) from pg_constraint
				where conrelid = $1::regclass and conname = $2`, tc.table, tc.check).Scan(&definition); err != nil {
				t.Fatalf("read %s of %s: %v", tc.check, tc.table, err)
			}
			if _, err := conn.Exec(ctx, "create temporary table copied ("+tc.columns+", constraint copied_check "+definition+")"); err != nil {
				t.Fatalf("copy %s (%s) onto a temporary table: %v", tc.check, definition, err)
			}
			defer func() {
				if _, err := conn.Exec(ctx, "drop table copied"); err != nil {
					t.Fatalf("drop the temporary table: %v", err)
				}
			}()
			for _, head := range heads {
				_, err := conn.Exec(ctx, tc.insert, head)
				if taken, valid := err == nil, commitid.Valid(head); taken != valid || !taken && !refusedBy(err, "23514", "copied_check") {
					t.Errorf("%s (%s) on the head %q: %v; want it taken exactly where commitid.Valid takes it (%t)", tc.check, definition, head, err, valid)
				}
			}
		})
	}
}

// The way back of 20261218221850, the last paragraph of its header (migrations.WayBack), deletes
// its version row alone and leaves the wider checks standing: the release before reads and writes
// 40-digit heads, which they take, and a row of a 64-digit head written before the rollback stays.
// Run twice, as a second rollback before any roll forward runs it, it runs with no error. The roll
// forward then applies the migration again over that row, and the store holds the schema it held
// before the way back.
//
// The faults it catches are a header whose way back is not its last paragraph, which runs the
// header's prose as SQL; a way back that writes the narrow checks again, which fails on the 64-digit
// row; and a migration that adds a check without dropping the one standing, which the roll forward
// refuses for a constraint that already exists.
func TestMigration20261218221850WayBackLeavesTheWideChecksAndRollsForward(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	execAll(t, store, commitIDFormatsSeed, commitIDFormatsDefect(strings.Repeat("b", 64)), commitIDFormatsAssignment(strings.Repeat("c", 64)))
	shape := schemaShape(t, store)
	for pass := 1; pass <= 2; pass++ {
		execAll(t, store, wayBackOf(t, commitIDFormatsVersion, commitIDFormatsRelease))
		if got := timesRecorded(t, store, commitIDFormatsVersion); got != 0 {
			t.Fatalf("the version rows of the migration after way back run %d = %d, want none", pass, got)
		}
	}
	extra, missing := shapeDiff(schemaShape(t, store), shape)
	if len(extra) != 0 || !reflect.DeepEqual(missing, []string{"version 20261218221850"}) {
		t.Fatalf("the schema after the way back holds %q besides and lacks %q; want it to lack this migration's version alone", extra, missing)
	}
	if applied, err := store.Migrate(ctx); err != nil || applied != 1 {
		t.Fatalf("the roll forward applied %d migrations, %v; want this one again, over the 64-digit rows", applied, err)
	}
	if got := schemaShape(t, store); !reflect.DeepEqual(got, shape) {
		extra, missing := shapeDiff(got, shape)
		t.Fatalf("the schema after the roll forward differs: extra %q; missing %q", extra, missing)
	}
}
