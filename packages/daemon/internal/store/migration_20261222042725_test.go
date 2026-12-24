package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

// taskAttestationPendingVersion is the version of the migration this file tests, which widens the
// check 20261206214137_task_attestations writes on task_attestations.verdict to admit the empty
// verdict, a tester's evidence pending until the check states decide its report.
const taskAttestationPendingVersion = 20261222042725

// taskAttestationPendingRelease names the release whose way back the migration's header carries,
// as a failure to read that block names it.
const taskAttestationPendingRelease = "the release that keeps a tester's evidence pending until the check states decide"

// narrowVerdictCheck is the definition Postgres holds of task_attestations_verdict_check as
// 20261206214137 created it, which the release before reads and writes under.
const narrowVerdictCheck = "CHECK ((verdict = ANY (ARRAY['pass'::text, 'fail'::text, 'read'::text])))"

// verdictCheck is the definition and whether Postgres validated task_attestations_verdict_check.
func verdictCheck(t *testing.T, store *Store) string {
	t.Helper()
	got := rowsAsText(t, store, `select pg_get_constraintdef(oid) || ' validated ' || convalidated from pg_constraint
		where conrelid = 'task_attestations'::regclass and conname = 'task_attestations_verdict_check'`)
	if len(got) != 1 {
		t.Fatalf("task_attestations holds %d checks named task_attestations_verdict_check, want 1", len(got))
	}
	return got[0]
}

