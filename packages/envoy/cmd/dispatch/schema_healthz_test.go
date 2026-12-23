package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/schemanodes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestAStoreSchemaAboveTheBuildAnswersHealthzOK(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	database := storetest.Open(t)
	server := startDispatchProcess(t, database.Pool.Config().ConnString())
	server.waitHealthy(t)
	built := pmdoc.BuiltSchemaVersion()
	if status, health := server.schemaHealth(t); status != http.StatusOK || !health.OK {
		t.Fatalf("/healthz before the store's schema moves = %d %+v, want 200 ok", status, health)
	}

	moveStoreAboveTheBuild(t, ctx, database.Pool, built)
	served := server.waitForServedSchema(t, "the claim type the store's migration added", func(served pmdoc.BlockSchema) bool {
		return servedType(served, "claim")
	})
	if served.Version != built {
		t.Errorf("with the store at version %d the process serves version %d, want this build's own %d", built+1, served.Version, built)
	}
	if servedType(served, "future") {
		t.Errorf("with the store at version %d the process serves the typed block future, which that version introduces", built+1)
	}
	status, health := server.schemaHealth(t)
	if status != http.StatusOK || !health.OK || !health.DB {
		t.Errorf("/healthz with the store's schema above this build = %d %+v, want 200 ok with the database answering", status, health)
	}
}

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
			|| case when kind = 'supertag' and jsonb_typeof(attributes->'content_versions') = 'object' and attributes->'content_versions' <> '{}'::jsonb
				then jsonb_build_object('content_versions', (
					select jsonb_object_agg(content_rule, case when coalesce((versions->>'since')::int, 1) = $2::int
						then versions || jsonb_build_object('creatable_since', $1::int) else versions end)
					from jsonb_each(attributes->'content_versions') as entry(content_rule, versions)))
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

func moveStoreAboveTheBuild(t *testing.T, ctx context.Context, pool *store.Pool, built int) {
	t.Helper()
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the type migration: %v", err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	const writer = `{"kind": "system", "id": "cmd-schema-test"}`
	for _, statement := range []struct {
		sql  string
		args []any
	}{
		{`insert into graph_nodes (kind, id, supertag, visibility, state, attributes, made_at, made_by, source_event)
		values
			('supertag', 'future', 'supertag', 'project', 'live',
				jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
					'version', $2::int, 'position', 98, 'since', $2::int, 'creatable_since', $2::int),
				now(), $1::jsonb, 0),
			('supertag', 'claim', 'supertag', 'project', 'live',
				jsonb_build_object('block_type', true, 'content', 'paragraph+', 'render', 'host',
					'version', $2::int, 'position', 99),
				now(), $1::jsonb, 0)`, []any{writer, built + 1}},
		{`update graph_nodes set attributes = jsonb_set(attributes, '{version}', to_jsonb($1::int))
		where kind = $2 and coalesce((attributes->>'block_type')::boolean, false)`, []any{built + 1, schemanodes.KindSupertag}},
	} {
		if _, err := tx.Exec(ctx, statement.sql, statement.args...); err != nil {
			t.Fatalf("write the type migration: %v", err)
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("commit the type migration: %v", err)
	}
}

func servedType(served pmdoc.BlockSchema, name string) bool {
	return slices.ContainsFunc(served.Types, func(typ pmdoc.BlockTypeSchema) bool { return typ.Name == name })
}

func (p *dispatchProcess) servedSchema(t *testing.T) pmdoc.BlockSchema {
	t.Helper()
	return decodeSchema(t, p.call(t, http.MethodGet, "/api/v1/schema/blocks", "", http.StatusOK))
}

func (p *dispatchProcess) waitForServedSchema(t *testing.T, what string, reached func(pmdoc.BlockSchema) bool) pmdoc.BlockSchema {
	t.Helper()
	return testwait.Until(t, "the process to serve "+what, func() (withOutput[pmdoc.BlockSchema], bool) {
		served := p.servedSchema(t)
		return readWith(served, p.Output), reached(served)
	}).read
}

type schemaHealthBody struct {
	OK bool `json:"ok"`
	DB bool `json:"db"`
}

func (p *dispatchProcess) schemaHealth(t *testing.T) (int, schemaHealthBody) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	request, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url("/healthz"), nil)
	if err != nil {
		t.Fatalf("build the /healthz request: %v", err)
	}
	response, err := http.DefaultClient.Do(request)
	if err != nil {
		t.Fatalf("GET /healthz: %v", err)
	}
	defer response.Body.Close()
	var health schemaHealthBody
	if err := json.NewDecoder(response.Body).Decode(&health); err != nil {
		t.Fatalf("decode /healthz: %v", err)
	}
	return response.StatusCode, health
}
