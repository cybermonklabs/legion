package store

import (
	"context"
	"errors"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const taskFenceRepairVersion = 20261229210226

const (
	taskFenceRepairBudget      = 15 * time.Second
	taskFenceRepairBudgetSlack = 300 * time.Millisecond
)

var taskFenceLockedTables = []string{"task_workflow_import_reports", "task_agent_launches"}

var taskFenceRepairTables = []string{"task_workflow_imports", "task_workflow_import_reports", "task_workflow_continuations",
	"task_issue_custody", "task_take_requests", "task_agent_launches"}

func taskFenceRepairDefinitions() []string {
	var definitions []string
	for _, table := range taskFenceRepairTables {
		definitions = append(definitions,
			"CREATE TRIGGER "+table+"_tree_fence AFTER INSERT OR DELETE OR UPDATE ON public."+table+
				" FOR EACH ROW EXECUTE FUNCTION legion_tree_fence('issue', 'issue')",
			"CREATE TRIGGER "+table+"_truncate_fence BEFORE TRUNCATE ON public."+table+
				" FOR EACH STATEMENT EXECUTE FUNCTION legion_tree_fence()")
	}
	return definitions
}

func taskFenceTriggers(t *testing.T, st *Store) []string {
	t.Helper()
	return rowsAsText(t, st, `select t.tgenabled::text || ' ' || pg_get_triggerdef(t.oid) from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relnamespace = current_schema()::regnamespace and c.relname = any($1) and not t.tgisinternal
		order by array_position($1, c.relname::text), t.tgname`, taskFenceRepairTables)
}

func requireTaskFenceTriggers(t *testing.T, st *Store, what string) {
	t.Helper()
	var want []string
	for _, definition := range taskFenceRepairDefinitions() {
		want = append(want, "O "+definition)
	}
	if got := taskFenceTriggers(t, st); !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: the fence triggers of the six import and custody tables = %q, want %q", what, got, want)
	}
}

func requireTheShapeOf(t *testing.T, st *Store, want []string, what string) {
	t.Helper()
	if extra, missing := shapeDiff(schemaShape(t, st), want); len(extra)+len(missing) != 0 {
		t.Fatalf("%s: the schema holds %q a straight upgrade's does not, and lacks %q", what, extra, missing)
	}
}

func requireTheRepairUndone(t *testing.T, st *Store, what string) {
	t.Helper()
	if got := taskFenceTriggers(t, st); len(got) != 0 {
		t.Fatalf("premise: %s: the six import and custody tables hold the fence triggers %q, want none", what, got)
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, taskFenceRepairVersion); len(got) != 0 {
		t.Fatalf("premise: %s: schema_version holds the repair's version %q, want it taken off", what, got)
	}
}

func taskFenceRepair(t *testing.T) migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == taskFenceRepairVersion })
	if at < 0 {
		t.Fatalf("no embedded migration has the version %d", taskFenceRepairVersion)
	}
	return all[at]
}

func taskFenceLockedStore(t *testing.T) (*Store, migrations.Migration, []pgx.Tx) {
	t.Helper()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, taskFenceRepairVersion-1)
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, taskFenceRepairVersion-1, "LEGION")
	migrateThrough(t, st, taskFenceRepairVersion-1)
	if got := taskFenceTriggers(t, st); len(got) != 0 {
		t.Fatalf("premise: the ways back below the tree fence and an upgrade left the fence triggers %q, want none", got)
	}
	var writers []pgx.Tx
	for _, table := range taskFenceLockedTables {
		writer, err := openWayBackConn(t, st).conn.Begin(ctx)
		if err != nil {
			t.Fatalf("begin the writer of %s: %v", table, err)
		}
		t.Cleanup(func() { _ = writer.Rollback(context.Background()) })
		if _, err := writer.Exec(ctx, `lock table `+table+` in row exclusive mode`); err != nil {
			t.Fatalf("the writer's lock on %s: %v", table, err)
		}
		writers = append(writers, writer)
	}
	return st, taskFenceRepair(t), writers
}

