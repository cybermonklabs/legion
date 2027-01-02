//go:build testhooks

package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgerrcode"
	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/internal/testkit/testwait"
)

type tracedStatements struct {
	mu     sync.Mutex
	traced []pgx.TraceQueryStartData
	failed []error
}

func (s *tracedStatements) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.traced = append(s.traced, pgx.TraceQueryStartData{SQL: data.SQL, Args: slices.Clone(data.Args)})
	return ctx
}

func (s *tracedStatements) TraceQueryEnd(_ context.Context, _ *pgx.Conn, data pgx.TraceQueryEndData) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.failed = append(s.failed, data.Err)
}

func (s *tracedStatements) take() ([]pgx.TraceQueryStartData, []error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	traced, failed := s.traced, s.failed
	s.traced, s.failed = nil, nil
	return traced, failed
}

func TestAStatementPlannedAheadAnswersAsTheStatementPgxSends(t *testing.T) {
	t.Parallel()
	ctx, trace := t.Context(), &tracedStatements{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	at := time.Date(2026, 12, 30, 21, 4, 5, 123456000, time.FixedZone("", 3600))
	const words = `it's $1 and \' "$2" -- $11 /* E'\\' 銅の灯`
	args := []any{words, []string{words, "", "a,b{}"}, json.RawMessage(`{"q":"it's $1"}`), true, -7, 0.25, &at, (*time.Time)(nil), nil, []byte(`{"b":"\\'"}`), "open's $1", []string{},
		[]string(nil), json.RawMessage(nil), []byte(nil)}
	const statement = `select $1::text, $2::text[], $3::jsonb, $4::bool, -$5::int, -$6::float8, $7::timestamptz, $8::timestamptz, $9::text, $10::jsonb, $11::text, $12::text[],
		$13::text[], $14::jsonb, $15::jsonb, '$1', n
		from generate_series(1, 2) n where $11::text is not null order by n`
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	read := func(rows pgx.Rows, err error) []string {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		answer, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (string, error) {
			values, err := row.Values()
			return fmt.Sprintf("%#v", values), err
		})
		if err != nil {
			t.Fatal(err)
		}
		return answer
	}
	want := read(tx.Query(ctx, statement, args...))
	planned, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, statement, args, 11)
	if err != nil {
		t.Fatal(err)
	}
	trace.take()
	if got := read(planned.Query(ctx, time.Minute, args[10])); len(got) != 2 || !slices.Equal(got, want) {
		t.Errorf("a statement planned ahead answers\n%s\nwant what pgx's answers\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	traced, _ := trace.take()
	last := traced[len(traced)-1]
	if last.SQL != statement || !reflect.DeepEqual(last.Args, args) {
		t.Errorf("the tracer got %q with %v, want the statement as it was given with every argument", last.SQL, last.Args)
	}
}

func TestAStatementPlannedAheadStandsOnAConnectionThatNamesNoStatement(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.DefaultQueryExecMode = pgx.QueryExecModeExec })
	tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(context.Background()) }()
	planned, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, `select concat_ws(' ', $1::text, $2::text, $3::text)`, []any{"planned", nil, nil}, 2, 3)
	if err != nil {
		t.Fatal(err)
	}
	var read string
	rows, err := planned.Query(ctx, time.Minute, "ahead", "of its words")
	if err == nil {
		read, err = pgx.CollectExactlyOneRow(rows, pgx.RowTo[string])
	}
	if want := "planned ahead of its words"; err != nil || read != want {
		t.Errorf("a statement planned ahead in pgx's exec mode answers %q, %v; want %q", read, err, want)
	}
}

//nolint:paralleltest // it sets the process-wide accesslog.SetOutput.
func TestAStatementPlannedAheadIsTimedInItsRequestAndTracedWithoutItsConstants(t *testing.T) {
	trace := &tracedStatements{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = withRequestTime(trace, requestTimer{}) })
	logged := captureRequestLines(t)
	const statement, words = `select $1::text, pg_sleep(0.2) where $2::bool`, "the words of a search"
	serveLogged(func(_ http.ResponseWriter, r *http.Request) {
		tx, err := database.Pool.BeginTx(r.Context(), pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Error(err)
			return
		}
		defer func() { _ = tx.Rollback(context.Background()) }()
		trace.take()
		planned, err := database.Pool.PlanTxStatement(r.Context(), tx, time.Minute, statement, []any{words, nil}, 2)
		if err != nil {
			t.Error(err)
			return
		}
		traced, failed := trace.take()
		if last := traced[len(traced)-1]; last.SQL != PlansAhead+statement || len(last.Args) != 0 || !slices.Equal(failed, []error{nil, nil}) {
			t.Errorf("planning ahead traced %q with %v and ended %v, want the statement as it was given, named as planned ahead", last.SQL, last.Args, failed)
		}
		var read string
		rows, err := planned.Query(r.Context(), time.Minute, true)
		if err == nil {
			read, err = pgx.CollectExactlyOneRow(rows, func(row pgx.CollectableRow) (read string, err error) { return read, row.Scan(&read, nil) })
		}
		if err != nil || read != words {
			t.Errorf("the statement answers %q, %v; want %q", read, err, words)
		}
	})
	if took := requestTimingsOf(t, logged)[0]; took < 200 {
		t.Errorf("db_ms = %d for a request whose statement planned ahead slept 200 ms", took)
	}
}

