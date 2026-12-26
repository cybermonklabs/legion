package store

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	treeFenceVersion                = 20261222035058
	treeFenceLockBudget             = 15 * time.Second
	treeFenceTriggers               = 2 * 85
	sharedReturnReportsFenceVersion = 20261222161205
	blockerMergeReadsVersion        = 20261222161319
	workerEventsFenceVersion        = 20261223023410
)

const workerEventsFenceRelease = "the write fence on the worker events' tables"

func fenceWriterStore(t *testing.T) (*Store, migrations.Migration, pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	dsn := emptyDatabase(t)
	st, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the database: %v", err)
	}
	st.Pool().UseProject(testProject)
	t.Cleanup(st.Close)
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == treeFenceVersion })
	if at < 0 {
		t.Fatalf("no embedded migration is version %d", treeFenceVersion)
	}
	if _, err := st.migrate(ctx, all[:at]); err != nil {
		t.Fatalf("migrate to the release before the fence: %v", err)
	}
	other, err := Open(ctx, dsn)
	if err != nil {
		t.Fatalf("open the other writer's store: %v", err)
	}
	other.Pool().UseProject(testProject)
	t.Cleanup(other.Close)
	writer, err := other.Pool().BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
	if err != nil {
		t.Fatalf("begin the other writer: %v", err)
	}
	t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
	if _, err := writer.Exec(ctx, `insert into listener_reports (project, ready_at) values ('OTHER', now())`); err != nil {
		t.Fatalf("the other writer's insert: %v", err)
	}
	return st, all[at], writer
}

func fenceTriggers(t *testing.T, st *Store) int {
	t.Helper()
	var count int
	if err := st.Pool().QueryRow(context.Background(),
		`select count(*) from pg_trigger where tgname like '%\_tree\_fence' or tgname like '%\_truncate\_fence'`).Scan(&count); err != nil {
		t.Fatalf("count the fence triggers: %v", err)
	}
	return count
}

func TestTheTreeFenceMigrationWaitsOutAWriterWithinItsBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, fence, writer := fenceWriterStore(t)
	writerPID := int32(writer.Conn().PgConn().PID())
	type outcome struct {
		ran bool
		err error
	}
	applied := make(chan outcome, 1)
	go func() {
		ran, err := st.apply(ctx, fence)
		applied <- outcome{ran: ran, err: err}
	}()
	var firstWait time.Time
	testwait.WithinPolling(t, treeFenceLockBudget, testwait.Poll, "the fence migration to retry its lock on listener_reports", func() bool {
		select {
		case got := <-applied:
			t.Fatalf("the fence migration ended while the writer held listener_reports: applied %t, %v", got.ran, got.err)
		default:
		}
		var wait time.Time
		err := st.Pool().QueryRow(ctx, `
			select waitstart from pg_locks
			where locktype = 'relation' and relation = 'listener_reports'::regclass
			  and database = (select oid from pg_database where datname = current_database())
			  and not granted and waitstart is not null and $1::int = any(pg_blocking_pids(pid))`, writerPID).Scan(&wait)
		if errors.Is(err, pgx.ErrNoRows) {
			return false
		}
		if err != nil {
			t.Fatalf("observe the fence migration waiting on its writer: %v", err)
		}
		if firstWait.IsZero() {
			firstWait = wait
		}
		return !wait.Equal(firstWait)
	})
	if err := writer.Commit(ctx); err != nil {
		t.Fatalf("the other writer's commit: %v", err)
	}
	if got := testwait.Receive(t, "the fence migration after the writer commits", applied); got.err != nil || !got.ran {
		t.Fatalf("the fence migration after its writer ended: applied %t, %v; want it applied", got.ran, got.err)
	}
	if got := fenceTriggers(t, st); got != treeFenceTriggers {
		t.Errorf("the fence migration created %d fence triggers, want %d", got, treeFenceTriggers)
	}
	execAll(t, st, wayBackOf(t, treeFenceVersion, "tree fence"))
	if got := fenceTriggers(t, st); got != 0 {
		t.Errorf("the way back left %d fence triggers, want none", got)
	}
}

