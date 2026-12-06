package store

import (
	"bytes"
	"context"
	"errors"
	"net/url"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func heldOutputOn(t *testing.T, dsn string) *HeldOutputStore {
	t.Helper()
	held, err := OpenHeldOutput(dsn)
	if err != nil {
		t.Fatalf("open the held output store: %v", err)
	}
	t.Cleanup(held.Close)
	return held
}

func requireHeldOutputStats(t *testing.T, held *HeldOutputStore, lines, size int64) {
	t.Helper()
	gotLines, gotSize, err := held.Stats(t.Context())
	if err != nil || gotLines != lines || gotSize != size {
		t.Fatalf("held output stats = %d lines, %d bytes, %v; want %d lines, %d bytes", gotLines, gotSize, err, lines, size)
	}
}

func reserveHeldOutputSequence(t *testing.T, held *HeldOutputStore) int64 {
	t.Helper()
	var sequence int64
	if err := held.pool.QueryRow(t.Context(), `select nextval(pg_get_serial_sequence('held_output_lines', 'seq')::regclass)`).Scan(&sequence); err != nil {
		t.Fatal(err)
	}
	return sequence
}

// The parent needs a handle before the child's project hold and migration. Even a DSN that asks
// pgxpool to warm connections must open no connection, ping nothing and run no schema statement.
func TestOpenHeldOutputDoesNotConnect(t *testing.T) {
	t.Parallel()
	held := heldOutputOn(t, "postgres://legion@"+testport.Refused(t)+
		"/held?sslmode=disable&pool_max_conns=16&pool_min_conns=2&pool_min_idle_conns=2")
	config := held.pool.Config()
	if config.MaxConns != 1 || config.MinConns != 0 || config.MinIdleConns != 0 {
		t.Fatalf("held output pool sizes = max %d, min %d, idle min %d; want 1, 0, 0", config.MaxConns, config.MinConns, config.MinIdleConns)
	}
	if got := held.pool.Stat().TotalConns(); got != 0 {
		t.Fatalf("the constructor opened %d connections, want none", got)
	}
}

func TestOpenHeldOutputRefusesAnInvalidDSNWithoutItsPassword(t *testing.T) {
	t.Parallel()
	password := "held-output-password"
	dsn := (&url.URL{Scheme: "postgres", User: url.UserPassword("legion", password), Host: "localhost", Path: "/held", RawQuery: "pool_max_conns=wrong"}).String()
	_, err := OpenHeldOutput(dsn)
	if err == nil {
		t.Fatal("the constructor accepted a DSN pgxpool cannot parse")
	}
	if bytes.Contains([]byte(err.Error()), []byte("held-output-password")) {
		t.Fatal("the constructor's error contains the DSN's password")
	}
}

// bytea keeps every byte, rather than applying the text codec's NUL and UTF-8 replacement. First
// leaves the row in place until Delete, and Delete names only that sequence, even when retried.
func TestHeldOutputRoundTripsExactBytesInSequence(t *testing.T) {
	t.Parallel()
	held := heldOutputOn(t, migratedStoreTemplate.Clone(t, "legion_held_output_test"))
	requireHeldOutputStats(t, held, 0, 0)
	if seq, line, ok, err := held.First(t.Context()); err != nil || ok || seq != 0 || line != nil {
		t.Fatalf("First on an empty store = %d, %q, %t, %v; want no row", seq, line, ok, err)
	}
	lines := [][]byte{
		[]byte("a line with its newline\n"),
		[]byte("a final line without a newline"),
		[]byte("a carriage return\r\n"),
		{'N', 0, 'U', 0, 'L', '\n'},
		{0xff, 0xfe, 0, '\n'},
		{},
		nil,
	}
	var size int64
	for _, line := range lines {
		if err := held.Append(t.Context(), line); err != nil {
			t.Fatalf("append %q: %v", line, err)
		}
		size += int64(len(line))
	}
	requireHeldOutputStats(t, held, int64(len(lines)), size)
	var previous int64
	for i, want := range lines {
		seq, got, ok, err := held.First(t.Context())
		if err != nil || !ok || seq <= previous || !bytes.Equal(got, want) {
			t.Fatalf("First for line %d = %d, %q, %t, %v; want sequence above %d and %q", i, seq, got, ok, err, previous, want)
		}
		againSeq, again, againOK, err := held.First(t.Context())
		if err != nil || !againOK || againSeq != seq || !bytes.Equal(again, want) {
			t.Fatalf("First consumed line %d: another First = %d, %q, %t, %v", i, againSeq, again, againOK, err)
		}
		if err := held.Delete(t.Context(), seq); err != nil {
			t.Fatalf("delete line %d: %v", i, err)
		}
		if err := held.Delete(t.Context(), seq); err != nil {
			t.Fatalf("retry deleting line %d: %v", i, err)
		}
		previous = seq
		size -= int64(len(want))
		requireHeldOutputStats(t, held, int64(len(lines)-i-1), size)
	}
	if _, _, ok, err := held.First(t.Context()); err != nil || ok {
		t.Fatalf("First after deleting every line = found %t, %v; want no row", ok, err)
	}
}

// A replacement parent gets the same committed rows and the next sequence, rather than a new
// in-memory queue. held_at deliberately runs opposite to insertion order: seq orders the drain.
func TestHeldOutputSurvivesRestartAndOrdersBySequence(t *testing.T) {
	t.Parallel()
	dsn := migratedStoreTemplate.Clone(t, "legion_held_output_restart_test")
	first := heldOutputOn(t, dsn)
	for _, line := range []string{"first\n", "second\x00"} {
		if err := first.Append(t.Context(), []byte(line)); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := first.pool.Exec(t.Context(), `update held_output_lines set held_at = '2000-01-01'::timestamptz - seq * interval '1 second'`); err != nil {
		t.Fatal(err)
	}
	first.Close()
	reopened := heldOutputOn(t, dsn)
	if err := reopened.Append(t.Context(), []byte("third")); err != nil {
		t.Fatal(err)
	}
	requireHeldOutputStats(t, reopened, 3, int64(len("first\nsecond\x00third")))
	var previous int64
	for _, want := range []string{"first\n", "second\x00", "third"} {
		seq, line, ok, err := reopened.First(t.Context())
		if err != nil || !ok || seq <= previous || !bytes.Equal(line, []byte(want)) {
			t.Fatalf("First after restart = %d, %q, %t, %v; want sequence above %d and %q", seq, line, ok, err, previous, want)
		}
		if err := reopened.Delete(t.Context(), seq); err != nil {
			t.Fatal(err)
		}
		previous = seq
	}
	requireHeldOutputStats(t, reopened, 0, 0)
}

// A first boot has no table until the child migrates after its project hold. Every operation
// returns PostgreSQL's refusal, never an empty queue or a bypass. The same handle works once the
// ordinary migration has run, so the gate can retry all these errors without reopening it.
func TestHeldOutputWaitsForTheChildMigration(t *testing.T) {
	t.Parallel()
	child := emptyStore(t)
	held := heldOutputOn(t, child.Pool().Config().ConnString())
	var pending int64
	for _, operation := range []struct {
		name string
		run  func() error
	}{
		{"Stats", func() error { _, _, err := held.Stats(t.Context()); return err }},
		{"Append", func() error { return held.Append(t.Context(), []byte("held\n")) }},
		{"AppendOnce", func() error { return held.AppendOnce(t.Context(), &pending, []byte("held\n")) }},
		{"First", func() error { _, _, _, err := held.First(t.Context()); return err }},
		{"Next first", func() error { _, _, _, err := held.Next(t.Context(), 0, 0); return err }},
		{"Next written", func() error { _, _, _, err := held.Next(t.Context(), 1, 0); return err }},
		{"Next decided", func() error { _, _, _, err := held.Next(t.Context(), 1, 2); return err }},
		{"Delete", func() error { return held.Delete(t.Context(), 1) }},
	} {
		var refused *pgconn.PgError
		if err := operation.run(); !errors.As(err, &refused) || refused.Code != "42P01" {
			t.Fatalf("%s before the child migrates = %v; want undefined table (42P01)", operation.name, err)
		}
	}
	if pending != 0 {
		t.Fatalf("an append before the table exists reserved sequence %d, want none", pending)
	}
	if _, err := child.Migrate(t.Context()); err != nil {
		t.Fatalf("the child's normal migration: %v", err)
	}
	if err := held.Append(t.Context(), []byte("held\n")); err != nil {
		t.Fatalf("retry the append after the child migrates: %v", err)
	}
	requireHeldOutputStats(t, held, 1, 5)
	seq, line, ok, err := held.First(t.Context())
	if err != nil || !ok || !bytes.Equal(line, []byte("held\n")) {
		t.Fatalf("First after the child migrates = %d, %q, %t, %v", seq, line, ok, err)
	}
	if err := held.Delete(t.Context(), seq); err != nil {
		t.Fatal(err)
	}
}

// A retry keeps its sequence, whether the previous caller received the reply or not. It inserts
// nothing twice and consumes no new sequence, so the gate's cached line and byte counts stay true.
func TestHeldOutputAppendOnceRetriesTheSameSequence(t *testing.T) {
	t.Parallel()
	held := heldOutputOn(t, migratedStoreTemplate.Clone(t, "legion_held_output_once_test"))
	line := []byte{'r', 0, 0xff, '\n'}
	var pending int64
	if err := held.AppendOnce(t.Context(), &pending, line); err != nil {
		t.Fatal(err)
	}
	reserved := pending
	if reserved <= 0 {
		t.Fatalf("AppendOnce reserved sequence %d, want a positive sequence", reserved)
	}
	for range 3 {
		if err := held.AppendOnce(t.Context(), &pending, line); err != nil {
			t.Fatalf("retry the reserved sequence: %v", err)
		}
		if pending != reserved {
			t.Fatalf("a retry changed pending sequence %d to %d", reserved, pending)
		}
		requireHeldOutputStats(t, held, 1, int64(len(line)))
	}
	seq, got, ok, err := held.First(t.Context())
	if err != nil || !ok || seq != reserved || !bytes.Equal(got, line) {
		t.Fatalf("First after retries = %d, %q, %t, %v; want sequence %d and %q", seq, got, ok, err, reserved, line)
	}
	if err := held.Append(t.Context(), []byte("next")); err != nil {
		t.Fatal(err)
	}
	if err := held.Delete(t.Context(), reserved); err != nil {
		t.Fatal(err)
	}
	if seq, got, ok, err := held.First(t.Context()); err != nil || !ok || seq != reserved+1 || !bytes.Equal(got, []byte("next")) {
		t.Fatalf("the next line = %d, %q, %t, %v; want sequence %d: retries must reserve no sequence", seq, got, ok, err, reserved+1)
	}
}

func TestHeldOutputAppendOnceKeepsItsReservationWhenTheInsertIsRefused(t *testing.T) {
	t.Parallel()
	held := heldOutputOn(t, migratedStoreTemplate.Clone(t, "legion_held_output_refused_insert_test"))
	if _, err := held.pool.Exec(t.Context(), `alter table held_output_lines
		add constraint refuse_held_output_insert check (false) not valid`); err != nil {
		t.Fatal(err)
	}
	var pending int64
	line := []byte("retry the reserved line\x00\n")
	var refused *pgconn.PgError
	if err := held.AppendOnce(t.Context(), &pending, line); !errors.As(err, &refused) || refused.Code != "23514" {
		t.Fatalf("the refused append = %v, want a check violation (23514)", err)
	}
	reserved := pending
	if reserved <= 0 {
		t.Fatalf("the refused INSERT kept sequence %d, want the reservation made before it", reserved)
	}
	requireHeldOutputStats(t, held, 0, 0)
	if _, err := held.pool.Exec(t.Context(), `alter table held_output_lines drop constraint refuse_held_output_insert`); err != nil {
		t.Fatal(err)
	}
	if err := held.AppendOnce(t.Context(), &pending, line); err != nil {
		t.Fatalf("retry after the INSERT refusal clears: %v", err)
	}
	if pending != reserved {
		t.Fatalf("the retry changed reserved sequence %d to %d", reserved, pending)
	}
	seq, got, ok, err := held.First(t.Context())
	if err != nil || !ok || seq != reserved || !bytes.Equal(got, line) {
		t.Fatalf("the line after retry = %d, %q, %t, %v; want sequence %d and %q", seq, got, ok, err, reserved, line)
	}
	requireHeldOutputStats(t, held, 1, int64(len(line)))
}

// Seed a reserved sequence and its committed INSERT through SQL: this is the database state when
// an append committed but its caller lost the reply and kept the sequence for retry. A replacement
// connection inserts nothing twice and leaves the committed bytes and timestamp untouched.
func TestHeldOutputAppendOnceRetriesAnAlreadyCommittedSequence(t *testing.T) {
	t.Parallel()
	dsn := migratedStoreTemplate.Clone(t, "legion_held_output_lost_reply_test")
	seed := heldOutputOn(t, dsn)
	var pending int64
	if err := seed.pool.QueryRow(t.Context(), `select nextval(pg_get_serial_sequence('held_output_lines', 'seq')::regclass)`).Scan(&pending); err != nil {
		t.Fatal(err)
	}
	reserved := pending
	line := []byte{'k', 0, 0xfe, '\n'}
	if _, err := seed.pool.Exec(t.Context(), `insert into held_output_lines (seq, held_at, line)
		values ($1, '2000-01-01T00:00:00Z'::timestamptz, $2)`, pending, line); err != nil {
		t.Fatal(err)
	}
	seed.Close()
	reopened := heldOutputOn(t, dsn)
	if err := reopened.AppendOnce(t.Context(), &pending, line); err != nil {
		t.Fatalf("retry the committed sequence over a replacement connection: %v", err)
	}
	if pending != reserved {
		t.Fatalf("the retry changed reserved sequence %d to %d", reserved, pending)
	}
	requireHeldOutputStats(t, reopened, 1, int64(len(line)))
	seq, got, ok, err := reopened.First(t.Context())
	if err != nil || !ok || seq != reserved || !bytes.Equal(got, line) {
		t.Fatalf("the line after a committed-sequence retry = %d, %q, %t, %v; want sequence %d and %q", seq, got, ok, err, reserved, line)
	}
	var sameTime bool
	if err := reopened.pool.QueryRow(t.Context(), `select held_at = '2000-01-01T00:00:00Z'::timestamptz
		from held_output_lines where seq = $1`, reserved).Scan(&sameTime); err != nil || !sameTime {
		t.Fatalf("the retry kept the committed timestamp = %t, %v; want true", sameTime, err)
	}
}

// The row Next returns remains committed until the gate emits it and names it as written.
// Retirement and the next read share a statement snapshot, so both retired IDs must be excluded
// explicitly or a normal FIFO drain would return the written row again.
func TestHeldOutputNextRetiresBothIDsAndKeepsTheOldestLine(t *testing.T) {
	t.Parallel()
	held := heldOutputOn(t, migratedStoreTemplate.Clone(t, "legion_held_output_next_test"))
	lines := [][]byte{[]byte("oldest\x00\n"), []byte("written\n"), []byte("decided\n"), []byte("last")}
	sequences := make([]int64, len(lines))
	for i, line := range lines {
		if err := held.AppendOnce(t.Context(), &sequences[i], line); err != nil {
			t.Fatal(err)
		}
	}
	seq, line, ok, err := held.Next(t.Context(), 0, 0)
	if err != nil || !ok || seq != sequences[0] || !bytes.Equal(line, lines[0]) {
		t.Fatalf("Next with no IDs = %d, %q, %t, %v; want the oldest line", seq, line, ok, err)
	}
	requireHeldOutputStats(t, held, 4, int64(len(lines[0])+len(lines[1])+len(lines[2])+len(lines[3])))
	for range 2 {
		seq, line, ok, err = held.Next(t.Context(), sequences[1], sequences[2])
		if err != nil || !ok || seq != sequences[0] || !bytes.Equal(line, lines[0]) {
			t.Fatalf("Next retiring both IDs = %d, %q, %t, %v; want the oldest remaining line", seq, line, ok, err)
		}
		requireHeldOutputStats(t, held, 2, int64(len(lines[0])+len(lines[3])))
	}
	seq, line, ok, err = held.Next(t.Context(), sequences[0], 0)
	if err != nil || !ok || seq != sequences[3] || !bytes.Equal(line, lines[3]) {
		t.Fatalf("Next after emitting the oldest = %d, %q, %t, %v; want the last line", seq, line, ok, err)
	}
	requireHeldOutputStats(t, held, 1, int64(len(lines[3])))
	if first, got, found, err := held.First(t.Context()); err != nil || !found || first != seq || !bytes.Equal(got, line) {
		t.Fatalf("Next consumed the returned line: First = %d, %q, %t, %v", first, got, found, err)
	}
	for range 2 {
		seq, line, ok, err = held.Next(t.Context(), sequences[3], 0)
		if err != nil || ok || seq != 0 || line != nil {
			t.Fatalf("Next retiring the final line = %d, %q, %t, %v; want no row", seq, line, ok, err)
		}
		requireHeldOutputStats(t, held, 0, 0)
	}
}

// An append that never committed needs an empty receipt to fence its sequence, but that receipt
// is retired before Next returns and cannot displace the oldest line or become an output line.
func TestHeldOutputNextRetiresAnAbsentDecidedReceipt(t *testing.T) {
	t.Parallel()
	held := heldOutputOn(t, migratedStoreTemplate.Clone(t, "legion_held_output_next_receipt_test"))
	var first, last int64
	if err := held.AppendOnce(t.Context(), &first, []byte("first")); err != nil {
		t.Fatal(err)
	}
	decided := reserveHeldOutputSequence(t, held)
	if err := held.AppendOnce(t.Context(), &last, []byte("last")); err != nil {
		t.Fatal(err)
	}
	seq, line, ok, err := held.Next(t.Context(), 0, decided)
	if err != nil || !ok || seq != first || !bytes.Equal(line, []byte("first")) {
		t.Fatalf("Next with an absent decided sequence = %d, %q, %t, %v; want the first line", seq, line, ok, err)
	}
	requireHeldOutputStats(t, held, 2, 9)
	seq, line, ok, err = held.Next(t.Context(), first, decided)
	if err != nil || !ok || seq != last || !bytes.Equal(line, []byte("last")) {
		t.Fatalf("retry retiring the decided sequence = %d, %q, %t, %v; want the last line", seq, line, ok, err)
	}
	requireHeldOutputStats(t, held, 1, 4)
	if seq, line, ok, err := held.Next(t.Context(), last, last); err != nil || ok || seq != 0 || line != nil {
		t.Fatalf("Next with overlapping written and decided IDs = %d, %q, %t, %v; want no row", seq, line, ok, err)
	}
	if seq, line, ok, err := held.Next(t.Context(), 0, decided); err != nil || ok || seq != 0 || line != nil {
		t.Fatalf("Next retiring an absent receipt from an empty queue = %d, %q, %t, %v; want no row", seq, line, ok, err)
	}
	requireHeldOutputStats(t, held, 0, 0)
}

// A plain DELETE could miss an INSERT that has not committed. The receipt conflicts on the
// reserved primary key and waits for that INSERT to commit or roll back; the DELETE then takes
// a fresh snapshot. Observe the actual database lock wait before ending the original transaction.
func TestHeldOutputNextFencesAnUnfinishedDecidedInsert(t *testing.T) {
	t.Parallel()
	for _, commit := range []bool{true, false} {
		name := "original rolls back"
		if commit {
			name = "original commits"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			dsn := migratedStoreTemplate.Clone(t, "legion_held_output_next_fence_test")
			held := heldOutputOn(t, dsn)
			var first, last int64
			if err := held.AppendOnce(t.Context(), &first, []byte("first")); err != nil {
				t.Fatal(err)
			}
			decided := reserveHeldOutputSequence(t, held)
			if err := held.AppendOnce(t.Context(), &last, []byte("last")); err != nil {
				t.Fatal(err)
			}
			writer := heldOutputOn(t, dsn)
			tx, err := writer.pool.Begin(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(context.Background()) }()
			if _, err := tx.Exec(t.Context(), insertHeldOutputLine, decided, []byte("unknown outcome\n")); err != nil {
				t.Fatal(err)
			}
			observer := heldOutputOn(t, dsn)
			type answer struct {
				seq  int64
				line []byte
				ok   bool
				err  error
			}
			done := make(chan answer, 1)
			ctx := testwait.Context(t)
			go func() {
				seq, line, ok, err := held.Next(ctx, 0, decided)
				done <- answer{seq, line, ok, err}
			}()
			testwait.Eventually(t, "the decided receipt waits for the original INSERT", func() bool {
				var waiting bool
				err := observer.pool.QueryRow(t.Context(), `select exists (
					select 1 from pg_stat_activity where datname = current_database()
					and wait_event_type = 'Lock' and query like '%insert into held_output_lines%')`).Scan(&waiting)
				if err != nil {
					t.Fatal(err)
				}
				return waiting
			})
			select {
			case got := <-done:
				t.Fatalf("Next answered before the original INSERT ended: %+v", got)
			default:
			}
			if commit {
				err = tx.Commit(t.Context())
			} else {
				err = tx.Rollback(t.Context())
			}
			if err != nil {
				t.Fatal(err)
			}
			got := testwait.Receive(t, "Next retires the decided sequence after its original INSERT ends", done)
			if got.err != nil || !got.ok || got.seq != first || !bytes.Equal(got.line, []byte("first")) {
				t.Fatalf("Next after the original INSERT ended = %+v; want the oldest committed line", got)
			}
			requireHeldOutputStats(t, held, 2, 9)
			if seq, line, ok, err := held.Next(t.Context(), first, 0); err != nil || !ok || seq != last || !bytes.Equal(line, []byte("last")) {
				t.Fatalf("the fenced INSERT survived retirement: Next = %d, %q, %t, %v; want the last line", seq, line, ok, err)
			}
		})
	}
}

func TestHeldOutputNextRetriesFenceAndRetirementErrors(t *testing.T) {
	t.Parallel()
	held := heldOutputOn(t, migratedStoreTemplate.Clone(t, "legion_held_output_next_retry_test"))
	var written, remaining int64
	if err := held.AppendOnce(t.Context(), &written, []byte("written")); err != nil {
		t.Fatal(err)
	}
	if err := held.AppendOnce(t.Context(), &remaining, []byte("remaining")); err != nil {
		t.Fatal(err)
	}
	decided := reserveHeldOutputSequence(t, held)
	if _, err := held.pool.Exec(t.Context(), `alter table held_output_lines
		add constraint refuse_empty_receipt check (octet_length(line) > 0) not valid`); err != nil {
		t.Fatal(err)
	}
	var refused *pgconn.PgError
	if _, _, _, err := held.Next(t.Context(), written, decided); !errors.As(err, &refused) || refused.Code != "23514" {
		t.Fatalf("Next with a refused fence = %v, want a check violation (23514)", err)
	}
	requireHeldOutputStats(t, held, 2, 16)
	if _, err := held.pool.Exec(t.Context(), `alter table held_output_lines drop constraint refuse_empty_receipt;
		create function refuse_held_output_retirement() returns trigger language plpgsql as $$
		begin raise exception 'held output retirement refused'; end; $$;
		create trigger refuse_held_output_retirement before delete on held_output_lines
		for each row execute function refuse_held_output_retirement()`); err != nil {
		t.Fatal(err)
	}
	for _, pending := range []int64{0, decided, decided} {
		refused = nil
		if _, _, _, err := held.Next(t.Context(), written, pending); !errors.As(err, &refused) || refused.Code != "P0001" {
			t.Fatalf("Next with a refused retirement = %v, want the trigger's refusal (P0001)", err)
		}
		lines := int64(2)
		if pending != 0 {
			lines++
		}
		requireHeldOutputStats(t, held, lines, 16)
		if seq, line, ok, err := held.First(t.Context()); err != nil || !ok || seq != written || !bytes.Equal(line, []byte("written")) {
			t.Fatalf("a refused retirement changed the written line: First = %d, %q, %t, %v", seq, line, ok, err)
		}
	}
	if _, err := held.pool.Exec(t.Context(), `drop trigger refuse_held_output_retirement on held_output_lines`); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		seq, line, ok, err := held.Next(t.Context(), written, decided)
		if err != nil || !ok || seq != remaining || !bytes.Equal(line, []byte("remaining")) {
			t.Fatalf("retry Next after the refusal clears = %d, %q, %t, %v; want the remaining line", seq, line, ok, err)
		}
		requireHeldOutputStats(t, held, 1, 9)
	}
}