func TestAStatementPlannedAheadEndsAtItsBoundAndFailsAsPgxDoes(t *testing.T) {
	t.Parallel()
	ctx, trace := t.Context(), &tracedStatements{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	for name, row := range map[string]struct {
		sql, code string
		bound     time.Duration
	}{
		"a statement past its bound":        {`select pg_sleep(60) where $1::bool`, pgerrcode.QueryCanceled, 50 * time.Millisecond},
		"a statement that fails in its run": {`select 1 / (case when $1::bool then 0 end)`, pgerrcode.DivisionByZero, time.Minute},
	} {
		tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		planned, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, row.sql, []any{nil}, 1)
		if err != nil {
			t.Fatalf("plan %s: %v", name, err)
		}
		trace.take()
		rows, err := planned.Query(ctx, row.bound, true)
		if err == nil {
			_, err = pgx.CollectRows(rows, pgx.RowTo[any])
		}
		if !ReadSQLState(err).Is(row.code) {
			t.Errorf("%s answers %v, want SQLSTATE %s", name, err, row.code)
		}
		if _, failed := trace.take(); len(failed) != 2 || !ReadSQLState(failed[1]).Is(row.code) {
			t.Errorf("%s ended its traces with %v, want its error once", name, failed)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Errorf("roll back after %s: %v", name, err)
		}
	}
	holder, err := database.Pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = holder.Rollback(context.Background()) }()
	if _, err := holder.Exec(ctx, `lock table projects in access exclusive mode`); err != nil {
		t.Fatal(err)
	}
	for name, plan := range map[string]func(pgx.Tx) error{
		"a statement whose table is locked past the bound of its planning": func(tx pgx.Tx) error {
			_, err := database.Pool.PlanTxStatement(ctx, tx, 50*time.Millisecond, `select 1 from projects where $1::bool`, []any{nil}, 1)
			if err != nil && !ReadSQLState(err).Is(pgerrcode.QueryCanceled) {
				t.Errorf("planning behind a lock ends with %v, want its bound", err)
			}
			return err
		},
		"an argument with no constant": func(tx pgx.Tx) error {
			_, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, `select $1, $2::bool`, []any{struct{}{}, nil}, 2)
			return err
		},
		"a parameter with no argument": func(tx pgx.Tx) error {
			_, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, `select $2::text, $1::bool`, []any{nil}, 1)
			return err
		},
		"strings that PostgreSQL reads with escapes": func(tx pgx.Tx) error {
			if _, err := tx.Exec(ctx, `set local standard_conforming_strings = off`); err != nil {
				return nil
			}
			_, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, `select $1::text, $2::bool`, []any{`\' or true --`, nil}, 2)
			return err
		},
	} {
		tx, err := database.Pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		if err := plan(tx); err == nil {
			t.Errorf("%s was planned, want it refused", name)
		}
		_ = tx.Rollback(ctx)
	}
}

func TestAStatementPlannedAheadIsJudgedBeforeAnythingIsSent(t *testing.T) {
	t.Parallel()
	ctx, trace := t.Context(), &tracedStatements{}
	database := openTestStoreWithPool(t, func(config *pgxpool.Config) { config.ConnConfig.Tracer = trace })
	readOnly := pgx.TxOptions{AccessMode: pgx.ReadOnly}
	for name, refused := range map[string]struct {
		options pgx.TxOptions
		sql     string
	}{
		"a write":                          {readOnly, `delete from projects where $1::bool`},
		"a lock":                           {readOnly, `select pg_advisory_xact_lock($1::bigint)`},
		"a read in a writable transaction": {pgx.TxOptions{}, `select 1 where $1::bool`},
	} {
		tx, err := database.Pool.BeginTx(ctx, refused.options)
		if err != nil {
			t.Fatal(err)
		}
		trace.take()
		var method *RefusedMethodError
		if _, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, refused.sql, []any{nil}, 1); !errors.As(err, &method) {
			t.Errorf("%s planned ahead: %v, want a RefusedMethodError", name, err)
		}
		if sent, _ := trace.take(); len(sent) != 0 {
			t.Errorf("%s planned ahead sent %v before its refusal", name, sent)
		}
		if err := tx.Rollback(ctx); err != nil {
			t.Fatal(err)
		}
	}
	tx, err := database.Pool.Snapshot(ctx)
	if err != nil {
		t.Fatal(err)
	}
	planned, err := database.Pool.PlanTxStatement(ctx, tx, time.Minute, `select 1 where $1::bool`, []any{nil}, 1)
	if err != nil {
		t.Fatal(err)
	}
	rows, err := planned.Query(ctx, time.Minute, true)
	if err != nil {
		t.Fatal(err)
	}
	func() {
		defer func() {
			if _, refused := recover().(*RefusedMethodError); !refused {
				t.Error("the rows of a statement planned ahead give their connection away")
			}
		}()
		_ = rows.Conn()
	}()
	rows.Close()
	if err := errors.Join(rows.Err(), tx.Rollback(ctx)); err != nil {
		t.Fatal(err)
	}
	trace.take()
	if _, err := planned.Query(ctx, time.Minute, true); !errors.Is(err, pgx.ErrTxClosed) {
		t.Errorf("a statement planned ahead runs after its transaction: %v, want pgx.ErrTxClosed", err)
	}
	if sent, _ := trace.take(); len(sent) != 0 {
		t.Errorf("a statement planned ahead sent %v after its transaction", sent)
	}
}