func TestTheTreeFenceMigrationGivesUpWhenItsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st, fence, writer := fenceWriterStore(t)
	start := time.Now()
	ran, err := st.apply(ctx, fence)
	elapsed := time.Since(start)
	var pgErr *pgconn.PgError
	if ran || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("the fence migration, beside a writer that never lets listener_reports go: applied %v, %v after %s; want lock_timeout's 55P03", ran, err, elapsed)
	}
	if elapsed < treeFenceLockBudget || elapsed > treeFenceLockBudget+2*time.Second {
		t.Errorf("the fence migration gave up after %s, want its %s budget and at most one more try's lock wait", elapsed, treeFenceLockBudget)
	}
	t.Logf("the fence migration gave up after %s: %v", elapsed, err)
	if got := fenceTriggers(t, st); got != 0 {
		t.Errorf("the failed fence migration left %d fence triggers, want none", got)
	}
	if err := writer.Rollback(ctx); err != nil {
		t.Fatalf("end the other writer: %v", err)
	}
	if ran, err := st.apply(ctx, fence); err != nil || !ran {
		t.Fatalf("the fence migration once the writer ended: applied %v, %v", ran, err)
	}
	if got := fenceTriggers(t, st); got != treeFenceTriggers {
		t.Errorf("the fence migration's second run created %d fence triggers, want %d", got, treeFenceTriggers)
	}
}

