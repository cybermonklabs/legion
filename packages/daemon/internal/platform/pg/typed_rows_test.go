package pg

import (
	"context"
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"
)

// The rows of a typed statement give no connection: a statement sent on Rows.Conn would pass none
// of the typed transaction's rules, and a commit sent there ends the transaction. A read-only
// transaction counted in api reads rows through Query and through a batch, and takes their
// connection; with none, nothing is committed and no lock outside the registry is left held.
func TestTheRowsOfATypedStatementGiveNoConnection(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"Query", "SendBatch"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			pool, _ := tracedPool(t, "legion_pg_rows_conn")
			ctx := Track(context.Background(), ClassAPI)
			err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
				var rows Rows
				var results BatchResults
				var err error
				if how == "Query" {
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
				for _, sql := range []string{
					"commit",
					"insert into statement_probe values (1)",
					"select pg_advisory_lock(424242)",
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

// Reflection over the rows of a typed statement reaches no connection either: an exported field
// of a wrapper can be read and called through reflect, so the driver's rows are an unexported
// field. A read-only transaction counted in api takes whatever connection reflection finds, on
// rows from Query and from a batch, and sends a commit, a write and a session lock on it.
func TestReflectionOverTypedRowsReachesNoConnection(t *testing.T) {
	t.Parallel()
	for _, how := range []string{"Query", "SendBatch"} {
		t.Run(how, func(t *testing.T) {
			t.Parallel()
			pool, _ := tracedPool(t, "legion_pg_rows_reflect")
			ctx := Track(context.Background(), ClassAPI)
			reached := false
			err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
				var rows Rows
				var results BatchResults
				var err error
				if how == "Query" {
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
				exec, ok := reachableExec(rows)
				reached = ok
				rows.Close()
				if results != nil {
					if err := results.Close(); err != nil {
						return err
					}
				}
				if !ok {
					return nil
				}
				for _, sql := range []string{
					"commit",
					"insert into statement_probe values (1)",
					"select pg_advisory_lock(424243)",
				} {
					out := exec.Call([]reflect.Value{reflect.ValueOf(ctx), reflect.ValueOf(sql)})
					if failed, _ := out[len(out)-1].Interface().(error); failed != nil {
						return fmt.Errorf("%s: %w", sql, failed)
					}
				}
				return nil
			})
			if err != nil {
				t.Fatalf("Pool.Read = %v", err)
			}
			if reached {
				t.Error("reflection over the typed rows reached a connection")
			}
			if n := probeRows(t, pool); n != 0 {
				t.Errorf("a read-only typed transaction committed %d row(s) through a connection reflection reached", n)
			}
			var held int
			if err := pool.QueryRowText(context.Background(), "select count(*) from pg_locks where locktype = 'advisory' and objid = 424243").Scan(&held); err != nil {
				t.Fatal(err)
			}
			if held != 0 {
				t.Errorf("a session lock outside the registry, taken through a connection reflection reached, is still held: %d", held)
			}
		})
	}
}

// reachableExec is the Exec of a connection that reflection reaches through a field of v, and
// whether it found one: reflect can read and call an exported field, so a driver value embedded
// by name hands out its connection around the wrapper's own Conn.
func reachableExec(v any) (reflect.Value, bool) {
	value := reflect.ValueOf(v)
	if value.Kind() != reflect.Struct {
		return reflect.Value{}, false
	}
	for i := range value.NumField() {
		field := value.Field(i)
		if !field.CanInterface() {
			continue
		}
		conn := field.MethodByName("Conn")
		if !conn.IsValid() || conn.Type().NumIn() != 0 || conn.Type().NumOut() != 1 {
			continue
		}
		if out := conn.Call(nil); !out[0].IsZero() {
			if exec := out[0].MethodByName("Exec"); exec.IsValid() {
				return exec, true
			}
		}
	}
	return reflect.Value{}, false
}

// Every statement of the typed transaction passes the argument rule (storableArgs): a string bound
// by name, in pgx.NamedArgs or pgx.StrictNamedArgs, is stored with the store's text rule applied,
// as a positional one is (the control) and as a COPY value is. The rule cleans a copy of a named
// map (storableNamed), so the caller's map keeps its own string after the send.
func TestEveryTypedStatementPassesTheArgumentRule(t *testing.T) {
	t.Parallel()
	pool, _ := tracedPool(t, "legion_pg_argument_rule")
	if _, err := pool.ExecText(context.Background(), "create table statement_text (body text)"); err != nil {
		t.Fatal(err)
	}
	ctx := Track(context.Background(), ClassAPI)
	named, strict := pgx.NamedArgs{"body": "named\x00nul"}, pgx.StrictNamedArgs{"body": "strict\x00nul"}
	for name, send := range map[string]func(ctx context.Context, tx Tx) error{
		"positional (control)": func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Write("insert into statement_text values ($1)", "positional\x00nul"))
			return err
		},
		"NamedArgs": func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Write("insert into statement_text values (@body)", named))
			return err
		},
		"StrictNamedArgs": func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, Write("insert into statement_text values (@body)", strict))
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
	if named["body"] != "named\x00nul" || strict["body"] != "strict\x00nul" {
		t.Errorf("the caller's maps after the send hold %v and %v, want their own strings: the rule cleans a copy", named["body"], strict["body"])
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
