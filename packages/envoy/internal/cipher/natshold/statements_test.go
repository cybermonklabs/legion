package natshold_test

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/cipher/natshold"
)

var updateTodaysStatements = flag.Bool("update-todays-statements", false, "write testdata/todays-statements.txt")

type statements struct {
	mu   sync.Mutex
	sent []string
}

func (s *statements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sent = append(s.sent, strings.Join(strings.Fields(data.SQL), " "))
	return ctx
}

func (*statements) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

// TestTodaysRecordStaysAsItIs compares each statement of the stop of today's servers with the list that the same
// test wrote before the new servers had one: a broker of before shares the tables while a rollout runs.
func TestTodaysRecordStaysAsItIs(t *testing.T) {
	pool, schema := testPool(t)
	config := pool.Config()
	traced := &statements{}
	config.ConnConfig.Tracer = traced
	tracedPool, err := pgxpool.NewWithConfig(t.Context(), config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(tracedPool.Close)
	store := natshold.Store{Pool: tracedPool, Schema: schema}
	ctx := t.Context()
	at := time.Date(2026, 11, 20, 1, 2, 3, 4000, time.UTC)
	row := func(gen uint64, phase, holdID string) natshold.Row {
		return natshold.Row{Gen: gen, Phase: phase, HoldID: holdID, Reason: "r", UpdatedBy: "operator", SignedAt: at, Sig: "c2ln"}
	}
	restore := func(gen uint64, phase, holdID string) func() error {
		return func() error {
			_, err := store.Restore(ctx, row(gen, phase, holdID), natshold.RestoreJudge{
				Trust: func(*natshold.LogEntry) error { return nil },
				Admit: func([]natshold.LogEntry, []natshold.Record, natshold.Row) error { return nil },
			})
			return err
		}
	}
	move := func(from uint64, phase string) func() error {
		return func() error {
			_, err := store.Move(ctx, from, row(from+1, phase, "h-1"), func(natshold.Row, []natshold.LogEntry) error { return nil })
			return err
		}
	}
	put := func(kind, key string, gen uint64) func() error {
		return func() error {
			_, err := store.PutRecord(ctx, natshold.Record{HoldID: "h-1", Kind: kind, Key: key, Value: json.RawMessage(`{}`), Sig: "c2ln"}, gen,
				func(natshold.Deletion) bool { return false })
			return err
		}
	}
	remove := func(key string) func() error {
		return func() error {
			return store.DeleteCohort(ctx, "h-1", key, 1, "c2ln", func(*natshold.Record) error { return nil })
		}
	}
	var got strings.Builder
	for _, step := range []struct {
		name string
		call func() error
	}{
		{"the first row", restore(1, "released", "")},
		{"a move", move(1, "prepare")},
		{"a new record", put(natshold.KindCohort, "first", 0)},
		{"a record once more", put(natshold.KindDone, "hold", 0)},
		{"a record's next value", put(natshold.KindDone, "hold", 1)},
		{"a cohort's delete", remove("first")},
		{"the records", func() error { _, _, err := store.Records(ctx, "h-1", natshold.KindCohort); return err }},
		{"held", move(2, "held")},
		{"a cutover", func() error {
			_, err := store.PutCutover(ctx, natshold.Cutover{Family: "session", State: "done", HoldID: "h-1", WrittenBy: "operator", Sig: "c2ln"}, func(uint64) error { return nil })
			return err
		}},
		{"the cutovers", func() error { _, err := store.Cutovers(ctx); return err }},
		{"the row and its phase", func() error { _, err := store.RowSnapshot(ctx); return err }},
		{"the row at a sign-in", func() error { _, _, err := natshold.Read(ctx, tracedPool, schema); return err }},
		{"a second cohort", put(natshold.KindCohort, "second", 0)},
		{"released", move(3, "released")},
		{"a cohort's delete once released", remove("second")},
		{"no row", func() error { _, err := pool.Exec(ctx, `delete from nats_hold`); return err }},
		{"a lost row", restore(5, "held", "h-1")},
	} {
		traced.sent = nil
		if err := step.call(); err != nil {
			t.Fatalf("%s: %v", step.name, err)
		}
		got.WriteString("# " + step.name + "\n")
		for _, statement := range traced.sent {
			got.WriteString(strings.ReplaceAll(statement, pgx.Identifier{schema}.Sanitize(), "SCHEMA") + "\n")
		}
	}
	const golden = "testdata/todays-statements.txt"
	if *updateTodaysStatements {
		if err := os.WriteFile(golden, []byte(got.String()), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	want, err := os.ReadFile(golden)
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != string(want) {
		t.Errorf("the statements of today's stop are\n%s\nand they were\n%s", got.String(), want)
	}
}
