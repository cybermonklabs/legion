package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
)

const actorOwnerQuietOpensVersion = 20270102030916

// The migration gives each actor owner record the opens that a quiet suspend owes its agents and a resume that a wake
// owes, with none of either on each record it finds. Its way back refuses while a live record still owes an open or a
// resume, and changes nothing then: the earlier daemon could neither send the open nor resume the actor. A closed
// record holds nothing back, and once no live record owes either, the way back drops the columns.
//
// Control (run first): a way back without its guard drops the columns beside the live record that owes an open, and
// the case fails.
func TestTheActorOwnerQuietOpensMigrationAndItsGuardedWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, actorOwnerQuietOpensVersion-1)
	before := schemaShape(t, st)
	execAll(t, st, `insert into actor_owners (atespace, actor_name, project, owner_kind, owner_key, template, intended_state, actor_uid)
		values ('legion-legion', 'legion-1-aaaaaaaa', 'LEGION', 'issue', 'LEGION-1', 'legion-actor', 'running', 'uid-1')`)
	if applied := migrateThrough(t, st, actorOwnerQuietOpensVersion); applied != 1 {
		t.Fatalf("the migration applied %d migrations, want one", applied)
	}
	after := schemaShape(t, st)
	read := func() []string {
		t.Helper()
		return rowsAsText(t, st, `select cardinality(opens)::text || ' ' || resume_owed::text from actor_owners where actor_name = 'legion-1-aaaaaaaa'`)
	}
	if got := read(); !slices.Equal(got, []string{"0 false"}) {
		t.Fatalf("the record that the migration found reads %q, want no open and no resume owed", got)
	}
	wayBack := wayBackOf(t, actorOwnerQuietOpensVersion, "the release before the owner record holds the opens of a quiet suspend")
	refused := func(what string) {
		t.Helper()
		err := runWayBack(t, st, wayBack)
		var pgErr *pgconn.PgError
		if !errors.As(err, &pgErr) || pgErr.Code != "P0001" || !strings.Contains(pgErr.Message, "still owes an open or a resume") {
			t.Fatalf("the way back beside %s = %v, want it refused", what, err)
		}
		if got := schemaShape(t, st); !slices.Equal(got, after) {
			t.Fatalf("the refused way back beside %s changed the schema:\n%q\nwant\n%q", what, got, after)
		}
	}
	execAll(t, st, `update actor_owners set opens = '{legion-legion-legion-1-tester}' where actor_name = 'legion-1-aaaaaaaa'`)
	refused("a live record that owes an open")
	execAll(t, st, `update actor_owners set opens = '{}', resume_owed = true where actor_name = 'legion-1-aaaaaaaa'`)
	refused("a live record that owes a resume")
	// The record holds a UID, so it closes as a cleanup: unbound is the reason of a record with no UID only
	// (actor_owners_unbound).
	execAll(t, st, `update actor_owners set opens = '{legion-legion-legion-1-tester}', intended_state = 'deleted', delete_reason = 'cleanup',
		deleted_at = clock_timestamp() where actor_name = 'legion-1-aaaaaaaa'`)
	if err := runWayBack(t, st, wayBack); err != nil {
		t.Fatalf("the way back beside a closed record only: %v", err)
	}
	if got := schemaShape(t, st); !slices.Equal(got, before) {
		t.Fatalf("the schema after the way back is\n%q\nwant the schema before the migration\n%q", got, before)
	}
}
