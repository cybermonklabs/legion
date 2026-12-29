//go:build testhooks

package main

import (
	"context"
	"fmt"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

//nolint:paralleltest // it installs pmdoc's process-wide block schema.
func TestAReinstallRefreshesThisProcesssRegistryRow(t *testing.T) {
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
	testwait.Until(t, fmt.Sprintf("the process's registry row to hold schema numbers %+v after the reinstall", want), func() (withOutput[schemaNumbers], bool) {
		held := registeredSchema(t, ctx, database.Pool)
		return readWith(held, server.Output), held == want
	})
}

type schemaNumbers struct{ version, creatable int }

func registeredSchema(t *testing.T, ctx context.Context, pool *store.Pool) schemaNumbers {
	t.Helper()
	var held schemaNumbers
	if err := pool.QueryRow(ctx, `select schema_version, schema_creatable from server_processes`).Scan(&held.version, &held.creatable); err != nil {
		t.Fatalf("read the process's registry row: %v", err)
	}
	return held
}

func installedNumbersOf(t *testing.T, ctx context.Context, pool *store.Pool) schemaNumbers {
	t.Helper()
	pmdoctest.UseBlockSchema(t, decodeSchema(t, pmdoc.SchemaJSON()))
	if err := schemanodes.InstallFromStore(ctx, pool); err != nil {
		t.Fatalf("install the store's schema in the test's process: %v", err)
	}
	return schemaNumbers{pmdoc.SchemaVersion(), pmdoc.SchemaCreatable()}
}
