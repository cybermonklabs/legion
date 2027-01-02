//go:build testhooks

package schemanodes

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc"
	"github.com/cybermonklabs/legion/dispatch/internal/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/dispatch/internal/store"
	"github.com/cybermonklabs/legion/dispatch/internal/store/storetest"
	"github.com/cybermonklabs/legion/dispatch/internal/texttrees"
)

const schemaCallout = ":::callout{#c1}\nInside the callout.\n:::\n"

const laterSchemaStatement = `update graph_nodes
	set attributes = (attributes - 'creatable_since') || jsonb_build_object('default', 'warning')
	where kind = 'attribute' and id = 'callout/kind' and state = 'live'`

var treeModes = []pmdoc.DisplayMode{pmdoc.DisplayLatest, pmdoc.DisplayVersion, pmdoc.DisplayBody}

func treeKey(text string, mode pmdoc.DisplayMode) texttrees.Key {
	return texttrees.Key{Sum: pmdoc.TextSum(text), Mode: mode}
}

func installStoreSchema(t *testing.T, database *store.Store) pmdoc.Schema {
	t.Helper()
	if err := InstallFromStore(t.Context(), database.Pool); err != nil {
		t.Fatalf("install the database schema: %v", err)
	}
	return pmdoc.ServedSchema()
}

func storedTrees(t *testing.T, table texttrees.Table, schema pmdoc.Schema) map[pmdoc.DisplayMode]string {
	t.Helper()
	keys := make([]texttrees.Key, 0, len(treeModes))
	for _, mode := range treeModes {
		keys = append(keys, treeKey(schemaCallout, mode))
	}
	stored, err := table.ReadKeysUnder(t.Context(), schema, keys)
	if err != nil {
		t.Fatalf("read the stored trees: %v", err)
	}
	trees := make(map[pmdoc.DisplayMode]string, len(stored))
	for key, tree := range stored {
		trees[key.Mode] = string(tree)
	}
	return trees
}

func storeEveryMode(t *testing.T, table texttrees.Table) map[pmdoc.DisplayMode]string {
	t.Helper()
	for _, mode := range treeModes {
		if err := table.Store(t.Context(), mode, schemaCallout); err != nil {
			t.Fatalf("store mode %d: %v", mode, err)
		}
	}
	trees := storedTrees(t, table, pmdoc.ServedSchema())
	if len(trees) != len(treeModes) {
		t.Fatalf("the table holds the trees %v, want one of each of %d modes", trees, len(treeModes))
	}
	return trees
}

//nolint:paralleltest // it replaces the process's schema and display cache.
func TestALaterSchemaReadsNoTreeOfAnEarlierOneAndFindsItsOwnAfterARestart(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, 1))
	database := storetest.Open(t)
	earlier, table := installStoreSchema(t, database), texttrees.New(database.Pool)
	before := storeEveryMode(t, table)
	if _, err := database.Pool.Exec(t.Context(), laterSchemaStatement); err != nil {
		t.Fatalf("change the default of a callout's kind in the database: %v", err)
	}
	if read := storedTrees(t, table, installStoreSchema(t, database)); len(read) != 0 {
		t.Fatalf("the later schema reads the earlier one's trees: %v", read)
	}
	after := storeEveryMode(t, table)
	for mode, tree := range after {
		if !strings.Contains(tree, `"kind":"warning"`) || tree == before[mode] {
			t.Fatalf("mode %d: the later schema stored %s where the earlier one stored %s, want another kind", mode, tree, before[mode])
		}
	}

	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1)); err != nil {
		t.Fatalf("serve another schema, so the next install is a restart's: %v", err)
	}
	if read := storedTrees(t, table, installStoreSchema(t, database)); !maps.Equal(read, after) {
		t.Errorf("after a restart the later schema reads %v, want its own trees %v", read, after)
	}
	if read := storedTrees(t, table, earlier); !maps.Equal(read, before) {
		t.Errorf("a process that still serves the earlier schema reads %v, want its own trees %v", read, before)
	}
}

func TestAStoredTreeMustNameTheSchemaThatBuiltIt(t *testing.T) {
	t.Parallel()
	err := texttrees.New(storetest.Open(t).Pool).StoreModeTrees(t.Context(), []texttrees.ModeTree{{
		Key: treeKey("A tree with no provenance.", pmdoc.DisplayLatest), Tree: json.RawMessage(`{"type":"doc"}`),
	}})
	if err == nil {
		t.Fatal("storing a tree with no schema provenance succeeded")
	}
}

//nolint:paralleltest // it replaces the process's schema and display cache.
func TestATreeStoredAfterAnInstallIsKeptUnderTheSchemaThatMadeIt(t *testing.T) {
	pmdoctest.UseBlockSchema(t, pmdoctest.CalloutKindCreatableSince(t, pmdoc.BuiltSchemaVersion()+1))
	table, key := texttrees.New(storetest.Open(t).Pool), treeKey(schemaCallout, pmdoc.DisplayLatest)
	made := texttrees.ModeTree{Key: key, Schema: pmdoc.ServedSchema(), Tree: pmdoc.DisplayJSONUnder(pmdoc.ServedSchema(), key.Sum, schemaCallout, key.Mode)}
	if err := pmdoc.Install(pmdoctest.CalloutKindCreatableSince(t, 1)); err != nil {
		t.Fatal(err)
	}
	if err := table.StoreModeTrees(t.Context(), []texttrees.ModeTree{made}); err != nil {
		t.Fatal(err)
	}
	if stored, err := table.ReadKeys(t.Context(), []texttrees.Key{key}); err != nil || len(stored) != 0 {
		t.Errorf("a read under the installed schema answers %s, %v; want no tree", stored[key], err)
	}
	if stored, err := table.ReadKeysUnder(t.Context(), made.Schema, []texttrees.Key{key}); err != nil || !bytes.Equal(stored[key], made.Tree) {
		t.Errorf("a read under the schema that made the tree answers %s, %v; want %s", stored[key], err, made.Tree)
	}
}
