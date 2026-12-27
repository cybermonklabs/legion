package store

import (
	"context"
	"errors"
	"slices"
	"strconv"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

func TestFinalWorkspaceSaveMigrationRollsBackAndReapplies(t *testing.T) {
	t.Parallel()
	const version = 20261225163831
	const token claim.Token = "legion-LEGION-209-implementer"
	t.Run("historical schema", func(t *testing.T) {
		st := emptyStore(t)
		migrateThrough(t, st, version-1)
		putClaim := func(generation uint64) {
			t.Helper()
			// A daemon from before this migration could update generation without
			// writing the receipt column or any later claim columns.
			_, err := st.Pool().Exec(t.Context(), `insert into claims
				(token, project, tree, issue, role, generation, session, session_file, state,
				 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
				values ($1, 'legion', 'LEGION-208', 'LEGION-209', 'implementer', $2, '', '', 'idle', 0, 0, 0, 0)
				on conflict (token) do update set generation = excluded.generation`, string(token), generation)
			if err != nil {
				t.Fatalf("write the historical claim at generation %d: %v", generation, err)
			}
		}
		putClaim(4)
		applyVersion(t, st, version)
		testFinalWorkspaceSaveLifecycle(t, st, version, token, putClaim)
	})
	t.Run("current claim writer", func(t *testing.T) {
		st := migratedStore(t)
		putClaim := func(generation uint64) {
			t.Helper()
			c := tmuxClaim(token)
			c.Generation = generation
			if over, err := st.PutClaim(t.Context(), c); over || err != nil {
				t.Fatalf("write the current claim at generation %d: over = %t, error = %v", generation, over, err)
			}
		}
		putClaim(4)
		testFinalWorkspaceSaveLifecycle(t, st, version, token, putClaim)
	})
}

func testFinalWorkspaceSaveLifecycle(t *testing.T, st *Store, version int, token claim.Token, putClaim func(uint64)) {
	t.Helper()
	ctx := t.Context()
	generation := uint64(4)
	assertReceipt := func(want bool) {
		t.Helper()
		var present bool
		err := st.Pool().QueryRow(ctx, `select final_workspace_save is not null from claims where token = $1`,
			string(token)).Scan(&present)
		if err != nil || present != want {
			t.Fatalf("receipt present = %t at generation %d, want %t: %v", present, generation, want, err)
		}
	}
	writeReceipt := func() {
		t.Helper()
		at := time.Now().UTC()
		known, err := st.PutClaimActivityWithFinalSave(ctx, token, claim.SessionActivity{At: at}, claim.FinalSaveReceipt{
			FinalSave:  claim.FinalSave{State: "local", Detail: "save remains on the pod"},
			Generation: generation,
			PodUID:     "pod-209",
			ReceivedAt: at,
		})
		if err != nil || !known {
			t.Fatalf("store the final-save receipt: known=%t, %v", known, err)
		}
	}
	checkReceiptLifecycle := func() {
		t.Helper()
		assertReceipt(false)
		writeReceipt()
		assertReceipt(true)
		putClaim(generation)
		assertReceipt(true)
		generation++
		putClaim(generation)
		assertReceipt(false)
	}

	checkReceiptLifecycle()
	writeReceipt()
	assertReceipt(true)

	conn := openWayBackConn(t, st)
	if _, err := conn.run(t, wayBackOf(t, version, "final workspace save receipt"), ""); err != nil {
		t.Fatalf("run the final workspace save's way back: %v", err)
	}
	var present bool
	if err := st.Pool().QueryRow(ctx, `select exists(
		select 1 from information_schema.columns where table_schema = current_schema()
		and table_name = 'claims' and column_name = 'final_workspace_save')`).Scan(&present); err != nil || present {
		t.Fatalf("after rollback the receipt column exists = %t: %v", present, err)
	}
	generation++
	putClaim(generation)

	applyVersion(t, st, version)
	checkReceiptLifecycle()
}
