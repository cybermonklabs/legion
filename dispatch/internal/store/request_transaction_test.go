//go:build testhooks

package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/dispatch/internal/platform/ownerrule"
)

func TestARequestsTransactionTakesItsStepsAsTheRequestRole(t *testing.T) {
	t.Parallel()
	background := context.Background()
	_, request := openRequestProbe(t)
	var ran []string
	step := func(name, statement string) BeforeCommit {
		return func(ctx context.Context, tx pgx.Tx) error {
			var role string
			if err := tx.QueryRow(ctx, `select current_user::text`).Scan(&role); err != nil {
				return err
			}
			ran = append(ran, name+" as "+role)
			_, err := tx.Exec(ctx, statement)
			return err
		}
	}
	viewed := WithOwnerRules(WithViewer(background, Viewer{Sees: []string{"PUB"}}), "PATCH /probe", []ownerrule.Rule{probeRule})
	ctx := WithBeforeCommit(
		WithFenceStep(viewed, step("fence", `select project_key, epoch from legion_fences for share`)),
		step("mark", `update request_invocations set digest = digest where login = 'nobody'`),
	)
	insert := func(id int, project string) func(pgx.Tx) error {
		return func(tx pgx.Tx) error {
			_, err := tx.Exec(ctx, `insert into rls_probe values ($1, $2)`, id, project)
			return err
		}
	}
	inSavepoint := func(tx pgx.Tx, write func(pgx.Tx) error, end func(pgx.Tx) error) error {
		savepoint, err := tx.Begin(ctx)
		if err != nil {
			return err
		}
		if err := write(savepoint); err != nil {
			return err
		}
		if err := end(savepoint); err != nil {
			return err
		}
		if status := TxStatus(tx); status != 'T' {
			return fmt.Errorf("the transaction stands at %q after its savepoint ended, want T", status)
		}
		return nil
	}
	fence, mark := "fence as "+RequestRole, "mark as "+RequestRole
	for _, row := range []struct {
		name string
		do   func(pgx.Tx) error
		want []string
	}{
		{"a read", func(tx pgx.Tx) error { return tx.QueryRow(ctx, probeRows).Scan(new([]int)) }, []string{fence}},
		{"a write", insert(10, "PUB"), []string{fence, mark}},
		{"a write in a released savepoint", func(tx pgx.Tx) error {
			return inSavepoint(tx, insert(11, "PUB"), func(savepoint pgx.Tx) error { return savepoint.Commit(ctx) })
		}, []string{fence, mark}},
		{"a write that its savepoint's end undid", func(tx pgx.Tx) error {
			return inSavepoint(tx, insert(12, "PUB"), func(savepoint pgx.Tx) error { return RollbackAndRelease(ctx, savepoint) })
		}, []string{fence}},
		{"a read as the owner", func(tx pgx.Tx) error {
			return AsOwnerIn(ctx, tx, probeRule, func(q Queryer) error { return q.QueryRow(ctx, probeRows).Scan(new([]int)) })
		}, []string{fence}},
		{"a write as the owner", func(tx pgx.Tx) error { return AsOwner(ctx, tx, probeRule, insert(13, "PRIV")) }, []string{fence, mark}},
		{"a write queued as the owner", func(tx pgx.Tx) error {
			return RunWrite(ctx, tx, func(b *WriteBatch) error {
				QueueAsOwner(b, probeRule, func(b *WriteBatch) { b.Queue("insert", `insert into rls_probe values (14, 'PRIV')`) })
				return nil
			})
		}, []string{fence, mark}},
		{"another viewer", func(tx pgx.Tx) error { return SetViewer(ctx, tx, Viewer{Sees: []string{"PRIV"}}) }, []string{fence}},
	} {
		t.Run(row.name, func(t *testing.T) {
			ran = nil
			tx, err := request.Begin(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { _ = tx.Rollback(background) }()
			if err := row.do(tx); err != nil {
				t.Fatal(err)
			}
			if err := tx.Commit(ctx); err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(ran, row.want) {
				t.Errorf("the commit took the steps %q, want %q", ran, row.want)
			}
		})
	}
}

func TestNoStatementOfARequestRunsOnAConnectionThatReadsTextAnotherWay(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := openRequestPool(ctx, system.Pool, asRequestRole, 1)
	if err != nil {
		t.Fatal(err)
	}
	viewed := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	const read = `select pg_backend_pid(), current_setting('standard_conforming_strings')`
	type answer struct {
		pid     uint32
		setting string
	}
	scan := func(row pgx.Row) (got answer, err error) { return got, row.Scan(&got.pid, &got.setting) }
	for name, send := range map[string]func() (answer, error){
		"QueryRow":                      func() (answer, error) { return scan(request.QueryRow(viewed, read)) },
		"a statement with its own mode": func() (answer, error) { return scan(request.QueryRow(viewed, read, pgx.QueryExecModeDescribeExec)) },
		"SendBatch": func() (got answer, err error) {
			var batch pgx.Batch
			batch.Queue(read).QueryRow(func(row pgx.Row) error { got, err = scan(row); return err })
			return got, request.SendBatch(viewed, &batch).Close()
		},
		"BeginTx": func() (answer, error) {
			tx, err := request.BeginTx(viewed, pgx.TxOptions{})
			if err != nil {
				return answer{}, err
			}
			defer func() { _ = tx.Rollback(ctx) }()
			return scan(tx.QueryRow(viewed, read))
		},
		"ReadSnapshot": func() (answer, error) {
			snapshot, err := request.ReadSnapshot(viewed, &pgx.Batch{})
			if err != nil {
				return answer{}, err
			}
			defer snapshot.Rollback(ctx)
			return scan(snapshot.QueryRow(viewed, read))
		},
	} {
		t.Run(name, func(t *testing.T) {
			conn, err := request.pool.Acquire(ctx)
			if err != nil {
				t.Fatal(err)
			}
			_, err = conn.Exec(ctx, `set standard_conforming_strings = off`)
			changed := conn.Conn().PgConn().PID()
			conn.Release()
			if err != nil {
				t.Fatal(err)
			}
			got, err := send()
			if err != nil || got.pid == changed || got.setting != "on" {
				t.Errorf("the statement ran on the backend %d with the setting %q (%v), want another than %d with on", got.pid, got.setting, err, changed)
			}
		})
	}
}

func TestARequestsBeginTakesItsBoundsAndNoModeFromItsSettings(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	_, request := openRequestProbe(t)
	viewed := WithViewer(ctx, Viewer{Sees: []string{"PUB"}})
	tx, err := request.BeginSet(viewed, pgx.TxOptions{}, `set local statement_timeout = 5000 -- the caller's comment`)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var bound string
	if err := tx.QueryRow(viewed, `select current_setting('statement_timeout')`).Scan(&bound); err != nil || bound != "5s" {
		t.Errorf("the transaction's bound is %q (%v), want 5s", bound, err)
	}
	if got := readProbe(t, viewed, tx); !slices.Equal(got, []int{1}) {
		t.Errorf("a transaction that began with settings reads %v, want its viewer's row alone", got)
	}
	for _, settings := range []string{
		`set transaction isolation level repeatable read`,
		`set local transaction_isolation = 'repeatable read'`,
		`set local statement_timeout = 5000; set transaction read only`,
	} {
		var refused *RefusedMethodError
		if tx, err := request.BeginSet(viewed, pgx.TxOptions{}, settings); tx != nil || !errors.As(err, &refused) {
			t.Errorf("a begin with %q answered tx=%v, %v; want a RefusedMethodError", settings, tx, err)
		}
	}
}

func TestAnOwnersReadThatEndsATransactionIsNeverSent(t *testing.T) {
	t.Parallel()
	trips := &sentTrips{}
	system := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trips })
	request, err := OpenRequestPoolForTest(t.Context(), system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	ctx := WithOwnerRules(WithViewer(t.Context(), Viewer{}), "GET /probe", []ownerrule.Rule{probeRule})
	for name, read := range map[string]func(Queryer) error{
		"Query": func(q Queryer) error {
			rows, err := q.Query(ctx, `commit`)
			if err == nil {
				rows.Close()
				err = rows.Err()
			}
			return err
		},
		"QueryRow": func(q Queryer) error { return q.QueryRow(ctx, `commit`).Scan(new(int)) },
	} {
		trips.take()
		var refused *TransactionControlError
		if err := AsOwnerIn(ctx, request, probeRule, read); !errors.As(err, &refused) {
			t.Errorf("%s of a commit as the owner: %v, want a TransactionControlError", name, err)
		}
		if sent := trips.take(); len(sent) != 0 {
			t.Errorf("%s of a commit as the owner sent %q, want nothing", name, sent)
		}
	}
}

