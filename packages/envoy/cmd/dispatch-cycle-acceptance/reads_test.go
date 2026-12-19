package main

import (
	"context"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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

// dailyAges reads the daily ages on q as collect reads them.
func dailyAges(ctx context.Context, t *testing.T, q querier) []AgeReading {
	t.Helper()
	ages, _, err := reader{q: q, log: &statementLog{}}.ages(ctx)
	if err != nil {
		t.Fatalf("read the daily ages: %v", err)
	}
	return ages
}

// TestTheDailyAgesLeaveOutWhatTheFreezeNeverVacuums: the daily ages read only the relations the
// freeze may vacuum (hnswfreeze.FreezePopulation) and their TOAST tables, so
// freeze-each-past-threshold judges no relation the freeze leaves alone by design. A temporary
// table belongs to its session, and the freeze never vacuums one: read past R1's threshold with no
// freeze line, it fails no rule. The first control is an ordinary table read the same way, which
// fails freeze-each-past-threshold, so the rule can fail on a relation the read holds; the second
// is that pg_class lists the temporary table to the session that reads the ages, so a read that
// leaves it out leaves it out by its population, not because it cannot see it.
func TestTheDailyAgesLeaveOutWhatTheFreezeNeverVacuums(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	db := storetest.Open(t)
	session, err := pgx.ConnectConfig(ctx, db.Pool.Config().ConnConfig)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close(context.Background()) })
	if _, err := session.Exec(ctx, `create temporary table upkeep_temporary (id int)`); err != nil {
		t.Fatalf("create the temporary table: %v", err)
	}
	if _, err := db.Pool.Exec(ctx, `create table public.upkeep_ordinary (id int)`); err != nil {
		t.Fatalf("create the ordinary table: %v", err)
	}
	const ordinary = "public.upkeep_ordinary"
	var temporary string
	if err := session.QueryRow(ctx, `select pg_catalog.format('%I.%I', n.nspname, c.relname)
		from pg_catalog.pg_class c join pg_catalog.pg_namespace n on n.oid = c.relnamespace
		where c.oid = 'pg_temp.upkeep_temporary'::regclass`).Scan(&temporary); err != nil {
		t.Fatal(err)
	}
	var listed bool
	if err := db.Pool.QueryRow(ctx, `select exists (select 1 from pg_catalog.pg_class c
		join pg_catalog.pg_namespace n on n.oid = c.relnamespace where pg_catalog.format('%I.%I', n.nspname, c.relname) = $1)`,
		temporary).Scan(&listed); err != nil || !listed {
		t.Fatalf("control: pg_class lists %s to another session: %t, %v", temporary, listed, err)
	}
	first := time.Date(2026, 12, 22, 6, 0, 0, 0, time.UTC)
	var readings []AgeReading
	for day := range 2 {
		for _, reading := range dailyAges(ctx, t, db.Pool) {
			reading.ReadAt = first.Add(time.Duration(day) * 24 * time.Hour)
			if reading.Relation == ordinary || reading.Relation == temporary {
				reading.Age = freezeThreshold + 2_000_000
			}
			readings = append(readings, reading)
		}
	}
	e := &evaluation{record: &Record{Ages: &Ages{Readings: readings}, ServerLines: &ServerLines{}}}
	e.freezes()
	failed := func(relation string) bool {
		return slices.ContainsFunc(e.failures, func(failure Failure) bool {
			return failure.Rule == "freeze-each-past-threshold" && strings.HasPrefix(failure.Detail, relation+"'s age ")
		})
	}
	if !failed(ordinary) {
		t.Fatalf("control: the ordinary table %s, read past R1's threshold with no freeze line, did not fail freeze-each-past-threshold: %+v",
			ordinary, e.failures)
	}
	if failed(temporary) {
		t.Errorf("freeze-each-past-threshold failed the temporary table %s, which the freeze never vacuums: %+v", temporary, e.failures)
	}
}
