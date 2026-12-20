package store

import (
	"reflect"
	"strings"
	"testing"
)

// failureKeyHead is the head of the defects these tests record, and failureKey the failure key of
// task a's work on main at it.
const (
	failureKeyHead = "1111111111111111111111111111111111111111"
	failureKey     = "LEGION-208:7:a:o/r#44:" + failureKeyHead
)

// 20261220120907 adds defects.failure_key, the key of the failure of a task's work on main a defect
// was recorded from (record.Defect.FailureKey): one defect per failed task on main and its head
// there, so a later fail of the same work links to that defect and writes none. A row of the
// release before holds no key (NULL), and the unique index of a key on its issue leaves such rows
// out. Its way back drops the column and the index, and leaves the store the release before
// migrated; the roll forward adds both again.
func TestDefectFailureKeyMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261220120907
	before := emptyStore(t)
	migrateThrough(t, before, version-1)
	if got := columnShape(t, before, "defects", "failure_key"); got != "" {
		t.Fatalf("before the migration defects holds failure_key: %s", got)
	}
	beforeShape := schemaShape(t, before)

	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st, doneByChecksIssue("LEGION-208", "LEGION-208", "testing", "in_progress", 7, 7),
		doneByChecksIssue("LEGION-209", "LEGION-209", "testing", "in_progress", 7, 7),
		releaseBeforeDefect("LEGION-208", "a failure the release before recorded"))
	migrateThrough(t, st, version)
	if got := rowsAsText(t, st, `select coalesce(failure_key, 'null') from defects where issue = 'LEGION-208'`); !reflect.DeepEqual(got, []string{"null"}) {
		t.Fatalf("the defect of the release before reads the key %q after the migration, want null", got)
	}
	// Rows with no key are left out of the index: a second one on the issue is taken, and so is one
	// key on two issues.
	execAll(t, st, releaseBeforeDefect("LEGION-208", "another failure the release before recorded"),
		keyedDefect("LEGION-208", "the failure of a on main", "tester"),
		keyedDefect("LEGION-209", "the same key on another issue", "tester"))
	if _, err := st.Pool().Exec(t.Context(), keyedDefect("LEGION-208", "a second row of one key", "reviewer")); err == nil ||
		!strings.Contains(err.Error(), "23505") {
		t.Fatalf("a second defect of one key on one issue = %v, want the unique refusal 23505", err)
	}
	afterShape := schemaShape(t, st)
	for range 2 {
		execAll(t, st, wayBackOf(t, version, "the failure key of a defect"))
	}
	if got := schemaShape(t, st); !reflect.DeepEqual(got, beforeShape) {
		extra, missing := shapeDiff(got, beforeShape)
		t.Fatalf("the way back left a schema other than the release before's: extra %q; missing %q", extra, missing)
	}
	if got := rowsAsText(t, st, `select count(*)::text from defects`); !reflect.DeepEqual(got, []string{"4"}) {
		t.Fatalf("the way back left %q defects, want all four", got)
	}
	migrateThrough(t, st, version)
	if got := schemaShape(t, st); !reflect.DeepEqual(got, afterShape) {
		extra, missing := shapeDiff(got, afterShape)
		t.Fatalf("the roll forward changed the new schema: extra %q; missing %q", extra, missing)
	}
}

// A daemon of the release before 20261220120907 names no failure_key: it records a defect with its
// insert and reads the issue's open defects with its columns, both of which stand with the column
// present, its row taking no key.
func TestTheReleaseBeforeReadsAndWritesDefectsBesideTheFailureKey(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261220120907)
	execAll(t, st, doneByChecksIssue("LEGION-208", "LEGION-208", "testing", "in_progress", 7, 7),
		keyedDefect("LEGION-208", "a keyed failure", "tester"),
		releaseBeforeDefect("LEGION-208", "a failure the release before recorded"))
	got := rowsAsText(t, st, `select `+releaseBeforeDefectColumns+` from defects where issue = 'LEGION-208' and withdrawn_at is null
		and merged_at is null order by id`)
	if len(got) != 2 || !strings.Contains(got[0], "a keyed failure") || !strings.Contains(got[1], "a failure the release before recorded") {
		t.Fatalf("the release before read the defects %q, want both, in order", got)
	}
	if got := rowsAsText(t, st, `select coalesce(failure_key, 'null') from defects where issue = 'LEGION-208' order by id`); !reflect.DeepEqual(got,
		[]string{failureKey, "null"}) {
		t.Fatalf("the keys = %q, want the keyed row's and none for the release before's", got)
	}
}

// keyedDefect records a defect of issue by role under failureKey, as this release records one.
func keyedDefect(issue, text, role string) string {
	return `insert into defects (issue, generation, kind, text, role, head, reported_at, failure_key)
		values ('` + issue + `', 7, 'defect', '` + text + `', '` + role + `', '` + failureKeyHead + `', now(), '` + failureKey + `')`
}

// releaseBeforeDefect is the release before's insert of a defect (record.Postgres.PutDefect before
// 20261220120907), naming no failure_key.
func releaseBeforeDefect(issue, text string) string {
	return `insert into defects (issue, generation, kind, text, role, head, check_block, result_id, person, reported_at, carried_by,
		carried_task) values ('` + issue + `', 7, 'defect', '` + text + `', 'tester', '` + failureKeyHead + `', '', '', '', now(), null, '')`
}

// releaseBeforeDefectColumns is the release before's read of a defect (record's defectColumns before
// 20261220120907), as one text per row.
const releaseBeforeDefectColumns = `concat_ws('|', id, issue, generation, kind, text, role, head, check_block, result_id, person, reported_at,
	coalesce(carried_by, 0), carried_task, merged_at, withdrawn_at, withdraw_reason)`