func applyTaskFenceRepair(ctx context.Context, st *Store, repair migrations.Migration, lockTimeout chan<- string) (bool, error) {
	ctx = pg.InClass(ctx, pg.ClassBoot)
	session, err := st.pool.pg.Session(ctx)
	if err != nil {
		return false, err
	}
	defer session.Release(context.Background())
	err = session.MigrateUngated(ctx, func(ctx context.Context, tx *pg.MigrationTx) error {
		var inherited string
		if err := tx.QueryRow(ctx, `select current_setting('lock_timeout')`).Scan(&inherited); err != nil {
			return err
		}
		lockTimeout <- inherited
		if _, err := tx.Exec(ctx, repair.SQL); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into schema_version (version) values ($1::bigint)`, repair.Version)
		return err
	})
	return err == nil, err
}

func requireNoInheritedLockTimeout(t *testing.T, lockTimeout <-chan string) {
	t.Helper()
	if got := testwait.Receive(t, "the lock_timeout the repair's transaction starts with", lockTimeout); got != "0" {
		t.Fatalf("premise: the repair's transaction starts with lock_timeout %s, want 0, so that the repair's own lock_timeout alone ends its lock waits", got)
	}
}

func requireTheRepairGaveUpAtItsBudget(t *testing.T, st *Store, ran bool, err error, elapsed time.Duration, what string) {
	t.Helper()
	var pgErr *pgconn.PgError
	if ran || !errors.As(err, &pgErr) || pgErr.Code != "55P03" {
		t.Fatalf("the repair %s: applied %v, %v after %s; want lock_timeout's 55P03", what, ran, err, elapsed)
	}
	if elapsed < taskFenceRepairBudget || elapsed > taskFenceRepairBudget+taskFenceRepairBudgetSlack {
		t.Errorf("the repair %s gave up after %s, want its %s budget and at most %s more", what, elapsed, taskFenceRepairBudget, taskFenceRepairBudgetSlack)
	}
	if got := taskFenceTriggers(t, st); len(got) != 0 {
		t.Errorf("the repair %s left the fence triggers %q, want none", what, got)
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, taskFenceRepairVersion); len(got) != 0 {
		t.Errorf("the repair %s recorded its version %q, want none", what, got)
	}
}

func TestTheTaskFenceRepairChangesNothingOnAStraightUpgradeButItsVersion(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, taskFenceRepairVersion-1)
	requireTaskFenceTriggers(t, st, "before the repair on a straight upgrade")
	before := databaseState(t, st)
	if applied := migrateThrough(t, st, taskFenceRepairVersion); applied != 1 {
		t.Fatalf("the repair applied %d migrations, want it alone", applied)
	}
	after := databaseState(t, st)
	if extra, missing := shapeDiff(after, before); !reflect.DeepEqual(extra, []string{"version " + strconv.Itoa(taskFenceRepairVersion)}) || len(missing) != 0 {
		t.Fatalf("the repair on a straight upgrade added %q and took off %q, want its version row alone", extra, missing)
	}
	repair := taskFenceRepair(t)
	execAll(t, st, repair.SQL, repair.SQL)
	if extra, missing := shapeDiff(databaseState(t, st), after); len(extra)+len(missing) != 0 {
		t.Fatalf("the repair run twice more added %q and took off %q, want nothing changed", extra, missing)
	}

	trip := emptyStore(t)
	migrateThrough(t, trip, taskFenceRepairVersion-1)
	backExtra, backMissing, againExtra, againMissing := roundTrip(t, trip, taskFenceRepairVersion, wayBackOf(t, taskFenceRepairVersion, "the task fence repair"))
	if len(backExtra)+len(backMissing) != 0 {
		t.Errorf("after the repair's way back the database holds %q it did not before, and lacks %q", backExtra, backMissing)
	}
	if len(againExtra)+len(againMissing) != 0 {
		t.Errorf("after the repair up again the database holds %q it did not after the first, and lacks %q", againExtra, againMissing)
	}
}

// TestTheTaskFenceRepairRestoresTheFenceAfterAWayBackBelowTheTreeFence: the ways back below
// 20261222035058_tree_fence and an upgrade leave the six import and custody tables with no fence
// trigger, and nothing else differs from a straight upgrade. The repair makes the twelve triggers,
// and the store then has a straight upgrade's schema. A second rollback runs the repair's own way
// back, which takes off its version row, so the next upgrade repairs the fence again. The fence then
// admits a write inside the issue's tree and refuses one outside it, and a truncate.
func TestTheTaskFenceRepairRestoresTheFenceAfterAWayBackBelowTheTreeFence(t *testing.T) {
	t.Parallel()
	beforeRepair := emptyStore(t)
	migrateThrough(t, beforeRepair, taskFenceRepairVersion-1)
	straight := emptyStore(t)
	migrateThrough(t, straight, taskFenceRepairVersion)
	want := schemaShape(t, straight)

	st := emptyStore(t)
	migrateThrough(t, st, taskFenceRepairVersion-1)
	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, taskFenceRepairVersion-1, "LEGION")
	migrateThrough(t, st, taskFenceRepairVersion-1)
	var damage []string
	for _, definition := range taskFenceRepairDefinitions() {
		damage = append(damage, "trigger "+definition+" enabled O")
	}
	slices.Sort(damage)
	if extra, missing := shapeDiff(schemaShape(t, st), schemaShape(t, beforeRepair)); len(extra) != 0 || !reflect.DeepEqual(missing, damage) {
		t.Fatalf("premise: the ways back below the tree fence and an upgrade left extra %q and missing %q, want the twelve fence triggers missing alone", extra, missing)
	}
	if applied := migrateThrough(t, st, taskFenceRepairVersion); applied != 1 {
		t.Fatalf("the repair applied %d migrations, want it alone", applied)
	}
	requireTheShapeOf(t, st, want, "the repair after the ways back below the tree fence")

	runTheWaysBack(t, openWayBackConn(t, st), coreRunnerVersion-1, taskFenceRepairVersion, "LEGION")
	requireTheRepairUndone(t, st, "the second ways back below the tree fence")
	migrateThrough(t, st, taskFenceRepairVersion)
	requireTheShapeOf(t, st, want, "the upgrade after the second ways back below the tree fence")
	requireTaskFenceTriggers(t, st, "after the second repair")

	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq) values
		('LEGION-1', 'LEGION-1', 'LEGION', 'One tree', 'implementing', 1, 'in_progress', 'A', 1),
		('LEGION-2', 'LEGION-2', 'LEGION', 'Another tree', 'implementing', 1, 'in_progress', 'B', 2)`)
	for _, write := range []struct {
		name, sql string
		refused   bool
	}{
		{"the custody of LEGION-1 inside its own tree's fence", `begin; set local legion.fence = 'trees:LEGION-1';
			insert into task_issue_custody (issue) values ('LEGION-1'); commit;`, false},
		{"the custody of LEGION-2 inside another tree's fence", `begin; set local legion.fence = 'trees:LEGION-1';
			insert into task_issue_custody (issue) values ('LEGION-2'); commit;`, true},
		{"an import of LEGION-1 inside another tree's fence", `begin; set local legion.fence = 'trees:LEGION-2';
			insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ('LEGION-1', 'LEGION', gen_random_uuid(), 1, '[]', '{}'); commit;`, true},
		{"an import of LEGION-1 inside its own tree's fence", `begin; set local legion.fence = 'trees:LEGION-1';
			insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
			values ('LEGION-1', 'LEGION', gen_random_uuid(), 1, '[]', '{}'); commit;`, false},
		{"a truncate of the custody inside a tree's fence", `begin; set local legion.fence = 'trees:LEGION-1';
			truncate task_issue_custody cascade; commit;`, true},
	} {
		err := runWayBack(t, st, write.sql)
		if write.refused && !refusedBy(err, "LGT01", "") || !write.refused && err != nil {
			t.Errorf("after the repair, %s = %v, want refused %t with SQLSTATE LGT01", write.name, err, write.refused)
		}
	}
	if got := rowsAsText(t, st, `select 'custody ' || issue from task_issue_custody
		union all select 'import ' || issue from task_workflow_imports order by 1`); !reflect.DeepEqual(got, []string{"custody LEGION-1", "import LEGION-1"}) {
		t.Errorf("the rows after the fenced writes = %q, want only the custody and the import written inside their tree", got)
	}
}

func TestTheTaskFenceRepairMakesOnlyTheMissingTriggersAndRefusesOneThatDiffers(t *testing.T) {
	t.Parallel()
	t.Run("one missing trigger among the twelve", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateThrough(t, st, taskFenceRepairVersion-1)
		execAll(t, st, `drop trigger task_agent_launches_truncate_fence on task_agent_launches`)
		const kept = `select t.tgname::text || ' ' || t.oid::text from pg_trigger t join pg_class c on c.oid = t.tgrelid
			where c.relnamespace = current_schema()::regnamespace and c.relname = any($1) and not t.tgisinternal order by 1`
		before := rowsAsText(t, st, kept, taskFenceRepairTables)
		if applied := migrateThrough(t, st, taskFenceRepairVersion); applied != 1 {
			t.Fatalf("the repair applied %d migrations, want it alone", applied)
		}
		requireTaskFenceTriggers(t, st, "the repair of one missing trigger")
		after := rowsAsText(t, st, kept, taskFenceRepairTables)
		if extra, missing := shapeDiff(after, before); len(missing) != 0 || len(extra) != 1 || !strings.HasPrefix(extra[0], "task_agent_launches_truncate_fence ") {
			t.Fatalf("the repair of one missing trigger made %q and took off %q, want task_agent_launches_truncate_fence made alone and every other trigger kept", extra, missing)
		}
	})
	for _, changed := range []struct {
		name, trigger, want string
		sql                 []string
	}{
		{"a disabled row fence", "task_issue_custody_tree_fence", "with enabled state D,", []string{
			`alter table task_issue_custody disable trigger task_issue_custody_tree_fence`}},
		{"a truncate fence that fires only for replicas", "task_workflow_continuations_truncate_fence", "with enabled state R,", []string{
			`alter table task_workflow_continuations enable replica trigger task_workflow_continuations_truncate_fence`}},
		{"a row fence of another class", "task_workflow_imports_tree_fence", "legion_tree_fence('exclusive')", []string{
			`drop trigger task_workflow_imports_tree_fence on task_workflow_imports`,
			`create trigger task_workflow_imports_tree_fence after insert or update or delete on task_workflow_imports
				for each row execute function legion_tree_fence('exclusive')`}},
		{"a row fence on inserts alone", "task_agent_launches_tree_fence", "AFTER INSERT ON", []string{
			`drop trigger task_agent_launches_tree_fence on task_agent_launches`,
			`create trigger task_agent_launches_tree_fence after insert on task_agent_launches
				for each row execute function legion_tree_fence('issue', 'issue')`}},
		{"a truncate fence that runs after the truncate", "task_take_requests_truncate_fence", "AFTER TRUNCATE", []string{
			`drop trigger task_take_requests_truncate_fence on task_take_requests`,
			`create trigger task_take_requests_truncate_fence after truncate on task_take_requests
				for each statement execute function legion_tree_fence()`}},
		{"a row fence on updates of one column", "task_workflow_import_reports_tree_fence", "UPDATE OF issue", []string{
			`drop trigger task_workflow_import_reports_tree_fence on task_workflow_import_reports`,
			`create trigger task_workflow_import_reports_tree_fence after insert or update of issue or delete on task_workflow_import_reports
				for each row execute function legion_tree_fence('issue', 'issue')`}},
		{"a row fence with a condition", "task_workflow_continuations_tree_fence", "WHEN (true)", []string{
			`drop trigger task_workflow_continuations_tree_fence on task_workflow_continuations`,
			`create trigger task_workflow_continuations_tree_fence after insert or update or delete on task_workflow_continuations
				for each row when (true) execute function legion_tree_fence('issue', 'issue')`}},
		{"a row fence made as a constraint trigger", "task_take_requests_tree_fence", "CREATE CONSTRAINT TRIGGER", []string{
			`drop trigger task_take_requests_tree_fence on task_take_requests`,
			`create constraint trigger task_take_requests_tree_fence after insert or update or delete on task_take_requests
				for each row execute function legion_tree_fence('issue', 'issue')`}},
		{"a truncate fence that calls another function", "task_issue_custody_truncate_fence", "legion_tree_fence_stub()", []string{
			`create function legion_tree_fence_stub() returns trigger language plpgsql as $$ begin return null; end $$`,
			`drop trigger task_issue_custody_truncate_fence on task_issue_custody`,
			`create trigger task_issue_custody_truncate_fence before truncate on task_issue_custody
				for each statement execute function legion_tree_fence_stub()`}},
	} {
		t.Run(changed.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateThrough(t, st, taskFenceRepairVersion-1)
			execAll(t, st, changed.sql...)
			before := databaseState(t, st)
			_, err := st.pool.pg.Migrate(context.Background(), migrationsThrough(t, taskFenceRepairVersion))
			if err == nil || !strings.Contains(err.Error(), "the trigger "+changed.trigger+" ") || !strings.Contains(err.Error(), changed.want) {
				t.Fatalf("the repair over %s = %v, want an error that names %s and shows %q", changed.name, err, changed.trigger, changed.want)
			}
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) != 0 {
				t.Fatalf("the refused repair over %s left %q the database did not hold, and took off %q", changed.name, extra, missing)
			}
		})
	}
}