func TestTheNativeTaskFencesReturnWithTheirReceiptsAfterAWayBack(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	const retainedTaskFenceVersion = 20261226100633
	migrateThrough(t, st, retainedTaskFenceVersion-1)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-1', 'LEGION-1', 'LEGION', 'held tree', 'done', 1, 'done', 'A', 1),
		        ('LEGION-2', 'LEGION-2', 'LEGION', 'other tree', 'done', 1, 'done', 'B', 1),
		        ('LEGION-3', 'LEGION-1', 'LEGION', 'imported child', 'done', 1, 'done', 'C', 1)`,
		`insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy, payload, receipt, imported_at)
		 values ('LEGION-3', 'LEGION', '3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab', 1, '[]', '{}',
		         '{"import_id":"3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab"}',
		         '{"import_id":"3c4c93af-ed3a-4cb9-b80c-cd6cc4706fab","plan_id":"retained-plan"}', now())`,
		`insert into task_workflow_import_reports (issue, attempt, launch, session, facts, receipt)
		 values ('LEGION-3', 'ed72a8d2-5aca-4527-a466-eecc190da18f', 3, 'retained-session', '{"status":"passed"}',
		         '{"attempt":"ed72a8d2-5aca-4527-a466-eecc190da18f","launch":3,"revision":7}')`,
		`insert into task_issue_custody (issue, team_run)
		 values ('LEGION-3', '3b29a138-c869-4144-a939-c6656aeab975')`,
		`insert into task_take_requests (issue, task_key, team_run, readiness_revision, attempt, refused, take_basis)
		 values ('LEGION-3', 'code', '3b29a138-c869-4144-a939-c6656aeab975', 1,
		         'ed72a8d2-5aca-4527-a466-eecc190da18f', false, '{"revision":1}'),
		        ('LEGION-3', 'code', '3b29a138-c869-4144-a939-c6656aeab975', 2, null, true, '{"revision":2}')`,
		`insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token, session, execution_model)
		 values ('LEGION-3', 'code', '3b29a138-c869-4144-a939-c6656aeab975',
		         'ed72a8d2-5aca-4527-a466-eecc190da18f', 3, 'retained-claim', 'retained-session', 'retained-model')`)

	tables := []struct {
		name string
		rows int
	}{
		{"task_workflow_imports", 1}, {"task_workflow_import_reports", 1},
		{"task_issue_custody", 1}, {"task_take_requests", 2}, {"task_agent_launches", 1},
	}
	const definitions = `select pg_get_triggerdef(t.oid) || ' ' || t.tgenabled::text
		from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = current_schema()::regnamespace and t.tgfoid = 'legion_tree_fence()'::regprocedure
		order by c.relname, t.tgname`
	fences := rowsAsText(t, st, definitions)
	if len(fences) == 0 {
		t.Fatal("the migrated schema has no tree fence triggers")
	}
	readRows := func(t *testing.T, table string) []string {
		t.Helper()
		return rowsAsText(t, st, `select (to_jsonb(r) - 'recovery_notice')::text from `+pgx.Identifier{table}.Sanitize()+` r order by 1`)
	}
	retained := make(map[string][]string, len(tables))
	for _, table := range tables {
		retained[table.name] = readRows(t, table.name)
		if len(retained[table.name]) != table.rows {
			t.Fatalf("%s has %d rows, want %d", table.name, len(retained[table.name]), table.rows)
		}
	}
	t.Run("before the way back", func(t *testing.T) {
		for _, table := range tables {
			t.Run(table.name, func(t *testing.T) {
				checkNativeTaskFence(t, st, table.name, int64(table.rows))
			})
		}
	})

	runTheWaysBack(t, openWayBackConn(t, st), treeFenceVersion-1, 0, "LEGION")
	if got := fenceTriggers(t, st); got != 0 {
		t.Errorf("the way back before the tree fence left %d fence triggers, want none", got)
	}
	if got, want := rowsAsText(t, st, `select version::text from schema_version
		where version in (20261222035058, 20261224031757, 20261225032803) order by version`),
		[]string{"20261224031757", "20261225032803"}; !slices.Equal(got, want) {
		t.Fatalf("migration records after the way back = %v, want %v", got, want)
	}
	for _, table := range tables {
		if got := readRows(t, table.name); !slices.Equal(got, retained[table.name]) {
			t.Errorf("%s rows after the way back = %q, want %q", table.name, got, retained[table.name])
		}
	}

	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("roll forward after the way back: %v", err)
	}
	if got := rowsAsText(t, st, definitions); !slices.Equal(got, fences) {
		extra, missing := shapeDiff(got, fences)
		t.Errorf("roll-forward tree fences differ: extra %q; missing %q", extra, missing)
	}
	for _, table := range tables {
		t.Run(table.name, func(t *testing.T) {
			checkNativeTaskFence(t, st, table.name, int64(table.rows))
			if got := readRows(t, table.name); !slices.Equal(got, retained[table.name]) {
				t.Errorf("rows after the roll forward = %q, want %q", got, retained[table.name])
			}
		})
	}
}

func checkNativeTaskFence(t *testing.T, st *Store, table string, rows int64) {
	t.Helper()
	relation := pgx.Identifier{table}.Sanitize()
	update := `update ` + relation + ` set issue = issue where issue = 'LEGION-3'`
	for _, probe := range []struct {
		name, tree, sql, refusal string
	}{
		{"own tree update", "LEGION-1", update, ""},
		{"other tree update", "LEGION-2", update, "UPDATE"},
		{"truncate", "LEGION-1", `truncate ` + relation + ` cascade`, "TRUNCATE"},
	} {
		t.Run(probe.name, func(t *testing.T) {
			ctx := t.Context()
			tx, err := st.Pool().BeginTx(ctx, pgx.TxOptions{})
			if err != nil {
				t.Fatalf("begin probe: %v", err)
			}
			defer func() { _ = tx.Rollback(ctx) }()
			if _, err := tx.Exec(ctx, `select legion_take_trees('LEGION', '{}', '{}', array[$1::text], '{}', '{}', '{}')`, probe.tree); err != nil {
				t.Fatalf("take the %s tree: %v", probe.tree, err)
			}
			tag, err := tx.Exec(ctx, probe.sql)
			if probe.refusal == "" {
				if err != nil || tag.RowsAffected() != rows {
					t.Errorf("%s updated %d rows, error %v, want %d rows", table, tag.RowsAffected(), err, rows)
				}
				return
			}
			var refused *pgconn.PgError
			prefix := "legion tree fence: " + probe.refusal + " on " + table + " "
			if !errors.As(err, &refused) || refused.Code != "LGT01" || !strings.HasPrefix(refused.Message, prefix) {
				t.Errorf("%s on %s returned %v, want LGT01 from that table's fence", probe.refusal, table, err)
			}
		})
	}
}
