package pgrelay

import (
	"context"
	"errors"
	"net/url"
	"os"
	"slices"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

func TestSuppressingOneRowsAnswerKeepsTheBackendUsable(t *testing.T) {
	t.Parallel()
	raw := os.Getenv("BROKER_TEST_DATABASE_URL")
	if raw == "" {
		t.Fatal("BROKER_TEST_DATABASE_URL is required for the actual PostgreSQL protocol proof")
	}
	dsn := testdb.DatabaseOn(t, raw, "", "broker_relay_rows")
	server, err := url.Parse(dsn)
	if err != nil {
		t.Fatal("test database URL does not parse")
	}
	relay := Start(t, server.Host)
	through, err := relay.URL(dsn)
	if err != nil {
		t.Fatal(err)
	}
	ctx := testwait.Context(t)
	conn, err := pgx.Connect(ctx, through)
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close(context.Background())
	pid := conn.PgConn().PID()
	tx, err := conn.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cut, err := relay.ArmAfterCommits(pid, NextDataRows, 1)
	if err != nil {
		t.Fatal(err)
	}
	var value int
	if err := tx.QueryRow(ctx, "select 1").Scan(&value); err != nil || value != 1 {
		t.Fatalf("pre-commit row=%d,%v", value, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatalf("fault dropped the commit, not its later row: %v", err)
	}
	if err := conn.QueryRow(ctx, "select 2").Scan(&value); !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("suppressed QueryRow error=%v, want pgx.ErrNoRows", err)
	}
	if got := testwait.Receive(t, "the relay's one-response DataRow suppression", cut); got.PID != pid || got.Kind != NextDataRows || got.Dropped == 0 {
		t.Fatalf("suppression=%+v", got)
	}
	if conn.IsClosed() {
		t.Fatal("pgx or the relay closed the backend; disposal control would be masked")
	}
	var after uint32
	if err := conn.QueryRow(ctx, "select pg_backend_pid()").Scan(&after); err != nil || after != pid {
		t.Fatalf("backend after suppression=%d,%v; want original usable PID %d", after, err, pid)
	}
	if err := conn.QueryRow(ctx, "select 3").Scan(&value); err != nil || value != 3 {
		t.Fatalf("one-shot fault affected a later row=%d,%v", value, err)
	}
}

func TestStatementCutSuppressesOnlyTheMatchingRows(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		mode pgx.QueryExecMode
	}{
		{"cached", pgx.QueryExecModeCacheStatement},
		{"extended", pgx.QueryExecModeExec},
		{"simple", pgx.QueryExecModeSimpleProtocol},
	} {
		t.Run(tc.name, func(t *testing.T) {
			relay, conn, _ := captureDatabase(t)
			ctx := testwait.Context(t)
			pid := conn.PgConn().PID()
			const selected = "select value from generate_series(1, 3) as series(value)"
			cut, err := relay.ArmOnStatement(pid, NextDataRows, func(sql string) bool { return sql == selected })
			if err != nil {
				t.Fatal(err)
			}
			var backend uint32
			var value int
			if err := conn.QueryRow(ctx, "select pg_backend_pid(), 11", tc.mode).Scan(&backend, &value); err != nil || backend != pid || value != 11 {
				t.Fatalf("earlier row=%d,%d,%v; want backend %d and value 11", backend, value, err, pid)
			}
			rows, err := conn.Query(ctx, selected, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			values, err := pgx.CollectRows(rows, pgx.RowTo[int])
			if err != nil || len(values) != 0 || rows.CommandTag().String() != "SELECT 3" {
				t.Fatalf("selected response rows=%v, tag=%q, error=%v; want no rows and SELECT 3", values, rows.CommandTag(), err)
			}
			if got := testwait.Receive(t, "the matching statement's DataRow suppression", cut); got.PID != pid || got.Kind != NextDataRows || got.Dropped == 0 {
				t.Fatalf("statement cut=%+v", got)
			}
			if conn.IsClosed() || conn.PgConn().TxStatus() != 'I' {
				t.Fatal("selected response did not leave an open, ready connection")
			}
			if err := conn.QueryRow(ctx, "select pg_backend_pid(), 33", tc.mode).Scan(&backend, &value); err != nil || backend != pid || value != 33 {
				t.Fatalf("later row=%d,%d,%v; want backend %d and value 33", backend, value, err, pid)
			}
			rows, err = conn.Query(ctx, selected, tc.mode)
			if err != nil {
				t.Fatal(err)
			}
			values, err = pgx.CollectRows(rows, pgx.RowTo[int])
			if err != nil || !slices.Equal(values, []int{1, 2, 3}) {
				t.Fatalf("repeated matching statement rows=%v,%v; cut must be one-shot", values, err)
			}
			// Re-arm after preparation to cover cached Execute as well as Parse.
			cut, err = relay.ArmOnStatement(pid, NextDataRows, func(sql string) bool { return sql == selected })
			if err != nil {
				t.Fatal(err)
			}
			if err := conn.QueryRow(ctx, selected, tc.mode).Scan(&value); !errors.Is(err, pgx.ErrNoRows) {
				t.Fatalf("selected QueryRow.Scan error=%v; want pgx.ErrNoRows", err)
			}
			testwait.Receive(t, "the cached statement's DataRow suppression", cut)
			if err := conn.QueryRow(ctx, "select pg_backend_pid()", tc.mode).Scan(&backend); err != nil || backend != pid {
				t.Fatalf("backend after QueryRow suppression=%d,%v; want original backend %d", backend, err, pid)
			}
		})
	}
}

func TestNonmatchingStatementsNeverFireTheCut(t *testing.T) {
	t.Parallel()
	relay, conn, _ := captureDatabase(t)
	ctx := testwait.Context(t)
	pid := conn.PgConn().PID()
	cut, err := relay.ArmOnStatement(pid, NextDataRows, func(sql string) bool { return sql == "select 99" })
	if err != nil {
		t.Fatal(err)
	}
	for _, mode := range []pgx.QueryExecMode{pgx.QueryExecModeCacheStatement, pgx.QueryExecModeExec, pgx.QueryExecModeSimpleProtocol} {
		var backend uint32
		var value int
		if err := conn.QueryRow(ctx, "select pg_backend_pid(), 7", mode).Scan(&backend, &value); err != nil || backend != pid || value != 7 {
			t.Fatalf("nonmatching row=%d,%d,%v; want backend %d and value 7", backend, value, err, pid)
		}
	}
	if _, err := relay.Arm(pid, NextDataRows); err == nil {
		t.Fatal("nonmatching statements consumed the pending cut")
	}
	select {
	case got := <-cut:
		t.Fatalf("nonmatching statement fired the cut: %+v", got)
	default:
	}
	if conn.IsClosed() || conn.PgConn().TxStatus() != 'I' {
		t.Fatal("nonmatching statements did not leave an open, ready connection")
	}
}

func TestStatementCutPreservesOtherPipelineResults(t *testing.T) {
	t.Parallel()
	relay, conn, _ := captureDatabase(t)
	ctx := testwait.Context(t)
	pid := conn.PgConn().PID()
	const selected = "select 22"
	cut, err := relay.ArmOnStatement(pid, NextDataRows, func(sql string) bool { return sql == selected })
	if err != nil {
		t.Fatal(err)
	}
	pipe := conn.PgConn().StartPipeline(ctx)
	defer pipe.Close()
	for _, sql := range []string{"select 11", selected, "select 33"} {
		pipe.SendQueryParams(sql, nil, nil, nil, nil)
	}
	if err := pipe.Sync(); err != nil {
		t.Fatal(err)
	}
	for i, want := range []string{"11", "", "33"} {
		result, err := pipe.GetResults()
		if err != nil {
			t.Fatal(err)
		}
		reader, ok := result.(*pgconn.ResultReader)
		if !ok {
			t.Fatalf("pipeline result %d has type %T; want a statement result", i, result)
		}
		got := reader.Read()
		if got.Err != nil || got.CommandTag.String() != "SELECT 1" {
			t.Fatalf("pipeline result %d tag=%q, error=%v", i, got.CommandTag, got.Err)
		}
		if want == "" {
			if len(got.Rows) != 0 {
				t.Fatalf("matching pipeline result retained rows: %q", got.Rows)
			}
		} else if len(got.Rows) != 1 || len(got.Rows[0]) != 1 || string(got.Rows[0][0]) != want {
			t.Fatalf("pipeline result %d rows=%q; want %s", i, got.Rows, want)
		}
	}
	if err := pipe.Close(); err != nil {
		t.Fatal(err)
	}
	if got := testwait.Receive(t, "the pipelined statement's DataRow suppression", cut); got.PID != pid || got.Kind != NextDataRows || got.Dropped == 0 {
		t.Fatalf("pipeline statement cut=%+v", got)
	}
	var backend uint32
	if err := conn.QueryRow(ctx, "select pg_backend_pid()").Scan(&backend); err != nil || backend != pid {
		t.Fatalf("backend after pipeline=%d,%v; want original backend %d", backend, err, pid)
	}
}