func TestTheTaskFenceRepairWaitsOutItsWritersWithinItsBudget(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, repair, writers := taskFenceLockedStore(t)
	type outcome struct {
		ran bool
		err error
	}
	lockTimeout := make(chan string, 1)
	applied := make(chan outcome, 1)
	go func() {
		ran, err := applyTaskFenceRepair(ctx, st, repair, lockTimeout)
		applied <- outcome{ran: ran, err: err}
	}()
	requireNoInheritedLockTimeout(t, lockTimeout)
	for i, table := range taskFenceLockedTables {
		writerPID := int32(writers[i].Conn().PgConn().PID())
		var firstWait time.Time
		testwait.WithinPolling(t, taskFenceRepairBudget, testwait.Poll, "the repair to try its lock on "+table+" again", func() bool {
			select {
			case got := <-applied:
				t.Fatalf("the repair ended while a writer held %s: applied %t, %v", table, got.ran, got.err)
			default:
			}
			var wait time.Time
			err := st.Pool().QueryRow(ctx, `
				select waitstart from pg_locks
				where locktype = 'relation' and relation = $2::regclass
				  and database = (select oid from pg_database where datname = current_database())
				  and not granted and waitstart is not null and $1::int = any(pg_blocking_pids(pid))`, writerPID, table).Scan(&wait)
			if errors.Is(err, pgx.ErrNoRows) {
				return false
			}
			if err != nil {
				t.Fatalf("observe the repair waiting on the writer of %s: %v", table, err)
			}
			if firstWait.IsZero() {
				firstWait = wait
			}
			return !wait.Equal(firstWait)
		})
		if err := writers[i].Commit(ctx); err != nil {
			t.Fatalf("the commit of the writer of %s: %v", table, err)
		}
	}
	if got := testwait.Receive(t, "the repair after its writers commit", applied); got.err != nil || !got.ran {
		t.Fatalf("the repair after its writers ended: applied %t, %v; want it applied", got.ran, got.err)
	}
	requireTaskFenceTriggers(t, st, "the repair after it waited out its writers")
}

