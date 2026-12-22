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

// 20261222010428 adds defects.failure_key, the key of the failure of a task's work on main a defect
// was recorded from (record.Defect.FailureKey): one defect per failed task on main and its head
// there, so a later fail of the same work links to that defect and writes none. A row of the
// release before holds no key (NULL), and the unique index of a key on its issue leaves such rows
// out. It adds phases.failed_tasks, the tasks a row's accepted report named failed
// (record.PhaseRow.FailedTasks), and phases.failed_tasks_report, the stamp of the report that list
// belongs to, both null on every row the release before wrote. It adds plan_tasks.pass_shadow, which
// this release raises with every pass it writes (record.PlanTask.PassShadow), 0 on every row the
// release before wrote, so such a row's gap is its pass. Its way back drops the columns and the
// index, and leaves the store the release before migrated; the roll forward adds them again.
func TestDefectFailureKeyMigrationAndWayBack(t *testing.T) {
	t.Parallel()
	const version = 20261222010428
	before := emptyStore(t)
	migrateThrough(t, before, version-1)
	if got := columnShape(t, before, "defects", "failure_key"); got != "" {
		t.Fatalf("before the migration defects holds failure_key: %s", got)
	}
	for _, column := range []string{"failed_tasks", "failed_tasks_report"} {
		if got := columnShape(t, before, "phases", column); got != "" {
			t.Fatalf("before the migration phases holds %s: %s", column, got)
		}
	}
	if got := columnShape(t, before, "task_attestations", "returned_for"); got != "" {
		t.Fatalf("before the migration task_attestations holds returned_for: %s", got)
	}
	if got := columnShape(t, before, "plan_tasks", "pass_shadow"); got != "" {
		t.Fatalf("before the migration plan_tasks holds pass_shadow: %s", got)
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
	if got := columnShape(t, st, "phases", "failed_tasks"); got != "ARRAY nullable=YES default=" {
		t.Fatalf("after the migration phases.failed_tasks is %q, want a nullable array with no default", got)
	}
	if got := columnShape(t, st, "phases", "failed_tasks_report"); got != "text nullable=YES default=" {
		t.Fatalf("after the migration phases.failed_tasks_report is %q, want nullable text with no default", got)
	}
	if got := columnShape(t, st, "task_attestations", "returned_for"); got != "text nullable=YES default=" {
		t.Fatalf("after the migration task_attestations.returned_for is %q, want nullable text with no default", got)
	}
	if got := columnShape(t, st, "plan_tasks", "pass_shadow"); got != "integer nullable=NO default=0" {
		t.Fatalf("after the migration plan_tasks.pass_shadow is %q, want an integer, not null, default 0", got)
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
	for _, column := range []string{"failed_tasks", "failed_tasks_report"} {
		if got := columnShape(t, st, "phases", column); got != "" {
			t.Fatalf("after the way back phases holds %s: %s", column, got)
		}
	}
	if got := columnShape(t, st, "task_attestations", "returned_for"); got != "" {
		t.Fatalf("after the way back task_attestations holds returned_for: %s", got)
	}
	if got := columnShape(t, st, "plan_tasks", "pass_shadow"); got != "" {
		t.Fatalf("after the way back plan_tasks holds pass_shadow: %s", got)
	}
	migrateThrough(t, st, version)
	if got := schemaShape(t, st); !reflect.DeepEqual(got, afterShape) {
		extra, missing := shapeDiff(got, afterShape)
		t.Fatalf("the roll forward changed the new schema: extra %q; missing %q", extra, missing)
	}
}

// A daemon of the release before 20261222010428 names no failure_key: it records a defect with its
// insert and reads the issue's open defects with its columns, both of which stand with the column
// present, its row taking no key.
func TestTheReleaseBeforeReadsAndWritesDefectsBesideTheFailureKey(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261222010428)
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

// A daemon of the release before 20261222010428 names neither failed_tasks nor its stamp: its
// insert of a phases row leaves both null, a row that keeps no record of its report's failed tasks,
// and its upsert of a row this release wrote leaves both as they stand; its read of the rows stands
// with the columns present. This release reads null as no record, and an empty array as a report
// that named none. A binary-only rollback is the upsert of the reviewer's row here: the release
// before replaces the h1 report with an h2 report and leaves {a} and its stamp of the h1 report
// behind, so a reader of this release, after the re-upgrade, finds the stamp naming no report the
// row holds and takes the row as one of no record (record.PhaseRow.NamedFailedTasks).
func TestTheReleaseBeforeReadsAndWritesPhasesBesideTheFailedTasks(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261222010428)
	const releaseBeforesUpsert = `insert into phases (issue, role, claim, handoff_commit, verdict, step_task, step_place) values `
	const releaseBeforesTarget = ` on conflict (issue, role, step_task, step_place) do update set handoff_commit = excluded.handoff_commit, verdict = excluded.verdict`
	execAll(t, st, doneByChecksIssue("LEGION-208", "LEGION-208", "reviewing", "in_progress", 7, 7),
		`insert into phases (issue, role, claim, handoff_commit, handoff_record, handoff_version, verdict, step_task, step_place, failed_tasks, failed_tasks_report)
		 values ('LEGION-208', 'reviewer', '', 'h1', 'rec', 1, 'fail', 'c', 1, '{a}', 'rec|1|h1'),
		        ('LEGION-208', 'tester', '', 'h1', 'rec', 1, 'pass', 'c', 2, '{}', 'rec|1|h1')`,
		releaseBeforesUpsert+`('LEGION-208', 'reviewer', '', 'h2', 'fail', 'c', 1)`+releaseBeforesTarget,
		releaseBeforesUpsert+`('LEGION-208', 'implementer', '', 'h1', '', 'c', 3)`+releaseBeforesTarget)
	got := rowsAsText(t, st, `select concat_ws('|', role, handoff_commit, verdict) from phases where issue = 'LEGION-208' order by role`)
	if !reflect.DeepEqual(got, []string{"implementer|h1|", "reviewer|h2|fail", "tester|h1|pass"}) {
		t.Fatalf("the release before read the rows %q, want its own and this release's", got)
	}
	if got := rowsAsText(t, st, `select role || '=' || coalesce(failed_tasks::text, 'null') || '@' || coalesce(failed_tasks_report, 'null')
		from phases where issue = 'LEGION-208' order by role`); !reflect.DeepEqual(got,
		[]string{"implementer=null@null", "reviewer={a}@rec|1|h1", "tester={}@rec|1|h1"}) {
		t.Fatalf("the failed tasks = %q, want null for the release before's row and this release's lists and stamps as they stand", got)
	}
}

// A daemon of the release before 20261222010428 names no returned_for on task_attestations and no
// pass_shadow on plan_tasks: its insert of an attestation leaves the receipt null, a row that keeps
// no record of a return, which this release reads by the rule of that release; its insert of a task
// leaves the shadow 0; its upsert of an attestation row this release wrote keeps the receipt while
// it writes its own entry, attempt and report over the row, so the receipt answers the fail it was
// of and not the row's; and its return of an input through a row this release wrote raises the
// input's pass alone (plan_tasks.pass, as its PutReturnCounts writes it) and leaves the row and its
// receipt as they stand, so the input's gap (pass less pass_shadow) moves and the receipt answers a
// gap no longer the input's. A reader of this release takes a receipt whose identity is not the
// row's entry and attempt and the input's gap now as no record, whichever answer it carries, since
// the replacement fail or the return may be one that returned the input (core/workflow's
// returnedFailure).
func TestTheReleaseBeforeReadsAndWritesAttestationsBesideTheReceipt(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, 20261222010428)
	const columns = `(issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report`
	const target = ` on conflict (issue, generation, task, attester, position) do update set entry = excluded.entry,
		attempt = excluded.attempt, source_head = excluded.source_head, read_head = excluded.read_head,
		verdict = excluded.verdict, report = excluded.report`
	execAll(t, st, doneByChecksIssue("LEGION-208", "LEGION-208", "reviewing", "in_progress", 7, 7),
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-208', 7, 1, 'owner', 'artifact-208', 'legion-legion-legion-208-architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position) values
		 ('LEGION-208', 7, 'a', 1, 'Build the widget.', 'running', 'step', 1),
		 ('LEGION-208', 7, 'b', 1, 'Build the gadget.', 'running', 'step', 1),
		 ('LEGION-208', 7, 'c', 1, 'Review them.', 'running', 'step', 1),
		 ('LEGION-208', 7, 'd', 1, 'Build the lever.', 'running', 'step', 1)`,
		`insert into task_attestations `+columns+`, returned_for)
		 values ('LEGION-208', 7, 'a', 'c', 1, 1, 1, 'a1', 'c1', 'fail', 'rec', '1:1:returned:0'),
		        ('LEGION-208', 7, 'b', 'c', 1, 1, 1, 'b1', 'c1', 'fail', 'rec', '1:1:none:0')`,
		// The rollback: the release before writes the next round's fail over a's row and keeps the
		// receipt of the return of the round before.
		`insert into task_attestations `+columns+`)
		 values ('LEGION-208', 7, 'a', 'c', 1, 2, 1, 'a2', 'c2', 'fail', 'rec-2')`+target,
		// It returns b for its fail through b's row, which it never rewrites, counting the return in
		// pass alone (8ce98428 record/plan.go's PutReturnCounts).
		`update plan_tasks set pass = 1, backward_moves = '{}'::jsonb where issue = 'LEGION-208' and generation = 7 and task = 'b'`,
		// And it writes a row of its own, which keeps no record of a return.
		`insert into task_attestations `+columns+`)
		 values ('LEGION-208', 7, 'd', 'c', 1, 1, 1, 'd1', 'c1', 'fail', 'rec')`+target)
	if got := rowsAsText(t, st, `select concat_ws('|', task, entry::text, attempt::text, report) from task_attestations where issue = 'LEGION-208' order by task`); !reflect.DeepEqual(got,
		[]string{"a|2|1|rec-2", "b|1|1|rec", "d|1|1|rec"}) {
		t.Fatalf("the release before read and wrote the rows %q, want its own and its write over this release's", got)
	}
	if got := rowsAsText(t, st, `select attestation.task || '=' || coalesce(attestation.returned_for, 'null') || '@' || attestation.entry::text || ':' ||
		attestation.attempt::text || ':' || (planned.pass - planned.pass_shadow)::text
		from task_attestations attestation join plan_tasks planned using (issue, generation, task)
		where attestation.issue = 'LEGION-208' order by attestation.task`); !reflect.DeepEqual(got,
		[]string{"a=1:1:returned:0@2:1:0", "b=1:1:none:0@1:1:1", "d=null@1:1:0"}) {
		t.Fatalf("the receipts = %q; want a's answering the fail it was of beside the row's new entry, b's answering the gap before "+
			"the release before's return beside b's gap after it, and d's null, no record", got)
	}
}

// keyedDefect records a defect of issue by role under failureKey, as this release records one.
func keyedDefect(issue, text, role string) string {
	return `insert into defects (issue, generation, kind, text, role, head, reported_at, failure_key)
		values ('` + issue + `', 7, 'defect', '` + text + `', '` + role + `', '` + failureKeyHead + `', now(), '` + failureKey + `')`
}

// releaseBeforeDefect is the release before's insert of a defect (record.Postgres.PutDefect before
// 20261222010428), naming no failure_key.
func releaseBeforeDefect(issue, text string) string {
	return `insert into defects (issue, generation, kind, text, role, head, check_block, result_id, person, reported_at, carried_by,
		carried_task) values ('` + issue + `', 7, 'defect', '` + text + `', 'tester', '` + failureKeyHead + `', '', '', '', now(), null, '')`
}

// releaseBeforeDefectColumns is the release before's read of a defect (record's defectColumns before
// 20261222010428), as one text per row.
const releaseBeforeDefectColumns = `concat_ws('|', id, issue, generation, kind, text, role, head, check_block, result_id, person, reported_at,
	coalesce(carried_by, 0), carried_task, merged_at, withdrawn_at, withdraw_reason)`
