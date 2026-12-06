package testdb

import (
	"context"
	"fmt"
	"os"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/testdbcost"
)

// writesTemplate is the template TestADroppedCloneRecordsEveryKindOfWrite clones: one table that
// holds one row, and one sequence.
var writesTemplate = []string{
	"create table kinds (id int primary key, note text)",
	"insert into kinds (id, note) values (1, 'one')",
	"create sequence kinds_sequence",
}

// writeKinds is each kind of write a test can make in its database: the one statement
// TestADroppedCloneRecordsEveryKindOfWrite plants in a clone of its own, and the attribute of that
// clone's drop span that must read above zero for it. The untouched clone takes no statement, and
// each of writeAttrs must read zero for it.
var writeKinds = []struct{ name, statement, attr string }{
	{"insert", "insert into kinds (id, note) values (2, 'two')", "tuples_inserted"},
	{"update", "update kinds set note = 'changed' where id = 1", "tuples_updated"},
	{"delete", "delete from kinds where id = 1", "tuples_deleted"},
	{"create table", "create table made_here (id int)", "tuples_inserted"},
	{"nextval", "select nextval('kinds_sequence')", "sequence_blocks"},
	{"untouched", "", ""},
}

// writeAttrs is every attribute readWrites records on a drop span that has read.
var writeAttrs = []string{"tuples_inserted", "tuples_updated", "tuples_deleted", "sequence_blocks", "backends_left"}

// execOn opens a pool on databaseURL, takes one connection (Ping), runs each of statements, and
// closes the pool, every connection of it, before it returns.
func execOn(ctx context.Context, databaseURL string, statements ...string) error {
	pool, err := pgxpool.New(ctx, databaseURL)
	if err != nil {
		return fmt.Errorf("open a pool: %w", err)
	}
	defer pool.Close()
	if err := pool.Ping(ctx); err != nil {
		return fmt.Errorf("connect: %w", err)
	}
	for _, statement := range statements {
		if _, err := pool.Exec(ctx, statement); err != nil {
			return fmt.Errorf("%s: %w", statement, err)
		}
	}
	return nil
}

// The drop of a clone a test used records what the clone took in writes (readWrites), and that
// read sees every kind of write a test can make: six clones of one template, each given one kind
// (an insert, an update, a delete, a table created, a nextval) or none, through Clone and its
// background drop. Each kind reads above zero in its counter, the untouched clone reads zero in
// all of them, and no clone's drop found a backend still attached. Every connection to a clone is
// closed before its test returns, so before its drop.
func TestADroppedCloneRecordsEveryKindOfWrite(t *testing.T) {
	// Not parallel: testdbcost.Divert moves the process's span lines into this test's directory with
	// t.Setenv, and copies them into the binary's record at the test's end.
	if os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Skip(SkipMessage)
	}
	dir := testdbcost.Divert(t)
	clones := make([]string, len(writeKinds))
	var fixture Template
	code := fixture.Main("legion_testdb_writes", func(ctx context.Context, dsn string) error {
		return execOn(ctx, dsn, writesTemplate...)
	}, func() int {
		for i, kind := range writeKinds {
			t.Run(kind.name, func(t *testing.T) {
				clone := fixture.Clone(t, "legion_testdb_writes")
				clones[i] = databaseOf(t, clone)
				var statements []string
				if kind.statement != "" {
					statements = []string{kind.statement}
				}
				if err := execOn(context.Background(), clone, statements...); err != nil {
					t.Fatalf("plant the %s in %s: %v", kind.name, clones[i], err)
				}
			})
		}
		return 0
	})
	if code != 0 {
		t.Fatalf("the template's Main returned %d, want 0", code)
	}
	lines := spanLines(t, dir)
	for i, kind := range writeKinds {
		_, attrs, ok := spanOf(lines, "drop", "testdb.Template", clones[i])
		if !ok {
			t.Errorf("no drop span of the %s clone %s among the %d lines written", kind.name, clones[i], len(lines))
			continue
		}
		t.Logf("the %s clone's drop span: %v", kind.name, attrs)
		if writes, found := attrs["writes"]; found {
			t.Errorf("the %s clone's drop did not read its writes: %v", kind.name, writes)
		}
		if attrs["backends_left"] != float64(0) {
			t.Errorf("the %s clone's drop span names backends_left = %v, want 0: a backend of the clone had not ended", kind.name, attrs["backends_left"])
		}
		if kind.attr == "" {
			for _, name := range writeAttrs {
				if attrs[name] != float64(0) {
					t.Errorf("the untouched clone's drop span names %s = %v, want 0", name, attrs[name])
				}
			}
			continue
		}
		if value, _ := attrs[kind.attr].(float64); value <= 0 {
			t.Errorf("the %s clone's drop span names %s = %v, want above 0: the read misses the %s", kind.name, kind.attr, attrs[kind.attr], kind.name)
		}
	}
}
