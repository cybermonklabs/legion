package store

import (
	"context"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

const taskFenceRepairVersion = 20261229210226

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
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(migration migrations.Migration) bool { return migration.Version == taskFenceRepairVersion })
	execAll(t, st, all[at].SQL, all[at].SQL)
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
