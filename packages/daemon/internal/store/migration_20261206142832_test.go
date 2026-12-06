package store

import (
	"bytes"
	"slices"
	"strings"
	"testing"
)

const heldOutputVersion = 20261206142832

// The normal child migration is the only schema writer. Its exact three columns retain raw
// bytes, and the sequence, rather than held_at, is the stable primary key across parent restarts.
func TestHeldOutputMigrationCreatesTheDurableByteQueue(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	child := emptyStore(t)
	migrateThrough(t, child, heldOutputVersion-1)
	const columns = `select column_name::text from information_schema.columns
		where table_schema = current_schema() and table_name = 'held_output_lines' order by ordinal_position`
	if before := rowsAsText(t, child, columns); len(before) != 0 {
		t.Fatalf("held output columns before the migration = %q, want none", before)
	}
	if _, err := child.Migrate(ctx); err != nil {
		t.Fatalf("the child's normal migration: %v", err)
	}
	if got := rowsAsText(t, child, columns); !slices.Equal(got, []string{"seq", "held_at", "line"}) {
		t.Fatalf("held output columns = %q, want seq, held_at and line alone", got)
	}
	if got := columnShape(t, child, "held_output_lines", "seq"); !strings.HasPrefix(got, "bigint nullable=NO default=nextval(") {
		t.Fatalf("held output sequence shape = %q, want a non-null bigserial", got)
	}
	if got := columnShape(t, child, "held_output_lines", "held_at"); got != "timestamp with time zone nullable=NO default=" {
		t.Fatalf("held output time shape = %q, want a non-null timestamptz with no default", got)
	}
	if got := columnShape(t, child, "held_output_lines", "line"); got != "bytea nullable=NO default=" {
		t.Fatalf("held output line shape = %q, want non-null bytea with no default", got)
	}
	const primary = `select pg_get_constraintdef(oid) from pg_constraint
		where conrelid = 'held_output_lines'::regclass and contype = 'p'`
	if got := rowsAsText(t, child, primary); !slices.Equal(got, []string{"PRIMARY KEY (seq)"}) {
		t.Fatalf("held output primary key = %q, want seq alone", got)
	}
	held := heldOutputOn(t, child.Pool().Config().ConnString())
	line := []byte{'k', 0, 0xff, '\n'}
	if err := held.Append(ctx, line); err != nil {
		t.Fatal(err)
	}
	var stamped bool
	if err := child.Pool().QueryRow(ctx, `select held_at <= statement_timestamp() and isfinite(held_at) from held_output_lines`).Scan(&stamped); err != nil || !stamped {
		t.Fatalf("the append has a finite database timestamp = %t, %v; want true", stamped, err)
	}
	for _, statement := range []string{
		`insert into held_output_lines (line) values (''::bytea)`,
		`insert into held_output_lines (held_at) values (statement_timestamp())`,
		`insert into held_output_lines (seq, held_at, line) select seq, held_at, line from held_output_lines`,
	} {
		if _, err := child.Pool().Exec(ctx, statement); err == nil {
			t.Fatalf("the held output table accepted an invalid row: %s", statement)
		}
	}
	if got := timesRecorded(t, child, heldOutputVersion); got != 1 {
		t.Fatalf("held output migration rows = %d, want one", got)
	}
	if applied, err := child.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("another child migration = %d applied, %v; want none", applied, err)
	}
	_, got, ok, err := held.First(ctx)
	if err != nil || !ok || !bytes.Equal(got, line) {
		t.Fatalf("held bytes after another migration = %q, %t, %v; want %q", got, ok, err, line)
	}
}

// The additive table has no rollback statement: the preceding image ignores it. Keeping its
// schema_version row prevents a roll forward from recreating it, and keeps every committed line
// available to the replacement output parent after its first privacy read.
func TestHeldOutputMigrationKeepsCommittedLinesAcrossAnImageRollback(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	child := migratedStore(t)
	dsn := child.Pool().Config().ConnString()
	held := heldOutputOn(t, dsn)
	if err := held.Append(ctx, []byte("kept over rollback\x00\n")); err != nil {
		t.Fatal(err)
	}
	seq, _, ok, err := held.First(ctx)
	if err != nil || !ok {
		t.Fatalf("read the committed line: %t, %v", ok, err)
	}
	held.Close()
	child.Close()
	// The earlier image reads neither this table nor its rows, so its way back runs no SQL.
	rolledForward, err := Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(rolledForward.Close)
	if applied, err := rolledForward.Migrate(ctx); err != nil || applied != 0 {
		t.Fatalf("roll forward = %d applied, %v; want the held queue left in place", applied, err)
	}
	reopened := heldOutputOn(t, dsn)
	gotSeq, line, ok, err := reopened.First(ctx)
	if err != nil || !ok || gotSeq != seq || !bytes.Equal(line, []byte("kept over rollback\x00\n")) {
		t.Fatalf("held line after roll forward = %d, %q, %t, %v; want sequence %d and the original bytes", gotSeq, line, ok, err, seq)
	}
	if got := timesRecorded(t, rolledForward, heldOutputVersion); got != 1 {
		t.Fatalf("held output version rows after roll forward = %d, want one", got)
	}
}
