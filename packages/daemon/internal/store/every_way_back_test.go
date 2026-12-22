package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// Each embedded migration's way back (migrations.WayBack) is SQL that PostgreSQL runs: on a store
// that holds every migration, the chain of every way back, newest first as a rollback runs them
// (runTheWaysBack), runs with no error, a block that names <PROJECT> once for the one project. A
// header whose last paragraph holds prose as well as its block gives that prose to PostgreSQL, which
// refuses the whole block before it runs any statement of it.
//
// The control is the newest way back with a line of prose before it, as such a header gives it:
// PostgreSQL refuses it with a syntax error (SQLSTATE 42601), so a block that holds prose fails this
// test where its turn in the chain comes.
func TestEveryWayBackIsSQLThatPostgreSQLRuns(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	chain, err := migrations.WaysBackAbove(0)
	if err != nil {
		t.Fatalf("read the ways back: %v", err)
	}
	if len(chain) == 0 {
		t.Fatal("no embedded migration carries a way back, so the chain would pass while running nothing")
	}
	conn := openWayBackConn(t, st)
	const prose = "Way back, with every daemon sharing this database stopped:\n"
	_, err = conn.run(t, prose+chain[0].Block, "")
	if pgErr := (*pgconn.PgError)(nil); !errors.As(err, &pgErr) || pgErr.Code != "42601" {
		t.Fatalf("the way back of %s with a line of prose before it = %v, want a syntax error (42601): the run cannot see a block that holds prose",
			chain[0].Name, err)
	}
	runTheWaysBack(t, conn, 0, 0, "ACME")
}

// attestationBlockIdentityRelease names the release whose way back the header of
// 20261221211005_attestation_block_identity carries, as a failure to read that block names it.
const attestationBlockIdentityRelease = "the release that binds attestations to the registered plan"

