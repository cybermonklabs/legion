package main

import (
	"os"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestMain(m *testing.M) { storetest.SetDefaultParallel(); os.Exit(storetest.Main(m)) }

// TestTheDailyAgesNameARelationAsTheFreezeDoes: the daily read names each relation as the freeze's
// line and its oldest-relation line name it, pg_catalog.format('%I.%I', schema, name), so
// freeze-each-past-threshold and the age rules find a relation's lines by its reading's name. A
// table whose schema and name need quotes is read under its quoted name; the control is that this
// name is not the bare schema.name, so the test tells the two forms apart.
func TestTheDailyAgesNameARelationAsTheFreezeDoes(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	for _, sql := range []string{`create schema "Upkeep Proof"`, `create table "Upkeep Proof"."Quoted ""Table""" (id int)`} {
		if _, err := db.Pool.Exec(ctx, sql); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
	}
	var quoted, bare string
	if err := db.Pool.QueryRow(ctx, `select pg_catalog.format('%I.%I', n.nspname, c.relname), n.nspname || '.' || c.relname
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.oid = '"Upkeep Proof"."Quoted ""Table"""'::regclass`).Scan(&quoted, &bare); err != nil {
		t.Fatal(err)
	}
	if quoted == bare {
		t.Fatalf("control: the quoted name %s is the bare one, so this test cannot tell them apart", quoted)
	}
	ages, _, err := reader{q: db.Pool, log: &statementLog{}}.ages(ctx)
	if err != nil {
		t.Fatalf("read the daily ages: %v", err)
	}
	names := make([]string, 0, len(ages))
	for _, reading := range ages {
		names = append(names, reading.Relation)
	}
	if !slices.Contains(names, quoted) {
		t.Errorf("the daily ages name no relation %s, the freeze's name of the table; bare %s read: %t", quoted, bare, slices.Contains(names, bare))
	}
}