func TestARequestPoolOpensInTheQueryModeOfItsBatchesAlone(t *testing.T) {
	t.Parallel()
	system := openTestStoreWithPool(t, func(config *pgxpool.Config) {
		config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec
	})
	if request, err := OpenRequestPoolForTest(t.Context(), system.Pool); request != nil || err == nil || !strings.Contains(err.Error(), "query mode") {
		t.Errorf("a request pool beside a system pool in another query mode: pool=%v, %v; want it refused", request, err)
	}
}

func TestTheClassCacheKeepsNoViewer(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	system := openTestStore(t)
	request, err := OpenRequestPoolForTest(ctx, system.Pool)
	if err != nil {
		t.Fatal(err)
	}
	const reader = "class-cache-reader"
	for n := range 20 {
		viewed := WithViewer(ctx, Viewer{Person: fmt.Sprintf("%s-%d@example.com", reader, n)})
		tx, err := request.Begin(viewed)
		if err != nil {
			t.Fatal(err)
		}
		if err := tx.Commit(viewed); err != nil {
			t.Fatal(err)
		}
		if _, err := request.Exec(viewed, `select 1`); err != nil {
			t.Fatal(err)
		}
	}
	statementClasses.mu.RLock()
	defer statementClasses.mu.RUnlock()
	for sql := range statementClasses.kept {
		if strings.Contains(sql, reader) {
			t.Fatalf("the class cache keeps a text that names its reader: %s", sql)
		}
	}
}
