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

func TestE4MigrationsRestoreE1SchemaAndRows(t *testing.T) {
	t.Parallel()
	const e1 = 20261223075814
	const e4 = 20261223214605
	const e3EvidenceWaits = 20261223134742
	all, err := migrations.All()
	if err != nil {
		t.Fatal(err)
	}
	e4Chain := slices.DeleteFunc(all, func(m migrations.Migration) bool {
		return m.Version > e4 || m.Version == e3EvidenceWaits
	})
	st := emptyStore(t)
	migrateThrough(t, st, e1)
	before := schemaShape(t, st)
	applyE4 := func() int {
		t.Helper()
		applied, err := st.pool.pg.Migrate(t.Context(), e4Chain)
		if err != nil {
			t.Fatal(err)
		}
		return applied
	}
	execAll(t, st,
		`insert into session_attempts (attempt_id, issue_key, revision, run_epoch, mode_epoch, role, claim_token, launch_generation, session_id, state, intent_at, receipt_at, first_turn_sent_at)
		 values ('00000000-0000-4000-8000-000000000001', 'ACME-1', 19, 1, 1, 'architect', 'root', 1, 'session-1', 'waiting', now(), now(), now())`,
		`insert into declared_waits (attempt_id, wait_id, issue_key, run_epoch, mode_epoch, session_id, waiting_on, ends_on, deadline, state, declared_at, declared_event_seq, fact_recorded_at)
		 values ('00000000-0000-4000-8000-000000000001', 'answer', 'ACME-1', 1, 1, 'session-1', 'a decision', '[]', now() + interval '1 hour', 'open', now(), 12, now())`)
	checkE1Rows := func() {
		t.Helper()
		if got := rowsAsText(t, st, `select issue_key || ':' || claim_token || ':' || session_id || ':' || state
			from session_attempts where receipt_at is not null and first_turn_sent_at is not null`); !slices.Equal(got, []string{"ACME-1:root:session-1:waiting"}) {
			t.Fatalf("E1 attempt or receipts changed: %v", got)
		}
		if got := rowsAsText(t, st, `select wait_id || ':' || session_id || ':' || waiting_on || ':' || state
			from declared_waits where fact_recorded_at is not null`); !slices.Equal(got, []string{"answer:session-1:a decision:open"}) {
			t.Fatalf("E1 wait or receipt changed: %v", got)
		}
	}
	if got := applyE4(); got != 6 {
		t.Fatalf("applied %d E4 migrations, want six", got)
	}
	after := schemaShape(t, st)
	execAll(t, st,
		`update session_attempts set keyed_loss_generation = 1, keyed_loss_recorded = true`,
		`insert into engine_session_fact_revisions (request_id, attempt_id, expected_revision)
		 values ('00000000-0000-4000-8000-000000000002', '00000000-0000-4000-8000-000000000001', 19)`)
	conn := openWayBackConn(t, st)
	for _, m := range slices.Backward(e4Chain) {
		if m.Version <= e1 {
			break
		}
		block, err := migrations.WayBack(m.Version)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := conn.run(t, block, "ACME"); err != nil {
			t.Fatalf("rollback of %s: %v", m.Name, err)
		}
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		extra, missing := shapeDiff(got, before)
		t.Fatalf("the E4 way back did not restore the E1 schema: extra %q; missing %q", extra, missing)
	}
	checkE1Rows()
	if got := applyE4(); got != 6 {
		t.Fatalf("reapplied %d E4 migrations, want six", got)
	}
	if got := schemaShape(t, st); !slices.Equal(got, after) {
		extra, missing := shapeDiff(got, after)
		t.Fatalf("reapplying E4 did not restore its schema: extra %q; missing %q", extra, missing)
	}
	checkE1Rows()
	if got := rowsAsText(t, st, `select expected_revision::text from engine_session_fact_revisions`); len(got) != 0 {
		t.Fatalf("reapplying E4 restored discarded revisions: %v", got)
	}
	if got := rowsAsText(t, st, `select issue_key from session_attempts where keyed_loss_recorded or keyed_loss_generation is not null`); len(got) != 0 {
		t.Fatalf("reapplying E4 restored discarded loss acknowledgments: %v", got)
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

func TestWaitSignalsWayBackPreservesTheSharedProjection(t *testing.T) {
	t.Parallel()
	const reactions = 20261223130606
	const evidence = 20261223134742
	const order = 20261223194052
	const hasTable = `select (to_regclass('public.engine_wait_signals') is not null)::text`
	const hasOrder = `select count(*)::text from information_schema.columns
		where table_schema='public' and table_name='engine_wait_signals' and column_name='applied_order'`
	const signalOrder = `select applied_order::text from engine_wait_signals where project = 'ACME' and issue_key = 'ACME-1'`
	for _, tc := range []struct {
		name          string
		through, omit int
	}{
		{"both", order, 0},
		{"evidence alone", evidence, reactions},
		{"request reactions alone", order, evidence},
	} {
		t.Run(tc.name, func(t *testing.T) {
			st := emptyStore(t)
			all, err := migrations.All()
			if err != nil {
				t.Fatal(err)
			}
			var selected []migrations.Migration
			for _, migration := range all {
				if migration.Version <= tc.through && migration.Version != tc.omit {
					selected = append(selected, migration)
				}
			}
			migrate := func() {
				t.Helper()
				if _, err := st.pool.pg.Migrate(t.Context(), selected); err != nil {
					t.Fatal(err)
				}
			}
			expect := func(query, want string) {
				t.Helper()
				if got := rowsAsText(t, st, query); !slices.Equal(got, []string{want}) {
					t.Fatalf("query %q returned %v, want [%s]", query, got, want)
				}
			}
			migrate()
			expect(hasTable, "true")
			if tc.omit != 0 && timesRecorded(t, st, tc.omit) != 0 {
				t.Fatalf("excluded migration %d is recorded", tc.omit)
			}
			if tc.omit != reactions {
				execAll(t, st, `insert into engine_wait_signals
					(project,issue_key,event_type,match_id,run_epoch,mode_epoch,event_seq,applied_order)
					values ('ACME','ACME-1','ask.answered','ask-1',1,1,1,31)`)
			}
			conn := openWayBackConn(t, st)
			rollBack := func(version int) {
				t.Helper()
				block, err := migrations.WayBack(version)
				if err != nil {
					t.Fatal(err)
				}
				if _, err := conn.run(t, block, ""); err != nil {
					t.Fatal(err)
				}
				if got := timesRecorded(t, st, version); got != 0 {
					t.Fatalf("migration %d is still recorded after rollback: %d", version, got)
				}
			}
			switch tc.omit {
			case evidence:
				rollBack(order)
				rollBack(reactions)
				expect(hasTable, "false")
			case reactions:
				rollBack(evidence)
				expect(hasTable, "false")
				migrate()
				expect(hasTable, "true")
				return
			default:
				rollBack(evidence)
				expect(hasTable, "true")
				expect(hasOrder, "1")
				expect(signalOrder, "31")
			}
			migrate()
			for _, version := range []int{reactions, order} {
				if got := timesRecorded(t, st, version); got != 1 {
					t.Fatalf("migration %d after rollback and reapply: recorded %d times, want once", version, got)
				}
			}
			expect(hasOrder, "1")
			if tc.omit == evidence {
				expect(`select count(*)::text from engine_wait_signals`, "0")
			} else {
				expect(signalOrder, "31")
			}
		})
	}
}
