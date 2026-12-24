package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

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

func TestSessionFactLedgerSurvivesRollingBackThroughSessionAttempts(t *testing.T) {
	t.Parallel()
	const attempts = 20261223075633
	const revisions = 20261223214605
	st := emptyStore(t)
	migrateThrough(t, st, revisions)
	execAll(t, st,
		`insert into session_attempts (attempt_id, issue_key, revision, run_epoch, mode_epoch, role, claim_token, state, intent_at)
		 values ('00000000-0000-4000-8000-000000000001', 'ACME-1', 19, 1, 1, 'implementer', 'worker', 'wanted', now())`,
		`insert into engine_session_fact_revisions (request_id, attempt_id, expected_revision)
		 values ('00000000-0000-4000-8000-000000000002', '00000000-0000-4000-8000-000000000001', 19)`)
	runTheWaysBack(t, openWayBackConn(t, st), attempts-1, revisions, "ACME")
	if got := rowsAsText(t, st, `select coalesce(to_regclass('session_attempts')::text, 'dropped')`); !slices.Equal(got, []string{"dropped"}) {
		t.Fatalf("rolling back E1 did not drop its session attempts: %v", got)
	}
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade again: %v", err)
	}
	if got := rowsAsText(t, st, `select expected_revision::text from engine_session_fact_revisions`); !slices.Equal(got, []string{"19"}) {
		t.Fatalf("rolling forward lost the first-send revision: %v", got)
	}
	if got := rowsAsText(t, st, `select count(*)::text from pg_constraint
		where conrelid = 'engine_session_fact_revisions'::regclass and confrelid = 'session_attempts'::regclass and contype = 'f'`); !slices.Equal(got, []string{"1"}) {
		t.Fatalf("rolling forward did not restore the attempt foreign key: %v", got)
	}
}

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
	applyVersion(t, st, version)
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