func TestTheTaskFenceRepairGivesUpWhenItsBudgetIsSpent(t *testing.T) {
	t.Parallel()
	st, repair, writers := taskFenceLockedStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*taskFenceRepairBudget)
	defer cancel()
	lockTimeout := make(chan string, 1)
	start := time.Now()
	ran, err := applyTaskFenceRepair(ctx, st, repair, lockTimeout)
	elapsed := time.Since(start)
	requireNoInheritedLockTimeout(t, lockTimeout)
	requireTheRepairGaveUpAtItsBudget(t, st, ran, err, elapsed, "beside writers that never let their tables go")
	for i, writer := range writers {
		if err := writer.Rollback(ctx); err != nil {
			t.Fatalf("end the writer of %s: %v", taskFenceLockedTables[i], err)
		}
	}
	if ran, err := applyTaskFenceRepair(ctx, st, repair, make(chan string, 1)); err != nil || !ran {
		t.Fatalf("the repair once its writers ended: applied %v, %v", ran, err)
	}
	requireTaskFenceTriggers(t, st, "the repair once its writers ended")
}

func TestTheTaskFenceRepairFailsWhenItsLastWriterLetsGoJustAfterItsBudget(t *testing.T) {
	t.Parallel()
	st, repair, writers := taskFenceLockedStore(t)
	ctx, cancel := context.WithTimeout(context.Background(), 3*taskFenceRepairBudget)
	defer cancel()
	type outcome struct {
		ran     bool
		err     error
		elapsed time.Duration
	}
	lockTimeout := make(chan string, 1)
	applied := make(chan outcome, 1)
	start := time.Now()
	go func() {
		ran, err := applyTaskFenceRepair(ctx, st, repair, lockTimeout)
		applied <- outcome{ran: ran, err: err, elapsed: time.Since(start)}
	}()
	requireNoInheritedLockTimeout(t, lockTimeout)
	for i, at := range []time.Duration{taskFenceRepairBudget / 2, taskFenceRepairBudget + 200*time.Millisecond} {
		time.Sleep(time.Until(start.Add(at)))
		if err := writers[i].Commit(ctx); err != nil {
			t.Fatalf("the commit of the writer of %s at %s: %v", taskFenceLockedTables[i], at, err)
		}
	}
	got := testwait.Receive(t, "the repair after its last writer lets go", applied)
	requireTheRepairGaveUpAtItsBudget(t, st, got.ran, got.err, got.elapsed, "whose last writer lets go just after its budget")
}