// seedAttestingIssue writes issue at generation 1 with a plan of task a, an implementer then a
// tester, and the rows of task_attestations of a by a's tester (position 2) of verdicts, one input
// each: a, then b, c, ... where more than one, each such task a plan task too.
func seedAttestingIssue(t *testing.T, store *Store, issue string, verdicts ...string) {
	t.Helper()
	ctx := context.Background()
	exec := func(statement string, args ...any) {
		t.Helper()
		if _, err := store.Pool().Exec(ctx, statement, args...); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	exec(`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'ACME', 'root', 'testing', 1, 'testing', $1, 1)`, issue)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ($1, 1, 1, 'owner', 'p', 'owner', now())`, issue)
	for i, verdict := range verdicts {
		input := string(rune('a' + i))
		if i > 0 {
			exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
				values ($1, 1, $2, 1, $2, 'passed', 'step', 1)`, issue, input)
		} else {
			exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
				values ($1, 1, 'a', 1, 'a', 'running', 'step', 2)`, issue)
			exec(`insert into plan_steps (issue, generation, task, position, role, type) values
				($1, 1, 'a', 1, 'implementer', 'implementation'), ($1, 1, 'a', 2, 'tester', 'testing')`, issue)
		}
		exec(`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
			values ($1, 1, $2, 'a', 2, 1, 0, 'h-' || $2::text, 'tested', $3, 'test-record')`, issue, input, verdict)
	}
}

// The way back deletes each pending row, which the release before cannot read, keeps every
// decided one, restores the validated check of pass, fail or read that 20261206214137 created,
// and deletes the migration's version row, so the roll forward applies it again and the check
// admits a pending row once more. It runs twice with no error. The control is the migrated store,
// whose check admits a pending row before the way back.
func TestThePendingAttestationWayBackDeletesPendingRowsAndRestoresTheCheck(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	seedAttestingIssue(t, store, "ACME-1", "", "pass", "fail", "read", "")
	const verdicts = `select task || ' ' || verdict from task_attestations order by task`
	if got, want := rowsAsText(t, store, verdicts), []string{"a ", "b pass", "c fail", "d read", "e "}; !reflect.DeepEqual(got, want) {
		t.Fatalf("control: the migrated store holds %v, want %v, its two pending rows among them", got, want)
	}

	conn := openWayBackConn(t, store)
	wayBack := wayBackOf(t, taskAttestationPendingVersion, taskAttestationPendingRelease)
	for run := 1; run <= 2; run++ {
		if _, err := conn.run(t, wayBack, ""); err != nil {
			t.Fatalf("run %d of the way back: %v", run, err)
		}
	}
	if got, want := rowsAsText(t, store, verdicts), []string{"b pass", "c fail", "d read"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("after the way back task_attestations holds %v, want the decided rows %v alone", got, want)
	}
	if got, want := verdictCheck(t, store), narrowVerdictCheck+" validated true"; got != want {
		t.Fatalf("the verdict check after the way back = %s, want %s", got, want)
	}
	if got := timesRecorded(t, store, taskAttestationPendingVersion); got != 0 {
		t.Fatalf("after the way back %d is recorded %d times, want 0", taskAttestationPendingVersion, got)
	}
	_, err := store.Pool().Exec(ctx, `update task_attestations set verdict = '' where task = 'b'`)
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "23514" {
		t.Fatalf("a pending verdict under the release before's check = %v, want a check violation (23514)", err)
	}

	applied, err := store.Migrate(ctx)
	if err != nil || applied != 1 {
		t.Fatalf("the roll forward's migrate applied %d, %v; want the pending verdict alone", applied, err)
	}
	if _, err := store.Pool().Exec(ctx, `update task_attestations set verdict = '' where task = 'b'`); err != nil {
		t.Fatalf("after the roll forward a pending verdict is refused: %v", err)
	}
}

// The rollback runs the ways back newest first, this migration's before that of
// 20261220145250_phase_verdict_gone. This one deletes the pending rows, which only a standing
// report keeps; that one reopens each standing report, so its worker tests again under the release
// before. They must name the same reports. The database holds five: (1) a serial report standing on
// a task running at its tester's step, which attests two inputs, both pending; (2) a report the
// states passed, its task waiting at the attestation gate with its rows passed; (3) a report the
// states failed, its task returned to its implementer with its row failed; (4) a serial report
// standing on a task held at its tester's step, its row pending; (5) a serial report standing on a
// task running at the step of checker, a role the plan defines whose step is of the type testing,
// its row pending. Every deleted pending row is of a reopened report, every reopened report lost its
// pending rows, and the decided rows of (2) and (3) stay, with their tester rows still completed.
func TestTheWaysBackDeleteThePendingRowsOfExactlyTheReportsTheyReopen(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := migratedStore(t)
	seedAttestingIssue(t, store, "ACME-1", "", "")
	seedAttestingIssue(t, store, "ACME-2", "pass", "pass")
	seedAttestingIssue(t, store, "ACME-3", "fail")
	seedAttestingIssue(t, store, "ACME-4", "")
	seedAttestingIssue(t, store, "ACME-5", "")
	for _, statement := range []string{
		`update plan_tasks set step_wait = 'attestation', step_wait_since = now() where issue = 'ACME-2' and task = 'a'`,
		`update plan_tasks set position = 1 where issue = 'ACME-3' and task = 'a'`,
		`update plan_tasks set state = 'held' where issue = 'ACME-4' and task = 'a'`,
		`update plan_steps set role = 'checker' where issue = 'ACME-5' and task = 'a' and position = 2`,
		`insert into phases (issue, role, claim, step_task, step_place, handoff_commit, handoff_record, handoff_version, verdict, summary, completed_at, states_serial)
			select key, case when key = 'ACME-5' then 'checker' else 'tester' end, 'worker-' || key, 'a', 2, 'tested', 'test-record', 1, '', 'tested', now(), 1 from issues`,
	} {
		if _, err := store.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("run %q: %v", statement, err)
		}
	}
	const pending = `select issue || ' ' || attester || ' ' || position from task_attestations where verdict = '' order by 1`
	const completed = `select issue || ' ' || step_task || ' ' || step_place from phases
		where handoff_record <> '' and completed_at > '0001-01-01 00:00:00+00' order by 1`
	pendingReports := slices.Compact(rowsAsText(t, store, pending))
	if want := []string{"ACME-1 a 2", "ACME-4 a 2", "ACME-5 a 2"}; !reflect.DeepEqual(pendingReports, want) {
		t.Fatalf("control: the reports holding pending rows = %v, want %v", pendingReports, want)
	}
	before := rowsAsText(t, store, completed)
	const decided = `select issue || ' ' || task || ' ' || verdict from task_attestations where verdict <> '' order by 1`
	decidedBefore := rowsAsText(t, store, decided)

	runTheWaysBack(t, openWayBackConn(t, store), phaseVerdictGoneVersion-1, 0, "ACME")

	after := rowsAsText(t, store, completed)
	var reopened []string
	for _, report := range before {
		if !slices.Contains(after, report) {
			reopened = append(reopened, report)
		}
	}
	if !reflect.DeepEqual(reopened, pendingReports) {
		t.Fatalf("the ways back reopened the reports %v, and deleted the pending rows of %v: want the same reports", reopened, pendingReports)
	}
	if got := rowsAsText(t, store, pending); len(got) != 0 {
		t.Fatalf("after the ways back task_attestations still holds the pending rows %v", got)
	}
	if got := rowsAsText(t, store, decided); !reflect.DeepEqual(got, decidedBefore) {
		t.Fatalf("after the ways back the decided rows are %v, want %v as they stood", got, decidedBefore)
	}
	if want := []string{"ACME-2 a 2", "ACME-3 a 2"}; !reflect.DeepEqual(after, want) {
		t.Fatalf("after the ways back the completed tester rows are %v, want those of the decided reports %v", after, want)
	}
}
