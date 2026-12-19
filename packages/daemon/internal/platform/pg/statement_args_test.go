package pg

import (
	"context"
	"errors"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"
)

// swapText is a pgx query rewriter that replaces the statement's text with its own.
type swapText string

var _ pgx.QueryRewriter = swapText("")

func (s swapText) RewriteQuery(context.Context, *pgx.Conn, string, []any) (string, []any, error) {
	return string(s), nil, nil
}

// A constructor checks its arguments and keeps them: a change the caller makes to the slice it
// passed, after the call, reaches no statement. Each case reads the server's answer, since the
// tracer records a statement's text before pgx runs a rewriter.
func TestAStatementKeepsTheArgumentsItsConstructorChecked(t *testing.T) {
	t.Parallel()
	ctx := Track(context.Background(), ClassAPI)
	pool, _ := tracedPool(t, "legion_pg_statement_args")
	heldLocks := Observe("select count(*) from pg_locks where locktype = 'advisory' and pid = pg_backend_pid()")

	// Control: each constructor refuses the rewriter when it is given as an argument.
	if err := Lock(KeyIntakeGiveUpNotice, swapText("x")).err; !errors.Is(err, ErrLockArgument) {
		t.Fatalf("Lock with the rewriter as its argument = %v, want ErrLockArgument", err)
	}
	if err := Read("select $1::int", swapText("x")).err; !errors.Is(err, ErrStatementArgument) {
		t.Fatalf("Read with the rewriter as its argument = %v, want ErrStatementArgument", err)
	}

	t.Run("a Lock statement sends the registry text", func(t *testing.T) {
		args := []any{"INFRA"}
		lock := Lock(KeyIntakeGiveUpNotice, args...)
		if lock.err != nil {
			t.Fatalf("Lock refused a plain argument: %v", lock.err)
		}
		args[0] = swapText("select 'swapped_lock_text'")
		err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			var got any
			if err := tx.QueryRow(ctx, lock).Scan(&got); err != nil {
				return err
			}
			if s, ok := got.(string); ok && s == "swapped_lock_text" {
				t.Errorf("the Lock statement sent the rewriter's text: the server answered %q", s)
			}
			var held int
			if err := tx.QueryRow(ctx, heldLocks).Scan(&held); err != nil {
				return err
			}
			if held != 1 {
				t.Errorf("advisory locks held after Lock(KeyIntakeGiveUpNotice) = %d, want 1", held)
			}
			return nil
		})
		if err != nil {
			t.Errorf("Pool.Write: %v", err)
		}
	})

	t.Run("two Lock statements built from one reused slice keep their own arguments", func(t *testing.T) {
		args := []any{"probe-a"}
		first := Lock(KeyIntakeGiveUpNotice, args...)
		args[0] = "probe-b"
		second := Lock(KeyIntakeGiveUpNotice, args...)
		err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			for _, s := range []Statement{first, second} {
				if _, err := tx.Exec(ctx, s); err != nil {
					return err
				}
			}
			var held int
			if err := tx.QueryRow(ctx, heldLocks).Scan(&held); err != nil {
				return err
			}
			if held != 2 {
				t.Errorf("distinct advisory locks held after Lock(probe-a) and Lock(probe-b) = %d, want 2", held)
			}
			return nil
		})
		if err != nil {
			t.Errorf("Pool.Write: %v", err)
		}
	})

	t.Run("a batch sends the Lock statement's registry text", func(t *testing.T) {
		args := []any{"INFRA"}
		lock := Lock(KeyIntakeGiveUpNotice, args...)
		args[0] = swapText("select 'swapped_batch_text'")
		err := pool.Write(ctx, func(ctx context.Context, tx Tx) error {
			var b Batch
			b.Queue(lock)
			results := tx.SendBatch(ctx, &b)
			var got any
			scanned := results.QueryRow().Scan(&got)
			if s, ok := got.(string); ok && s == "swapped_batch_text" {
				t.Errorf("the batch sent the rewriter's text: the server answered %q", s)
			}
			return errors.Join(scanned, results.Close())
		})
		if err != nil {
			t.Errorf("Pool.Write: %v", err)
		}
	})

	t.Run("a Read statement in a read-only transaction sends no write", func(t *testing.T) {
		args := []any{1}
		read := Read("select $1::int", args...)
		args[0] = swapText("insert into statement_probe values (7)")
		err := pool.Read(ctx, ReadCommitted, func(ctx context.Context, tx Tx) error {
			_, err := tx.Exec(ctx, read)
			return err
		})
		var pgErr *pgconn.PgError
		if errors.As(err, &pgErr) && pgErr.Code == "25006" {
			t.Errorf("the server received a write from a Read statement in a read-only transaction: %v", err)
		} else if err != nil {
			t.Errorf("Pool.Read: %v", err)
		}
	})
}

// Every constructor keeps its own copy of the arguments it checked: a change the caller makes to
// the slice it passed, after the call, is not in the statement.
func TestEveryConstructorKeepsACopyOfItsArguments(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name  string
		args  []any
		build func(args []any) Statement
	}{
		{"Write", []any{"before"}, func(args []any) Statement { return Write("select $1::text", args...) }},
		{"Read", []any{"before"}, func(args []any) Statement { return Read("select $1::text", args...) }},
		{"Observe", []any{"before"}, func(args []any) Statement { return Observe("select $1::text", args...) }},
		{"Lock", []any{"before"}, func(args []any) Statement { return Lock(KeyIntakeGiveUpNotice, args...) }},
		{"LockEach", []any{"before", "notice"}, func(args []any) Statement { return LockEach(KeyOutboxCatchUp, args...) }},
	} {
		s := c.build(c.args)
		if s.err != nil {
			t.Fatalf("%s refused plain arguments: %v", c.name, s.err)
		}
		c.args[0] = "after"
		if len(s.args) == 0 || s.args[0] != "before" {
			t.Errorf("%s sends %v after the caller changed its slice, want its first argument \"before\"", c.name, s.args)
		}
	}
	keys := []string{"before"}
	engineKeys := LockEngineKeys(keys)
	keys[0] = "after"
	if sent, _ := engineKeys.args[0].([]string); engineKeys.err != nil || len(sent) != 1 || sent[0] != "before" {
		t.Errorf("LockEngineKeys sends %v (%v) after the caller changed its keys, want [before]", engineKeys.args, engineKeys.err)
	}
}
