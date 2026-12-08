package main

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/envoy/internal/testpg/testdb"
	"github.com/sjawhar/envoy/internal/testwait"
)

// closeAfterProbeStatement closes the real connection after PostgreSQL answers the probe statement.
// The next rollback must fail, without replacing the driver's SQL execution or error handling.
// testdb's reconnectAfterTerminate uses the same query-tracer boundary between real statements.
type closeAfterProbeStatement struct {
	statement    string
	last         string
	completed    bool
	statementErr error
	rollbackErr  error
	closeErr     error
}

func (c *closeAfterProbeStatement) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	c.last = data.SQL
	return ctx
}

func (c *closeAfterProbeStatement) TraceQueryEnd(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryEndData) {
	if c.last == "rollback" {
		c.rollbackErr = data.Err
		return
	}
	if c.last == c.statement {
		c.completed = true
		c.statementErr = data.Err
		c.closeErr = conn.Close(ctx)
	}
}

func TestProbeRecordsRollbackFailuresAndPreservesStatementErrors(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	databaseURL := testdb.DatabaseOn(t, serverURL(t), "", "probe_rollback")
	setup, err := pgx.Connect(ctx, databaseURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { setup.Close(ctx) })
	if _, err := setup.Exec(ctx, "create table rollback_probe (id bigint)"); err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct {
		name, relation string
		statementFails bool
	}{
		{"successful_statement", "rollback_probe", false},
		{"failed_statement", "missing_probe", true},
	} {
		for _, kind := range []string{holdRead, holdWrite} {
			t.Run(row.name+"/"+kind, func(t *testing.T) {
				relation := relationInfo{Name: row.relation, Kind: "r"}
				statement, ok := holderStatement(kind, relation)
				if !ok {
					t.Fatal("the table has no probe statement")
				}
				tracer := &closeAfterProbeStatement{statement: statement}
				config, err := pgx.ParseConfig(databaseURL)
				if err != nil {
					t.Fatal(err)
				}
				config.Tracer = tracer
				conn, err := pgx.ConnectConfig(ctx, config)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { conn.Close(ctx) })
				p := probes{ctx: ctx, relation: relation, run: "rollback-failure", reader: time.Second, running: map[int32]bool{}}
				err = p.probe(conn, kind, "granted", transactionKey{})
				if !tracer.completed || tracer.closeErr != nil || tracer.rollbackErr == nil {
					t.Fatalf("the real statement/close/rollback sequence did not complete: completed %t, close %v, rollback %v", tracer.completed, tracer.closeErr, tracer.rollbackErr)
				}
				if (tracer.statementErr != nil) != row.statementFails {
					t.Fatalf("statement error = %v, want failure %t", tracer.statementErr, row.statementFails)
				}
				if !errors.Is(err, tracer.rollbackErr) {
					t.Errorf("the returned error lost the rollback failure: %v", err)
				}
				if row.statementFails {
					var pgErr *pgconn.PgError
					if !errors.Is(err, tracer.statementErr) || !errors.As(err, &pgErr) || pgErr.Code != "42P01" {
						t.Errorf("the returned error lost PostgreSQL's missing-relation failure: %v", err)
					}
				}
				results := p.results(nil)
				if len(results) != 1 || results[0].TimedOut || results[0].Err == "" {
					t.Fatalf("recorded probes = %+v, want one failed probe, not a granted probe or timeout", results)
				}
				if !strings.Contains(results[0].Err, tracer.rollbackErr.Error()) {
					t.Error("the recorded diagnostic lost the rollback failure")
				}
				if row.statementFails && !strings.Contains(results[0].Err, tracer.statementErr.Error()) {
					t.Error("the recorded diagnostic lost the statement failure")
				}
				j := judgement{Probes: results}
				v := j.readProbe()
				if kind == holdWrite {
					v = j.writeBound()
				}
				if v.passed() || len(v.Failures) == 0 {
					t.Error("the probe verdict accepted a failed rollback")
				}
			})
		}
	}
}
