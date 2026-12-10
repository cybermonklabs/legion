package store

import (
	"context"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
)

// taskAttestationsVersion is the migration that keeps each attester's verdict in task_attestations,
// whose two foreign keys on plan_tasks a way back of the plan tables cannot drop past.
const taskAttestationsVersion = 20261206214137

// undoTaskAttestations runs the way back of the task attestations on store, as an operator runs
// each way back newest first before an older one: a test that runs the way back of the plan tables
// on a store migrated to this release meets the store that order leaves.
func undoTaskAttestations(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool().Exec(context.Background(), wayBackOf(t, taskAttestationsVersion, "the task attestations"),
		pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of the task attestations: %v", err)
	}
}

func TestTaskAttestationsMigrationPreservesOldRunsAndRollsBack(t *testing.T) {
	t.Parallel()
	const version = taskAttestationsVersion
	st := emptyStore(t)
	ctx := context.Background()
	migrateThrough(t, st, version-1)
	exec := func(sql string, args ...any) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, sql, args...); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	exec(`insert into run_retros (issue, generation, tree, started_at) values ('LEGION-208', 1, 'LEGION-208', now())`)
	exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'plan', 'owner', now())`)
	exec(`insert into plan_tasks (issue, generation, task, plan_version, block_text, state, running_kind, position)
		values ('LEGION-208', 1, 'a', 1, 'A', 'running', 'step', 1), ('LEGION-208', 1, 'c', 1, 'C', 'running', 'step', 1)`)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	exec(`insert into run_retros (issue, generation, tree, started_at) values ('LEGION-208', 2, 'LEGION-208', now())`)
	if got, want := rowsAsText(t, st, `select generation::text || ' ' || task_attestations::text from run_retros order by generation`), []string{"1 false", "2 true"}; !slices.Equal(got, want) {
		t.Fatalf("run modes after migration = %v, want %v", got, want)
	}
	exec(`update plan_tasks set state = 'passed', passed_head = 'source-a' where task = 'a'`)
	exec(`update plan_tasks set step_wait = 'attestation', step_wait_since = now(), joined_head = 'joined' where task = 'c'`)
	exec(`insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict)
		values ('LEGION-208', 1, 'a', 'c', 1, 1, 1, 'source-a', 'joined', 'pass')`)
	exec(`insert into outbox (kind, issue, payload, attempts, next_at, last_error) values
		('task_branch', 'LEGION-208', '{"generation":1,"task":"c","attempt":1,"readAttestations":true}', 0, now(), ''),
		('task_branch', 'LEGION-208', '{"generation":1,"task":"c","attempt":1}', 0, now(), '')`)
	back := wayBackOf(t, version, "task attestation")
	exec(back)
	exec(back)
	if got, want := rowsAsText(t, st, `select task || ' ' || state || ' ' || quote_literal(step_wait) from plan_tasks order by task`), []string{"a done ''", "c running ''"}; !slices.Equal(got, want) {
		t.Fatalf("rollback task states = %v, want %v", got, want)
	}
	if got := rowsAsText(t, st, `select payload::text from outbox where kind = 'task_branch'`); len(got) != 1 {
		t.Fatalf("rollback removed ordinary joins or retained computed reads: %v", got)
	}
	if timesRecorded(t, st, version) != 0 {
		t.Fatal("rollback retained its migration version")
	}
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatal(err)
	}
	if got, want := rowsAsText(t, st, `select generation::text || ' ' || task_attestations::text from run_retros order by generation`), []string{"1 false", "2 false"}; !slices.Equal(got, want) {
		t.Fatalf("roll-forward changed admitted runs: %v", got)
	}
	if got := rowsAsText(t, st, `select task from task_attestations`); len(got) != 0 {
		t.Fatalf("roll-forward recreated discarded evidence: %v", got)
	}
}
