//go:build memory && testhooks

package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const fullMarginFixtureMode = "DISPATCH_TEST_FULL_MARGIN_FIXTURE"

type fullMarginFixture struct {
	Shape      string
	Markdown   [sha256.Size]byte
	ArtifactID string
	Tables     []fullMarginFixtureTable
}

type fullMarginFixtureTable struct {
	Name    string
	Catalog string
	Rows    int64
	Digest  string
}

func saveFullMarginFixture(t *testing.T, name string, shape admittedShape, h *memoryHarness, artifactID string) {
	t.Helper()
	fixture := fullMarginFixture{
		Shape: shape.name, Markdown: sha256.Sum256([]byte(shape.markdown)), ArtifactID: artifactID,
		Tables: readFullMarginFixture(t, h.database),
	}
	encoded, err := json.Marshal(fixture)
	if err != nil {
		t.Fatal(err)
	}
	if shape.name == "headings" {
		tag, err := h.database.Pool.Exec(testwait.Context(t), `
			update public.document_block_text_store set kept_text = kept_text || ' fixture fault'
			where (artifact_id, block_id, version) = (
				select artifact_id, block_id, version from public.document_block_text_store
				where artifact_id = $1 order by block_id, version limit 1
			)
		`, artifactID)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("change one block in the sealed headings fixture: %s: %v", tag, err)
		}
		t.Log("changed exactly one headings block after fingerprinting the live fill")
	}
	db := h.database.Pool.Config()
	h.database.Pool.Close()
	if err := storetest.WaitForNoClientSessions(t, db.ConnString()); err != nil {
		t.Fatalf("close the live full-margin fixture before copying it: %v", err)
	}
	adminConfig := db.ConnConfig.Copy()
	adminConfig.Database = "postgres"
	ctx := testwait.Context(t)
	admin, err := pgx.ConnectConfig(ctx, adminConfig)
	if err != nil {
		t.Fatalf("open the fixture server's catalog: %v", err)
	}
	defer admin.Close(ctx)
	fixtureName := pgx.Identifier{name}.Sanitize()
	source := pgx.Identifier{db.ConnConfig.Database}.Sanitize()
	if _, err := admin.Exec(ctx, "create database "+fixtureName+" template "+source+" strategy file_copy allow_connections false"); err != nil {
		t.Fatalf("save the live full-margin fixture %q: %v", name, err)
	}
	var quoted string
	if err := admin.QueryRow(ctx, "select quote_literal($1::text)", string(encoded)).Scan(&quoted); err != nil {
		t.Fatalf("quote the live full-margin fixture fingerprint: %v", err)
	}
	if _, err := admin.Exec(ctx, "comment on database "+fixtureName+" is "+quoted); err != nil {
		t.Fatalf("record the live full-margin fixture fingerprint: %v", err)
	}
	t.Logf("saved %s with %d catalog tables", shape.name, len(fixture.Tables))
}

func restoredFullMarginFixture(t *testing.T, name string, shape admittedShape) memoryTemplate[string] {
	t.Helper()
	requireMemoryLinux(t)
	return memoryTemplate[string]{
		built: storetest.PhysicalTemplate(name),
		read: func(t *testing.T, database *store.Store) string {
			var encoded string
			if err := database.Pool.QueryRow(testwait.Context(t), `
				select shobj_description(oid, 'pg_database') from pg_database where datname = $1 and not datallowconn
			`, name).Scan(&encoded); err != nil {
				t.Fatalf("read the live fingerprint of %q: %v", name, err)
			}
			var fixture fullMarginFixture
			if err := json.Unmarshal([]byte(encoded), &fixture); err != nil {
				t.Fatalf("decode the live fingerprint of %q: %v", name, err)
			}
			if fixture.Shape != shape.name || fixture.Markdown != sha256.Sum256([]byte(shape.markdown)) || fixture.ArtifactID == "" {
				t.Fatalf("the restored fixture %q does not hold the admitted %s", name, shape.name)
			}
			verifyFullMarginFixture(t, fixture, readFullMarginFixture(t, database))
			return fixture.ArtifactID
		},
	}
}