// A reset is returned to the gate for retry. The next call dials again, and a committed line is
// still there when that connection is replaced, as it is after the database restarts.
func TestHeldOutputRecoversAfterAConnectionFailure(t *testing.T) {
	t.Parallel()
	dsn := migratedStoreTemplate.Clone(t, "legion_held_output_reconnect_test")
	outage := testdb.Outage(t, dsn, testdb.Reset)
	held := heldOutputOn(t, outage.DSN)
	if err := held.Append(t.Context(), []byte("retry\x00\n")); err == nil {
		t.Fatal("the append over a reset connection succeeded")
	}
	if err := held.Append(t.Context(), []byte("retry\x00\n")); err != nil {
		t.Fatalf("retry on a fresh connection: %v", err)
	}
	var pid uint32
	if err := held.pool.QueryRow(t.Context(), `select pg_backend_pid()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	admin := heldOutputOn(t, dsn)
	if _, err := admin.pool.Exec(t.Context(), `select pg_terminate_backend($1, 5000)`, pid); err != nil {
		t.Fatalf("close the held store's backend: %v", err)
	}
	testwait.Eventually(t, "the held store reconnects after its backend closes", func() bool {
		lines, size, err := held.Stats(t.Context())
		return err == nil && lines == 1 && size == int64(len("retry\x00\n"))
	})
}

// Each method must finish when its caller ends, both while the single connection is in use and
// while the database stops answering. No method retries on a context the caller cannot cancel.
func TestHeldOutputOperationsRespectTheCallerContext(t *testing.T) {
	t.Parallel()
	for _, unavailable := range []string{"pool busy", "database silent"} {
		t.Run(unavailable, func(t *testing.T) {
			t.Parallel()
			dsn := migratedStoreTemplate.Clone(t, "legion_held_output_context_test")
			outage := testdb.Outage(t, dsn)
			held := heldOutputOn(t, outage.DSN)
			if err := held.Append(t.Context(), []byte("kept\n")); err != nil {
				t.Fatal(err)
			}
			if unavailable == "pool busy" {
				conn, err := held.pool.Acquire(t.Context())
				if err != nil {
					t.Fatal(err)
				}
				defer conn.Release()
			} else {
				outage.Silence()
			}
			for _, operation := range []struct {
				name string
				run  func(context.Context) error
			}{
				{"Stats", func(ctx context.Context) error { _, _, err := held.Stats(ctx); return err }},
				{"Append", func(ctx context.Context) error { return held.Append(ctx, []byte("waiting\n")) }},
				{"AppendOnce", func(ctx context.Context) error {
					var sequence int64
					return held.AppendOnce(ctx, &sequence, []byte("waiting\n"))
				}},
				{"AppendOnce reserved", func(ctx context.Context) error {
					sequence := int64(1)
					return held.AppendOnce(ctx, &sequence, []byte("waiting\n"))
				}},
				{"First", func(ctx context.Context) error { _, _, _, err := held.First(ctx); return err }},
				{"Next first", func(ctx context.Context) error { _, _, _, err := held.Next(ctx, 0, 0); return err }},
				{"Next written", func(ctx context.Context) error { _, _, _, err := held.Next(ctx, 1, 0); return err }},
				{"Next decided", func(ctx context.Context) error { _, _, _, err := held.Next(ctx, 1, 2); return err }},
				{"Delete", func(ctx context.Context) error { return held.Delete(ctx, 1) }},
			} {
				ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
				done := make(chan error, 1)
				go func() { done <- operation.run(ctx) }()
				err := testwait.Receive(t, operation.name+" returns at its caller's deadline", done)
				cancel()
				if !errors.Is(err, context.DeadlineExceeded) {
					t.Fatalf("%s with %s = %v; want context.DeadlineExceeded", operation.name, unavailable, err)
				}
			}
		})
	}
}

// The DSN may name a pool size of its own, but this parent-only queue always keeps one connection.
func TestHeldOutputPoolStaysSmallOnTheRealDatabase(t *testing.T) {
	t.Parallel()
	dsn, err := url.Parse(migratedStoreTemplate.Clone(t, "legion_held_output_pool_test"))
	if err != nil {
		t.Fatal("the cloned database's DSN does not parse")
	}
	query := dsn.Query()
	query.Set("pool_max_conns", "16")
	dsn.RawQuery = query.Encode()
	held := heldOutputOn(t, dsn.String())
	requireHeldOutputStats(t, held, 0, 0)
	if config := held.pool.Config(); config.MaxConns != 1 {
		t.Fatalf("held output max connections = %d, want one", config.MaxConns)
	}
}
