package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

const (
	// planKeyNamesVersion is the version of the migration this file tests, so the test can migrate
	// through everything before it whatever lands beside it.
	planKeyNamesVersion = 20261201072042
	// planKeyNamesRelease names the release whose way back that migration's header carries, as a
	// failure to read the block names it.
	planKeyNamesRelease = "the release that takes keys in plans"
)

// keyNamesOf is each plan_key_names row of the store, as `<issue> <name> <key> <generation>`,
// ordered by issue and name: the lasting record of the names keys held, which the migration fills
// from the named steps and the way back drops.
func keyNamesOf(t *testing.T, store *Store) []string {
	t.Helper()
	return rowsAsText(t, store, `select issue || ' ' || name || ' ' || agent_key || ' ' || generation from plan_key_names order by issue, name`)
}

// nameKeyedSteps names every plan_steps row of a key as the plan write of this release names it,
// each key of an issue for the role of its first row, and each other step for its role, the owner's
// with none: the names 20261128145833 gives the rows it finds, given here to rows seeded after it.
func nameKeyedSteps(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool().Exec(context.Background(), `update plan_steps s set agent = case when s.agent_key = '' then s.role else
		(select k.role from plan_steps k where k.issue = s.issue and k.agent_key = s.agent_key
			order by k.generation, k.task, k.position limit 1) end
		where s.agent_key <> 'owner'`); err != nil {
		t.Fatalf("name the seeded steps: %v", err)
	}
}

// 20261201072042 creates the lasting record of every name a key's agent held (record.KeyName) and
// fills it from the plan_steps rows it finds: for each name a row of a key but the owner's holds on
// an issue, the key and the generation of the latest such row. Key k is named implementer on
// LEGION-208 at generations 1 and 2, so the record holds it at 2; on LEGION-209 the same key is
// another agent, named reviewer. A step with no key, the owner's step and a keyed row with no name
// give none. After the migration the record reads back through record.KeyNames, and the table
// refuses a row of the owner's key, an empty name and a second row of one name of one issue.
func TestThePlanKeyNamesMigrationRecordsEveryNameAKeysRowsHold(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	migrateThrough(t, store, planKeyNamesVersion-1)
	seedPlanSteps(t, store, "LEGION-208", 1,
		[2]string{"implementer", "k"}, [2]string{"tester", "k"}, [2]string{"reviewer", ""}, [2]string{"acceptance", "owner"})
	seedPlanSteps(t, store, "LEGION-208", 2, [2]string{"tester", "k"}, [2]string{"reviewer", ""})
	seedPlanSteps(t, store, "LEGION-209", 1, [2]string{"reviewer", "k"}, [2]string{"implementer", ""})
	seedPlanSteps(t, store, "LEGION-210", 1, [2]string{"implementer", "j"})
	nameKeyedSteps(t, store)
	if _, err := store.Pool().Exec(ctx, `update plan_steps set agent = '' where issue = 'LEGION-210'`); err != nil {
		t.Fatalf("leave LEGION-210's keyed step with no name: %v", err)
	}
	if tableExists(t, store, "plan_key_names") {
		t.Fatal("plan_key_names stands before the migration: the fixture is not the old shape")
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the names keys held: %v", err)
	}
	if got, want := keyNamesOf(t, store), []string{"LEGION-208 implementer k 2", "LEGION-209 reviewer k 1"}; !slices.Equal(got, want) {
		t.Fatalf("plan_key_names after the migration = %q, want %q: each name a key's rows hold, of each issue, at its latest generation", got, want)
	}
	var held []record.KeyName
	if err := Transact(ctx, store.Pool(), func(ctx context.Context, tx pgx.Tx) (err error) {
		held, err = record.NewStore().KeyNames(ctx, tx, "LEGION-208")
		return err
	}); err != nil {
		t.Fatalf("read the names the keys of LEGION-208 held: %v", err)
	}
	if want := []record.KeyName{{Name: "implementer", AgentKey: "k", Generation: 2}}; !slices.Equal(held, want) {
		t.Fatalf("KeyNames(LEGION-208) = %+v, want %+v", held, want)
	}

	for _, refused := range []struct{ name, insert, word string }{
		{"the owner's key", `insert into plan_key_names (issue, name, agent_key, generation) values ('LEGION-211', 'tester', 'owner', 1)`, "check"},
		{"an empty name", `insert into plan_key_names (issue, name, agent_key, generation) values ('LEGION-211', '', 'k', 1)`, "check"},
		{"a second row of one name", `insert into plan_key_names (issue, name, agent_key, generation) values ('LEGION-208', 'implementer', 'm', 3)`, "duplicate key"},
	} {
		if _, err := store.Pool().Exec(ctx, refused.insert); err == nil || !strings.Contains(err.Error(), refused.word) {
			t.Fatalf("a row of %s = %v, want the table to refuse it (%s)", refused.name, err, refused.word)
		}
	}
}

// The way back the header gives, its last paragraph (migrations.WayBack), drops the table and the
// migration's version row, so the release before boots over a store it knows, and the roll forward
// then creates the table again and fills it from the steps that stand. A name only the dropped
// record kept, key j's tester here, whose rows went, is gone after it: the way back's cost, as the
// header says.
func TestThePlanKeyNamesWayBackDropsTheTableAndTheRollForwardFillsItAgain(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	store := emptyStore(t)
	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	seedPlanSteps(t, store, "LEGION-208", 1, [2]string{"implementer", "k"}, [2]string{"tester", "k"}, [2]string{"acceptance", "owner"})
	nameKeyedSteps(t, store)
	if _, err := store.Pool().Exec(ctx, `insert into plan_key_names (issue, name, agent_key, generation)
		values ('LEGION-208', 'implementer', 'k', 1), ('LEGION-208', 'tester', 'j', 1)`); err != nil {
		t.Fatalf("record the names keys k and j held: %v", err)
	}
	const version = `select count(*)::text from schema_version where version = 20261201072042`

	if _, err := store.Pool().Exec(ctx, wayBackOf(t, planKeyNamesVersion, planKeyNamesRelease), pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back as one transaction: %v", err)
	}
	if tableExists(t, store, "plan_key_names") {
		t.Fatal("plan_key_names stands after the way back, want it dropped: the release before knows no such table")
	}
	if got := rowsAsText(t, store, version); !slices.Equal(got, []string{"0"}) {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}

	if _, err := store.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got, want := keyNamesOf(t, store), []string{"LEGION-208 implementer k 1"}; !slices.Equal(got, want) {
		t.Fatalf("plan_key_names after the roll forward = %q, want %q: filled again from the named steps", got, want)
	}
}
