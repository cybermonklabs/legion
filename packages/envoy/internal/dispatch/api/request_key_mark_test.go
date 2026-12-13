package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/sqlstate"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func TestTheMarkReadsTheTransactionsRecord(t *testing.T) {
	t.Parallel()
	const insert = `insert into mark_items (id) values ($1)`
	const lock = `select id from mark_items where id = 0 for update`
	const zeroRows = `update mark_items set payload = 1 where false`
	type operation func(context.Context, pgx.Tx, int) error
	exec := func(sql string) operation {
		return func(ctx context.Context, tx pgx.Tx, _ int) error {
			_, err := tx.Exec(ctx, sql)
			return err
		}
	}
	write := func(ctx context.Context, tx pgx.Tx, id int) error {
		_, err := tx.Exec(ctx, insert, id)
		return err
	}
	savepointWrite := func(release bool) operation {
		return func(ctx context.Context, tx pgx.Tx, id int) error {
			sp, err := tx.Begin(ctx)
			if err != nil {
				return err
			}
			defer sp.Rollback(ctx)
			if err := write(ctx, sp, id); err != nil {
				return err
			}
			if release {
				return sp.Commit(ctx)
			}
			return sp.Rollback(ctx)
		}
	}
	cases := []struct {
		name      string
		run       operation
		marked    bool
		inserted  bool
		takeover  bool
		noAttempt bool
		sqlState  string
	}{
		{name: "returning", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			return tx.QueryRow(ctx, insert+` returning id`, id).Scan(new(int))
		}},
		{name: "batch", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			var batch pgx.Batch
			batch.Queue(`select 1`)
			batch.Queue(insert, id)
			return tx.SendBatch(ctx, &batch).Close()
		}},
		{name: "copy", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			_, err := tx.CopyFrom(ctx, pgx.Identifier{"mark_items"}, []string{"id"}, pgx.CopyFromRows([][]any{{id}}))
			return err
		}},
		{name: "tagged-function", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			_, err := tx.Exec(ctx, `select mark_fixture.user_threads_record($1)`, id)
			return err
		}},
		{name: "trigger", marked: true, run: exec(`update mark_items set payload = 1 where id = 0`)},
		{name: "released-savepoint", marked: true, inserted: true, run: savepointWrite(true)},
		{name: "parent-write", marked: true, inserted: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			if err := write(ctx, tx, id); err != nil {
				return err
			}
			return savepointWrite(false)(ctx, tx, -id)
		}},
		{name: "zero-rows-with-id", marked: true, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			if err := exec(lock)(ctx, tx, id); err != nil {
				return err
			}
			return exec(zeroRows)(ctx, tx, id)
		}},
		{name: "read", run: exec(`select 1`)},
		{name: "lock", run: exec(lock)},
		{name: "bookkeeping", run: func(ctx context.Context, tx pgx.Tx, _ int) error {
			tag, err := tx.Exec(ctx, `update request_keys set leased_at = leased_at where idempotency_key = 'bookkeeping'`)
			if err == nil && tag.RowsAffected() != 1 {
				return fmt.Errorf("bookkeeping update touched %d rows", tag.RowsAffected())
			}
			return err
		}},
		{name: "rolled-back-savepoint", run: savepointWrite(false)},
		{name: "zero-rows-without-id", run: exec(zeroRows)},
		{name: "taken-over", run: write, takeover: true},
		// Work the handler hands off (detachedFrom) carries no attempt: its write commits while
		// the handler runs and still marks nothing, whatever context its commit is given.
		{name: "no-attempt", inserted: true, noAttempt: true, run: write},
		{name: "failed-outer-commit", sqlState: pgerrcode.ForeignKeyViolation, run: func(ctx context.Context, tx pgx.Tx, id int) error {
			if err := write(ctx, tx, id); err != nil {
				return err
			}
			_, err := tx.Exec(ctx, `insert into mark_deferred (item) values ($1)`, -id)
			return err
		}},
	}

	ctx := t.Context()
	source := storetest.Open(t)
	sent := new(storetest.SentStatements)
	database := storetest.SentStore(t, source, sent)
	var rig *keyedRig
	var run operation
	var id int
	var takeover, noAttempt, repeating bool
	var commitErr, operationErr error
	var commitSQL []storetest.SentStatement
	rig = newKeyedRigWith(t, testServerOptions{store: database}, keyedRigPattern,
		func(requestRun int32, w http.ResponseWriter, r *http.Request) {
			defer answerRun(requestRun, w, r)
			if repeating {
				return // The repeat takes over but does not write, so its key remains unmarked.
			}
			begin := r.Context()
			if noAttempt {
				begin = store.WithoutAttempt(begin)
			}
			tx, err := database.Pool.Begin(begin)
			if err != nil {
				operationErr = err
				return
			}
			defer tx.Rollback(r.Context())
			if operationErr = run(r.Context(), tx, id); operationErr != nil {
				return
			}
			if takeover {
				key, _, _ := requestKeyHeader(r)
				if _, err := database.Pool.Exec(ctx, `update request_keys set leased_at = now() - interval '2 minutes' where idempotency_key = $1`, key); err != nil {
					operationErr = err
					return
				}
				repeating = true
				repeat := rig.send(t, "mark", nil, "alice", key)
				repeating = false
				if repeat.Code != http.StatusCreated || replayed(repeat) {
					operationErr = fmt.Errorf("takeover got %d %s", repeat.Code, repeat.Body.String())
					return
				}
			}
			if id == 1 {
				// The recorder holds every connection of the store. The server's own work (an event
				// mark, say) can send on another connection while this transaction commits, and can
				// take this one as soon as the commit gives it back to the pool, so the window keeps
				// this transaction's connection alone, up to its COMMIT. It starts at from, read after
				// Begin returned: the transaction has held its connection since its begin, so what the
				// pool's earlier work sent on it was answered, and recorded, before from.
				conn, recorded := storetest.SentConn(store.InnerConnForTest(tx))
				if !recorded {
					operationErr = errors.New("the recorder does not wrap the transaction's connection")
					return
				}
				from := len(sent.Statements())
				commitErr = tx.Commit(r.Context())
				commitSQL = slices.DeleteFunc(sent.Statements()[from:], func(statement storetest.SentStatement) bool {
					return statement.Conn != conn
				})
				if end := slices.IndexFunc(commitSQL, func(statement storetest.SentStatement) bool {
					return strings.EqualFold(statement.SQL, "commit")
				}); end >= 0 {
					commitSQL = commitSQL[:end+1]
				}
				return
			}
			commitErr = tx.Commit(r.Context())
		})
	rig.server.requestKeyRenewal = pastTheRun
	// The fixture overloads a name the migrations classify as a writer. The tagged body moves
	// the row in the function case; the trigger case leaves its target untouched.
	if _, err := database.Pool.Exec(ctx, `
		create schema mark_fixture;
		create table mark_items (id integer primary key, payload integer not null default 0);
		insert into mark_items (id) values (0);
		create table mark_effects (id integer primary key);
		create table mark_deferred (item integer references mark_items deferrable initially deferred);
		create function mark_fixture.user_threads_record(item integer) returns void language sql as $mark_body$
			insert into mark_items (id) values (item)
		$mark_body$;
		create function mark_fixture.write_on_update() returns trigger language plpgsql as $trigger_body$
		begin
			insert into mark_effects (id) values (old.id);
			return null;
		end
		$trigger_body$;
		create trigger mark_effect before update on mark_items for each row execute function mark_fixture.write_on_update();
	`); err != nil {
		t.Fatalf("prepare the write shapes: %v", err)
	}

	var wantItems []int32
	for i, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			run, id, takeover, noAttempt = row.run, i+1, row.takeover, row.noAttempt
			commitErr, operationErr = nil, nil
			answer := rig.send(t, "mark", nil, "alice", row.name)
			if answer.Code != http.StatusCreated || operationErr != nil {
				t.Fatalf("run keyed transaction: %v; answer %d %s", operationErr, answer.Code, answer.Body.String())
			}
			switch {
			case row.takeover:
				if !errors.Is(commitErr, errRequestKeyTakenOver) {
					t.Fatalf("old holder's commit = %v, want %v", commitErr, errRequestKeyTakenOver)
				}
			case row.sqlState != "":
				if !sqlstate.ReadSQLState(commitErr).Is(row.sqlState) {
					t.Fatalf("commit = %v, want SQLSTATE %s", commitErr, row.sqlState)
				}
			default:
				if commitErr != nil {
					t.Fatalf("commit: %v", commitErr)
				}
			}
			if got := committedAt(t, database, row.name); got != row.marked {
				t.Errorf("key marked = %t, want %t", got, row.marked)
			}
			if row.inserted {
				wantItems = append(wantItems, int32(id))
			}
		})
	}
	var items []int32
	if err := database.Pool.QueryRow(ctx, `select array(select id from mark_items where id <> 0 order by id)`).Scan(&items); err != nil || !slices.Equal(items, wantItems) {
		t.Errorf("stored items = %v, %v; want %v", items, err, wantItems)
	}
	var payload, effects int
	if err := database.Pool.QueryRow(ctx, `select payload, (select count(*) from mark_effects where id = 0) from mark_items where id = 0`).Scan(&payload, &effects); err != nil || payload != 0 || effects != 1 {
		t.Errorf("trigger left payload %d and %d effects, %v; want original payload and one effect", payload, effects, err)
	}
	if blind := sent.Blind(); len(blind) != 0 {
		t.Fatalf("could not record all statements: %v", blind)
	}
	if len(commitSQL) != 2 || !strings.EqualFold(commitSQL[1].SQL, "commit") {
		t.Fatalf("returning-only write's commit sent %v, want one mark statement then COMMIT", commitSQL)
	}
}