func TestAttestationIdentityMigrationRollsBackAndReapplies(t *testing.T) {
	t.Parallel()
	const version = AttestationBlockIdentityVersion
	st := emptyStore(t)
	migrateThrough(t, st, version-1)
	execAll(t, st,
		`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 values ('LEGION-1', 1, 1, 'owner', 'plan-md', 'architect', now())`,
		`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		 values ('LEGION-1', 1, 'a', 1, 'Work', 'waiting'), ('LEGION-1', 1, 'c', 1, 'Check', 'waiting')`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
		 values ('LEGION-1', 1, 'a', 'c', 1, 2, 3, 'source', 'read', 'pass', ''), ('LEGION-1', 1, 'a', 'c', 2, 5, 3, 'source', 'read', 'pass', '')`,
		`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role) values
		 ('LEGION-1', 1, 'c', 'step', 1, 1, 'legion-legion-legion-1-tester', now(), 'ended', '{"id": "3f0c7d1e-5b2a-4c8d-9e6f-1a2b3c4d5e6f"}', 2, 'legion/LEGION-1', 'tester'),
		 ('LEGION-1', 1, 'c', 'step', 2, 1, 'legion-legion-legion-1-tester', now(), 'ended', '{"id": "6a1b2c3d-4e5f-4a6b-8c7d-9e0f1a2b3c4d"}', 5, 'legion/LEGION-1', 'tester'),
		 ('LEGION-1', 1, 'c', 'step', 2, 2, 'legion-legion-legion-1-reviewer', now(), 'ended', '{"id": "9d8c7b6a-5f4e-4d3c-8b2a-1f0e9d8c7b6a"}', 5, 'legion/LEGION-1', 'reviewer')`)
	// The upgrade and the roll forward apply this migration alone (applyVersion), so the test does
	// not depend on how many later migrations the binary embeds.
	applyVersion(t, st, version)
	// The verdict at place 1 has one run of its place and entry; the one at place 2 has two, a
	// tester's and a reviewer's, so the migration names no run for it.
	if got := rowsAsText(t, st, `select position || ':' || step_id from task_attestations order by position`); !slices.Equal(got, []string{"1:3f0c7d1e-5b2a-4c8d-9e6f-1a2b3c4d5e6f", "2:"}) {
		t.Fatalf("the upgrade named the steps %v, want the one run of place 1 and none for place 2", got)
	}
	execAll(t, st,
		`update plan_tasks set block_id = 'LEGION-1/plan-md#' || task || '@2'`,
		`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head,
		     verdict, report, task_block_id, attester_block_id, step_id)
		 values ('LEGION-1', 1, 'a', 'c', 1, 1, 0, 'source', 'read', 'fail', '',
		     'LEGION-1/plan-md#a@2', 'LEGION-1/plan-md#c@2', 'edd9409c-d488-4da1-a3d0-79f99bd689ae')`)
	execAll(t, st, wayBackOf(t, version, attestationBlockIdentityRelease))
	if got := rowsAsText(t, st, `select verdict from task_attestations`); len(got) != 1 || got[0] != "fail" {
		t.Fatalf("rollback read %v, want only the verdict of the current task incarnations", got)
	}
	applyVersion(t, st, version)
	if got := rowsAsText(t, st, `select version::text from schema_version where version = `+strconv.Itoa(version)); len(got) != 1 {
		t.Fatalf("the roll forward recorded %v, want the attestation identity migration", got)
	}
	if got := rowsAsText(t, st, `select verdict from task_attestations where task_block_id = '' and attester_block_id = '' and step_id = ''`); len(got) != 1 || got[0] != "fail" {
		t.Fatalf("roll-forward read %v, want the preserved verdict with no invented identity", got)
	}
}

const fixedTaskBranchesVersion = 20261221082259
const fixedTaskBranchesRelease = "the release that gives tasks fixed branch names"

// The forward migration keeps the numbered branch but adds the reuse records; the
// same branch must survive rollback while the new records and unsent notice disappear.
func TestFixedTaskBranchMigrationPreservesNumberedBranches(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, fixedTaskBranchesVersion-1)
	if _, err := st.Pool().Exec(ctx, `
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('ACME-1', 1, 1, 'owner', 'plan', 'owner', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, state, branch)
			values ('ACME-1', 1, 'a', 1, 'Legacy a.', 'waiting', 'legion/ACME-1.a.2');
		insert into plan_branches (issue, generation, branch, one_task) values
			('ACME-1', 1, 'legion/ACME-1', true),
			('ACME-1', 1, 'legion/ACME-1.a.2', false)`); err != nil {
		t.Fatal(err)
	}
	assertBranch := func() {
		t.Helper()
		var branch string
		if err := st.Pool().QueryRow(ctx, `select branch from plan_tasks where issue = 'ACME-1' and task = 'a'`).Scan(&branch); err != nil || branch != "legion/ACME-1.a.2" {
			t.Fatalf("the branch held by a = (%q, %v), want its stored numbered branch", branch, err)
		}
	}
	up := func() {
		t.Helper()
		if got := migrateThrough(t, st, fixedTaskBranchesVersion); got != 1 {
			t.Fatalf("applied %d migrations, want the fixed task branch migration alone", got)
		}
		var hasColumn bool
		if err := st.Pool().QueryRow(ctx, `select exists (select from information_schema.columns
			where table_schema = current_schema() and table_name = 'plan_branches' and column_name = 'one_task')`).Scan(&hasColumn); err != nil || hasColumn {
			t.Fatalf("plan_branches.one_task exists = (%v, %v), want false", hasColumn, err)
		}
		var checkpoints, merges, removals, refReads bool
		if err := st.Pool().QueryRow(ctx, `select to_regclass('task_ref_starts') is not null,
			to_regclass('task_ref_merges') is not null, to_regclass('plan_task_removals') is not null,
			exists (select from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'readded_refs' and not attisdropped)`).
			Scan(&checkpoints, &merges, &removals, &refReads); err != nil || !checkpoints || !merges || !removals || !refReads {
			t.Fatalf("ref starts, merges, removal history and registered heads exist = (%v, %v, %v, %v, %v), want all",
				checkpoints, merges, removals, refReads, err)
		}
		assertBranch()
	}
	up()
	if _, err := st.Pool().Exec(ctx, `insert into plan_branches (issue, generation, branch) values ('ACME-1', 2, 'legion/ACME-1.b')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into task_ref_merges (sha, issue, branch, joins_need)
		values (repeat('a', 40), 'ACME-1', 'legion/ACME-1.b.join', true)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
		values ('notice', 'ACME-1', '{"kind":"task-ref-kept","role":"architect"}', 0, now(), '');
		insert into processed_events (source, event_id) values
			('task-ref-kept', '1:legion/ACME-1.b'), ('task-ref-kept-open-pull', '1:legion/ACME-1.b'), ('task-ref-retention', '1:legion/ACME-1.b')`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, wayBackOf(t, fixedTaskBranchesVersion, fixedTaskBranchesRelease), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("restore allocator schema: %v", err)
	}
	var checkpoints, merges, removals, refReads, notice, mark bool
	if err := st.Pool().QueryRow(ctx, `select to_regclass('task_ref_starts') is not null,
		to_regclass('task_ref_merges') is not null, to_regclass('plan_task_removals') is not null,
		exists (select from pg_attribute where attrelid = 'plan_tasks'::regclass and attname = 'readded_refs' and not attisdropped),
		exists (select from outbox where payload->>'kind' = 'task-ref-kept'),
		exists (select from processed_events where source in ('task-ref-kept', 'task-ref-kept-open-pull', 'task-ref-retention'))`).
		Scan(&checkpoints, &merges, &removals, &refReads, &notice, &mark); err != nil || checkpoints || merges || removals || refReads || notice || mark {
		t.Fatalf("ref starts, merges, removal history, registered heads, notice and mark after rollback = (%v, %v, %v, %v, %v, %v, %v), want none",
			checkpoints, merges, removals, refReads, notice, mark, err)
	}
	want := []string{"legion/ACME-1=true", "legion/ACME-1.a.2=false", "legion/ACME-1.b=false"}
	got := rowsAsText(t, st, `select branch || '=' || one_task::text from plan_branches order by generation, branch`)
	if !slices.Equal(got, want) {
		t.Fatalf("history after way back = %v, want %v", got, want)
	}
	assertBranch()
	up()
}