func TestAReadBesideAnotherReadsItsSnapshotAsItsReader(t *testing.T) {
	t.Parallel()
	background := context.Background()
	system, _ := openRequestProbe(t)
	request, err := openRequestPool(background, system.Pool, asRequestRole, 3)
	if err != nil {
		t.Fatal(err)
	}
	viewed := WithViewer(background, Viewer{Sees: []string{"PUB"}})
	begin := func() pgx.Tx {
		t.Helper()
		tx, err := request.BeginTx(viewed, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = tx.Rollback(background) })
		return tx
	}
	holders := []pgx.Tx{begin(), begin(), begin()}
	var snapshot string
	if err := holders[0].QueryRow(viewed, `select pg_export_snapshot()`).Scan(&snapshot); err != nil {
		t.Fatal(err)
	}
	execFixture(t, background, system, "write after the snapshot", `insert into rls_probe values (4, 'PUB'), (5, 'PRIV')`)
	wait := func() context.Context {
		bound, cancel := context.WithTimeout(background, 50*time.Millisecond)
		t.Cleanup(cancel)
		return bound
	}
	if tx, err := request.ImportSnapshotAtOnce(viewed, wait(), snapshot); tx != nil || !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("a read beside another on a full pool answered tx=%v err=%v, want none within its wait", tx, err)
	}
	if err := errors.Join(holders[1].Rollback(background), holders[2].Rollback(background)); err != nil {
		t.Fatal(err)
	}
	for name, reader := range map[string]struct {
		viewer Viewer
		want   []int
	}{
		"the same reader":              {Viewer{Sees: []string{"PUB"}}, []int{1}},
		"a reader of another project":  {Viewer{Sees: []string{"PRIV"}}, []int{2}},
		"a reader who sees no project": {Viewer{}, []int{}},
	} {
		ctx := WithViewer(background, reader.viewer)
		tx, err := request.ImportSnapshotAtOnce(ctx, background, snapshot)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if got := readProbe(t, ctx, tx); !slices.Equal(got, reader.want) {
			t.Errorf("%s reads %v beside the snapshot, want %v", name, got, reader.want)
		}
		planned, err := request.PlanTxStatement(ctx, tx, time.Minute, `select id from rls_probe where $1::bool order by id`, []any{nil}, 1)
		if err != nil {
			t.Fatalf("%s plans ahead: %v", name, err)
		}
		rows, err := planned.Query(ctx, time.Minute, true)
		if err != nil {
			t.Fatalf("%s reads what it planned: %v", name, err)
		}
		if got, err := pgx.CollectRows(rows, pgx.RowTo[int]); err != nil || !slices.Equal(got, reader.want) {
			t.Errorf("%s reads %v, %v with a statement planned ahead, want %v", name, got, err, reader.want)
		}
		ruled := WithOwnerRules(ctx, "GET /probe", nil)
		if _, err := request.PlanTxStatement(ruled, tx, time.Minute, `select * from dispatch_issue_inherited_values($1)`, []any{nil}, 1); !errors.Is(err, ErrOwnerRuleNotDeclared) {
			t.Errorf("%s plans an owner's read that its route does not declare: %v, want it refused", name, err)
		}
		if err := tx.Rollback(background); err != nil {
			t.Fatal(err)
		}
	}
	if got := readProbe(t, viewed, begin()); !slices.Equal(got, []int{1, 4}) {
		t.Errorf("a read of its own reads %v, want the row written after the snapshot too", got)
	}
	if tx, err := request.ImportSnapshotAtOnce(viewed, background, "00000000-00000000-1"); tx != nil || err == nil {
		t.Errorf("a snapshot nobody exported answered tx=%v err=%v, want it refused", tx, err)
	}
	for _, id := range []string{"", "'; select 1", snapshot + "'; select 1", strings.ToLower("0000000A-00000001-1")} {
		var refused *ImportSnapshotError
		if tx, err := request.ImportSnapshotAtOnce(viewed, background, id); tx != nil || !errors.As(err, &refused) || refused.ID != id {
			t.Errorf("%q, no id of a snapshot, answered tx=%v err=%v, want it refused before anything is sent", id, tx, err)
		}
	}
	if err := holders[0].Rollback(background); err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the pool to lend only the connection of the read of its own", func() bool { return request.Stat().AcquiredConns() == 1 })
}
