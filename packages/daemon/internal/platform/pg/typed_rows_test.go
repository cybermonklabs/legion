package pg

import (
	"context"
	"fmt"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The rows of a typed statement give no connection: a statement sent on Rows.Conn would pass none
// of the typed transaction's rules, and a commit sent there ends the transaction. A read-only
// transaction counted in api reads rows through Query and through a batch, and takes their
// connection; with none, nothing is committed and no lock outside the registry is left held.
func TestTheRowsOfATypedStatementGiveNoConnection(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"Query", "SendBatch", "Pipeline"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			pool, _ := tracedPool(t, "legion_pg_rows_conn")
			ctx := Track(context.Background(), ClassAPI)
			err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
				var rows Rows
				var results BatchResults
				var err error
				if how != "SendBatch" {
					rows, err = tx.Query(ctx, Read("select 1"))
				} else {
					var b Batch
					b.Queue(Read("select 1"))
					results = tx.SendBatch(ctx, &b)
					rows, err = results.Query()
				}
				if err != nil {
					return err
				}
				conn := rows.Conn()
				rows.Close()
				if results != nil {
					if err := results.Close(); err != nil {
						return err
					}
				}
				if conn == nil {
					return nil
				}
				if how == "Pipeline" {
					pipeline := conn.PgConn().StartPipeline(ctx)
					pipeline.SendQueryParams("commit", nil, nil, nil, nil)
					pipeline.SendQueryParams("insert into statement_probe values (1)", nil, nil, nil, nil)
					pipeline.SendQueryParams("select pg_advisory_lock(424242)", nil, nil, nil, nil)
					if err := pipeline.Sync(); err != nil {
						return err
					}
					return pipeline.Close()
				}
				for _, sql := range []string{
					"commit",
					"insert into statement_probe values (1)",
					"select pg_advisory_lock(424242)",
					"select pg_advisory_xact_lock(hashtext('legion.apply_fact'))",
				} {
					if _, err := conn.Exec(ctx, sql); err != nil {
						return fmt.Errorf("%s: %w", sql, err)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("Pool.Read = %v", err)
			}
			if n := probeRows(t, pool); n != 0 {
				t.Errorf("a read-only typed transaction committed %d row(s) through Rows.Conn", n)
			}
			var held int
			if err := pool.QueryRowText(context.Background(), "select count(*) from pg_locks where locktype = 'advisory' and objid = 424242").Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 0 {
				t.Errorf("a session lock outside the registry, taken through Rows.Conn, is still held after Pool.Read returned nil: %d", held)
			}
		})
	}
}

// Every statement of the typed transaction passes the argument rule (storableArgs): a string bound
// by name, in pgx.NamedArgs or pgx.StrictNamedArgs, is stored with the store's text rule applied,
// as a positional one is (the control) and as a COPY value is.
func TestEveryTypedStatementPassesTheArgumentRule(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_argument_rule")
	if _, err := pool.ExecText(context.Background(), "create table statement_text (body text)"); err != nil {
		t.Fatal(err)
	}
	ctx := Track(context.Background(), ClassAPI)
	for name, send := range map[string]func(ctx context.Context, tx Tx) error{
		"positional (control)": func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Write("insert into statement_text values ($1)", "positional\x00nul"))
			return err
		},
		"NamedArgs": func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Write("insert into statement_text values (@body)", pgx.NamedArgs{"body": "named\x00nul"}))
			return err
		},
		"StrictNamedArgs": func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Write("insert into statement_text values (@body)", pgx.StrictNamedArgs{"body": "strict\x00nul"}))
			return err
		},
		"CopyFrom": func(ctx context.Context, tx Tx) error {
			_, err := tx.CopyFrom(ctx, Identifier{"statement_text"}, []string{"body"}, pgx.CopyFromRows([][]any{{"copy\x00nul"}}))
			return err
		},
	} {
		if err := pool.Write(ctx, send); err != nil {
			t.Errorf("%s: %v, want the text cleaned and stored", name, err)
		}
	}
	// PostgreSQL holds no NUL in text, so a stored row is one the rule cleaned.
	var stored int
	if err := pool.QueryRowText(context.Background(), "select count(*) from statement_text").Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if stored != 4 {
		t.Errorf("rows stored = %d, want 4, each with the text rule applied", stored)
	}
}
