//go:build testhooks

package storetest

import (
	"io/fs"
	"slices"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/store"
)

// dropOwableIndexes drops each index of the store's owable set (store.Store.OwableIndexes) and no
// other. Open's clone holds the whole set before the call: each owable index that does not stand on
// it, as none does where store.WithoutOwableIndexesEnv dropped them from Open's template, is built first
// by its migration's own statement. After the call the catalog lists none of them, and every other
// index it listed before, graph_tuples' primary key among them. The two retired repeat keys of
// graph_tuples, whose replacement is owable, stand again too, so that graph_tuples still refuses a
// repeated claim, as a deployment's does.
func TestDropOwableIndexesDropsEachOwableIndex(t *testing.T) {
	t.Parallel()
	database := Open(t)
	owable, err := database.OwableIndexes()
	if err != nil {
		t.Fatalf("read the owable indexes: %v", err)
	}
	listed := indexNames(t, database)
	var names []string
	for _, index := range owable {
		name := index.Schema + "." + index.Index
		names = append(names, name)
		if !slices.Contains(listed, name) {
			buildByItsMigration(t, database, index)
		}
	}
	before := indexNames(t, database)
	for _, name := range append(slices.Clone(names), "public.graph_tuples_pkey") {
		if !slices.Contains(before, name) {
			t.Fatalf("the clone lists no index %s before the call; want every owable index and graph_tuples' primary key", name)
		}
	}

	if err := dropOwableIndexes(t.Context(), database); err != nil {
		t.Fatalf("drop the owable indexes: %v", err)
	}

	after := indexNames(t, database)
	for _, name := range names {
		if slices.Contains(after, name) {
			t.Errorf("the owable index %s stands after the call; want it dropped", name)
		}
	}
	for _, name := range before {
		if !slices.Contains(names, name) && !slices.Contains(after, name) {
			t.Errorf("the index %s, which is not owable, is gone after the call; want it standing", name)
		}
	}
	for _, name := range []string{"public.graph_tuples_once", "public.graph_tuples_value_once"} {
		if !slices.Contains(after, name) {
			t.Errorf("the retired index %s is absent after the call, which dropped its replacement; want it standing", name)
		}
	}
}

// An owable index that stands on what Open clones fails the Open under store.WithoutOwableIndexesEnv: a
// clone of Open's template whose owable indexes are dropped and one of them, standingIndex, built
// again by its migration is the template of Open's own clone (clone), which fails its test naming
// that index; without the variable the same clone opens. DropOwableIndexes, given a clone with the
// index built so, drops it under the variable alone and leaves graph_tuples' primary key.
func TestAnOwableIndexThatStandsFailsTheOpenUnderTheVariable(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const standingIndex = "public.graph_tuples_person_nodes_in"
	withTheIndex := func() *store.Store {
		t.Helper()
		database := Open(t)
		owable, err := database.OwableIndexes()
		if err != nil {
			t.Fatalf("read the owable indexes: %v", err)
		}
		at := slices.IndexFunc(owable, func(index store.OwableIndex) bool { return index.Schema+"."+index.Index == standingIndex })
		if at < 0 {
			t.Fatalf("%s is not owable; name an index that a marked build of the set makes", standingIndex)
		}
		if err := dropOwableIndexes(ctx, database); err != nil {
			t.Fatalf("drop the owable indexes: %v", err)
		}
		buildByItsMigration(t, database, owable[at])
		return database
	}
	template := withTheIndex()
	name := template.Pool.Config().ConnConfig.Database
	template.Pool.Close()

	failure := fatalOf(t, func(t testing.TB) { clone(t, name, nil) })

	switch {
	case WithoutOwableIndexes() && !strings.Contains(failure, standingIndex):
		t.Fatalf("Open's clone of a database that holds %s failed with %q under %s=1; want a failure naming it", standingIndex, failure, store.WithoutOwableIndexesEnv)
	case !WithoutOwableIndexes() && failure != "":
		t.Fatalf("Open's clone of a database that holds %s failed with %q without %s; want it opened", standingIndex, failure, store.WithoutOwableIndexesEnv)
	}
	t.Logf("Open's clone answered %q", failure)
	restored := withTheIndex()
	DropOwableIndexes(t, restored)
	after := indexNames(t, restored)
	if stands := slices.Contains(after, standingIndex); stands == WithoutOwableIndexes() {
		t.Errorf("after restoring the fixture %s stands=%t with index-free mode=%t", standingIndex, stands, WithoutOwableIndexes())
	}
	if !slices.Contains(after, "public.graph_tuples_pkey") {
		t.Error("restoring the fixture dropped graph_tuples' primary key")
	}
}

func indexNames(t *testing.T, database *store.Store) []string {
	t.Helper()
	var names []string
	if err := database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(n.nspname || '.' || c.relname order by n.nspname, c.relname), '{}')
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('i', 'I') and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname not like 'pg\_toast%'`).Scan(&names); err != nil {
		t.Fatalf("list the indexes: %v", err)
	}
	return names
}

func buildByItsMigration(t *testing.T, database *store.Store, index store.OwableIndex) {
	t.Helper()
	statement, err := fs.ReadFile(store.Migrations(), "migrations/"+index.Migration)
	if err != nil {
		t.Fatalf("read the migration of %s.%s: %v", index.Schema, index.Index, err)
	}
	if _, err := database.Pool.Exec(t.Context(), string(statement)); err != nil {
		t.Fatalf("run %s: %v", index.Migration, err)
	}
}
