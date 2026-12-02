//go:build testhooks

package main

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// A reinstall that moves what this process may create writes the numbers it serves now into its
// row of the server process registry, which every process's document socket admission reads
// (docs.readSchemaFleet), this process's own among them; a row left at its boot's numbers would
// admit the reconnects the switch's socket close brings against a schema the process no longer
// serves. The store's migration here moves, to creatable only from the next version, every element
// that gives this build its creatable number - each block type, attribute and choice whose since
// is that number - and raises the store to that version: this build installs it at its own version
// and may no longer create those elements. The migration finds them by their since in the store,
// so it names none: which element is newest changes with blocks.json. The numbers the row must
// reach are the ones this build's own install of that store answers, read in the test's process.
func TestAReinstallRefreshesThisProcesssRegistryRow(t *testing.T) {
	// Not parallel: it installs pmdoc's process-wide block schema.
	ctx := context.Background()
	database := storetest.Open(t)
	server := startDispatchProcess(t, database.Pool.Config().ConnString())
	server.waitHealthy(t)
	built := pmdoc.BuiltSchemaVersion()
	before := registeredSchema(t, ctx, database.Pool)
	if before != (schemaNumbers{built, pmdoc.SchemaCreatable()}) {
		t.Fatalf("the process registered schema numbers %+v at boot, want this build's version %d and creatable %d", before, built, pmdoc.SchemaCreatable())
	}

	if _, err := database.Pool.Exec(ctx, `
		update graph_nodes
		set attributes = case when kind = 'supertag' then jsonb_set(attributes, '{version}', to_jsonb($1::int)) else attributes end
			|| case when coalesce((attributes->>'since')::int, 1) = $2::int then jsonb_build_object('creatable_since', $1::int) else '{}'::jsonb end
			|| case when kind = 'attribute' and jsonb_typeof(attributes->'choice_versions') = 'object' and attributes->'choice_versions' <> '{}'::jsonb
				then jsonb_build_object('choice_versions', (
					select jsonb_object_agg(choice, case when coalesce((versions->>'since')::int, 1) = $2::int
						then versions || jsonb_build_object('creatable_since', $1::int) else versions end)
					from jsonb_each(attributes->'choice_versions') as entry(choice, versions)))
				else '{}'::jsonb end
		where kind = 'attribute' or (kind = 'supertag' and coalesce((attributes->>'block_type')::boolean, false))
	`, built+1, before.creatable); err != nil {
		t.Fatalf("move the elements read from version %d to creatable from version %d: %v", before.creatable, built+1, err)
	}
	want := installedNumbersOf(t, ctx, database.Pool)
	if want == before {
		t.Fatalf("this build's install of the migrated store answers the boot's numbers %+v: the migration moved nothing the row holds", want)
	}
	deadline := time.Now().Add(schemaHealthWait)
	for {
		held := registeredSchema(t, ctx, database.Pool)
		if held == want {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("the process's registry row holds schema numbers %+v %v after the reinstall, want %+v, what it serves now:\n%s",
				held, schemaHealthWait, want, server.Output.String())
		}
		time.Sleep(100 * time.Millisecond)
	}
}

// installedNumbersOf is the schema numbers this build serves over the store as it stands: the
// test's own process installs it, as the server does, and the schema it served before is put back
// once the test is over.
func installedNumbersOf(t *testing.T, ctx context.Context, pool *store.Pool) schemaNumbers {
	t.Helper()
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	if err := schemanodes.InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the store's schema in the test's process: %v", err)
	}
	return schemaNumbers{pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()}
}