func verifyFullMarginFixture(t *testing.T, live fullMarginFixture, restored []fullMarginFixtureTable) {
	t.Helper()
	if len(live.Tables) == 0 || len(restored) != len(live.Tables) {
		t.Fatalf("%s fixture catalog has %d restored and %d live tables", live.Shape, len(restored), len(live.Tables))
	}
	for index, want := range live.Tables {
		got := restored[index]
		if got.Name != want.Name || got.Catalog != want.Catalog {
			t.Fatalf("%s fixture catalog differs at %s (live %s)", live.Shape, got.Name, want.Name)
		}
		if got.Rows != want.Rows || got.Digest != want.Digest {
			t.Fatalf("%s fixture rows differ in %s: restored %d %s, live %d %s", live.Shape, want.Name, got.Rows, got.Digest, want.Rows, want.Digest)
		}
	}
	t.Logf("%s restored fixture matches the live fill across %d catalog tables", live.Shape, len(restored))
}

func readFullMarginFixture(t *testing.T, database *store.Store) []fullMarginFixtureTable {
	t.Helper()
	ctx := testwait.Context(t)
	rows, err := database.Pool.Query(ctx, `
		select format('%I.%I', n.nspname, c.relname), c.relkind = 'r',
		    jsonb_build_object(
		        'kind', c.relkind, 'persistence', c.relpersistence,
		        'row_security', c.relrowsecurity, 'forced_row_security', c.relforcerowsecurity,
		        'partition_key', pg_get_partkeydef(c.oid), 'partition_bound', pg_get_expr(c.relpartbound, c.oid),
		        'parents', (select jsonb_agg(p.inhparent::regclass::text order by p.inhseqno) from pg_inherits p where p.inhrelid = c.oid),
		        'columns', (select jsonb_agg(jsonb_build_array(a.attname, format_type(a.atttypid, a.atttypmod), a.attnotnull,
		            a.attidentity, a.attgenerated, a.attcollation::regcollation::text, pg_get_expr(d.adbin, d.adrelid)) order by a.attnum)
		            from pg_attribute a left join pg_attrdef d on (d.adrelid, d.adnum) = (a.attrelid, a.attnum)
		            where a.attrelid = c.oid and a.attnum > 0 and not a.attisdropped),
		        'indexes', (select jsonb_agg(pg_get_indexdef(i.indexrelid) order by i.indexrelid::regclass::text collate "C")
		            from pg_index i where i.indrelid = c.oid),
		        'constraints', (select jsonb_agg(jsonb_build_array(k.conname, pg_get_constraintdef(k.oid), k.convalidated) order by k.conname collate "C")
		            from pg_constraint k where k.conrelid = c.oid),
		        'triggers', (select jsonb_agg(jsonb_build_array(pg_get_triggerdef(g.oid), g.tgenabled) order by g.tgname collate "C")
		            from pg_trigger g where g.tgrelid = c.oid and not g.tgisinternal)
		    )::text
		from pg_class c join pg_namespace n on n.oid = c.relnamespace
		where c.relkind in ('r', 'p') and n.nspname not in ('pg_catalog', 'information_schema') and n.nspname !~ '^pg_'
		order by n.nspname collate "C", c.relname collate "C"
	`)
	if err != nil {
		t.Fatalf("list the full-margin fixture catalog: %v", err)
	}
	type entry struct {
		table fullMarginFixtureTable
		heap  bool
	}
	catalog, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (item entry, err error) {
		err = row.Scan(&item.table.Name, &item.heap, &item.table.Catalog)
		return item, err
	})
	if err != nil || len(catalog) == 0 {
		t.Fatalf("read the full-margin fixture catalog: %d tables: %v", len(catalog), err)
	}
	batch := &pgx.Batch{}
	result := make([]fullMarginFixtureTable, len(catalog))
	for index, item := range catalog {
		result[index] = item.table
		if item.heap {
			batch.Queue(fmt.Sprintf(`
				select count(*), encode(sha256(convert_to(coalesce(string_agg(digest, '' order by digest collate "C"), ''), 'UTF8')), 'hex')
				from (select encode(sha256(convert_to(row_to_json(r)::text, 'UTF8')), 'hex') as digest from only %s as r) as hashed
			`, item.table.Name)).QueryRow(func(row pgx.Row) error {
				return row.Scan(&result[index].Rows, &result[index].Digest)
			})
		}
	}
	if err := database.Pool.SendBatch(ctx, batch).Close(); err != nil {
		t.Fatalf("fingerprint the full-margin fixture rows: %v", err)
	}
	return result
}
