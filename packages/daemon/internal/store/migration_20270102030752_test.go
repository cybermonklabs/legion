package store

import (
	"slices"
	"testing"
)

const actorOwnerWorkerPoolVersion = 20270102030752

// The migration gives each actor owner record a worker pool: a record written before it reads the empty pool, and a
// record that names one reads it back. The way back drops the column, and the schema is as before the migration.
func TestTheActorOwnerWorkerPoolMigrationGivesEachRecordAWorkerPool(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, actorOwnerWorkerPoolVersion-1)
	before := schemaShape(t, st)
	execAll(t, st, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, create_request_id)
		values ('legion-legion', 'legion-1-aaaaaaaa', 'LEGION', 'issue', 'LEGION-1', 'legion-actor', 'running', '0b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10')`)
	if applied := migrateThrough(t, st, actorOwnerWorkerPoolVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want one", applied)
	}
	execAll(t, st, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, create_request_id, worker_pool)
		values ('legion-legion', 'legion-2-bbbbbbbb', 'LEGION', 'issue', 'LEGION-2', 'legion-actor', 'running', '1b7c6f9e-4a61-4f0e-9c1e-2d2b8f7a9c10', 'mvm-8g-a')`)
	if got := rowsAsText(t, st, `select actor_name || ' [' || worker_pool || ']' from actor_owners order by actor_name`); !slices.Equal(got,
		[]string{"legion-1-aaaaaaaa []", "legion-2-bbbbbbbb [mvm-8g-a]"}) {
		t.Fatalf("the records read %q, want the earlier record with no worker pool and the new one with mvm-8g-a", got)
	}
	if err := runWayBack(t, st, wayBackOf(t, actorOwnerWorkerPoolVersion, "the release before the owner record holds its actor's worker pool")); err != nil {
		t.Fatalf("the way back: %v", err)
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		t.Fatalf("the schema after the way back is\n%q\nwant the schema before the migration\n%q", got, before)
	}
}
