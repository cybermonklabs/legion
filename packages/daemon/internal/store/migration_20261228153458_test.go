package store

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

const taskWorkflowImportsVersion = 20261228153458

// TestTheImportsAndLaunchCustodyHoldTheirFenceAndBlockIdentityOnTheCurrentStore checks on the
// current store what no store below their dependencies can hold (taskWorkflowImportsVersion). Each
// table that 20261228153458_task_workflow_imports and 20261228153502_task_launch_custody make
// carries its row and truncate triggers of the tree fence, enabled, each calling legion_tree_fence
// (20261222035058_tree_fence), the row trigger with the issue column; and the fence admits a write
// inside the issue's tree and refuses one outside it, and a truncate. plan_tasks and step_starts
// hold block_id (20261222161400_attestation_block_identity); the import capture carries a task's
// block_id into its import when the imports migration runs it
// (TestTaskCutoverKeepsAJoinedGroupsOrderAndSource).
func TestTheImportsAndLaunchCustodyHoldTheirFenceAndBlockIdentityOnTheCurrentStore(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate: %v", err)
	}
	tables := []string{"task_workflow_imports", "task_workflow_import_reports", "task_workflow_continuations",
		"task_issue_custody", "task_take_requests", "task_agent_launches"}
	var want []string
	for _, table := range tables {
		want = append(want,
			"O CREATE TRIGGER "+table+"_tree_fence AFTER INSERT OR DELETE OR UPDATE ON public."+table+
				" FOR EACH ROW EXECUTE FUNCTION legion_tree_fence('issue', 'issue')",
			"O CREATE TRIGGER "+table+"_truncate_fence BEFORE TRUNCATE ON public."+table+
				" FOR EACH STATEMENT EXECUTE FUNCTION legion_tree_fence()")
	}
	got := rowsAsText(t, st, `select t.tgenabled::text || ' ' || pg_get_triggerdef(t.oid) from pg_trigger t join pg_class c on c.oid = t.tgrelid
		where c.relname = any($1) and not t.tgisinternal order by array_position($1, c.relname::text), t.tgname`, tables)
	if !reflect.DeepEqual(got, want) {
		t.Errorf("the triggers of the imports' and the launch custody's tables = %q, want %q", got, want)
	}
	if got := rowsAsText(t, st, `select table_name || '.' || column_name from information_schema.columns
		where column_name = 'block_id' and table_name in ('plan_tasks', 'step_starts') order by table_name`); !reflect.DeepEqual(got, []string{"plan_tasks.block_id", "step_starts.block_id"}) {
		t.Errorf("the block identity columns = %q, want plan_tasks.block_id and step_starts.block_id", got)
	}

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
		{"a truncate of the custody inside a tree's fence", `begin; set local legion.fence = 'trees:LEGION-1';
			truncate task_issue_custody cascade; commit;`, true},
	} {
		err := runWayBack(t, st, write.sql)
		if write.refused && !refusedBy(err, "LGT01", "") || !write.refused && err != nil {
			t.Errorf("%s = %v, want refused %t with SQLSTATE LGT01", write.name, err, write.refused)
		}
	}
	if got := rowsAsText(t, st, `select 'custody ' || issue from task_issue_custody
		union all select 'import ' || issue from task_workflow_imports order by 1`); !reflect.DeepEqual(got, []string{"custody LEGION-1"}) {
		t.Errorf("the rows after the fenced writes = %q, want only the custody written inside its tree", got)
	}
}

func TestTaskCutoverKeepsAJoinedGroupsOrderAndSource(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, taskWorkflowImportsVersion-1)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, `
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION-209', 'LEGION', 'Check a recorded change', 'testing', 1, 'in_progress', 'A', 1);
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-209', 1, 1, 'owner', '13723ecd-e060-4e38-844d-c807b20cf201', 'legion-legion-legion-209-architect', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position, block_id)
		values ('LEGION-209', 1, 'change', 1, 'Change the entry and check it.', '{}', 'running', 'step', 2, 'block-change'),
		       ('LEGION-209', 1, 'publish', 1, 'Publish the result.', array['change'], 'waiting', '', 0, 'block-publish');
		insert into plan_steps (issue, generation, task, position, role, type, together)
		values ('LEGION-209', 1, 'change', 1, 'implementer', 'implementation', false),
		       ('LEGION-209', 1, 'change', 2, 'tester', 'testing', false),
		       ('LEGION-209', 1, 'change', 3, 'reviewer', 'review', true),
		       ('LEGION-209', 1, 'publish', 1, 'planner', 'planning', false);
	`); err != nil {
		t.Fatalf("seed legacy group: %v", err)
	}
	migrateThrough(t, st, taskWorkflowImportsVersion)
	var raw []byte
	var sourceCount int
	if err := st.Pool().QueryRow(ctx, `select tasks, jsonb_array_length(legacy->'steps')
		from task_workflow_imports where issue = 'LEGION-209'`).Scan(&raw, &sourceCount); err != nil {
		t.Fatal(err)
	}
	var tasks []struct {
		ID      string   `json:"id"`
		BlockID string   `json:"block_id"`
		Role    string   `json:"role"`
		Needs   []string `json:"needs"`
		Attests []string `json:"attests"`
	}
	if err := json.Unmarshal(raw, &tasks); err != nil {
		t.Fatal(err)
	}
	if len(tasks) != 4 {
		t.Fatalf("converted plan has %d tasks, want the four recorded roles: %s", len(tasks), raw)
	}
	ids, blocks := map[string]string{}, map[string]string{}
	for _, task := range tasks {
		ids[task.Role] = task.ID
		blocks[task.Role] = task.BlockID
	}
	if ids["implementer"] != "change" || ids["planner"] != "publish" || ids["tester"] == "" || ids["reviewer"] == "" || ids["tester"] == ids["reviewer"] {
		t.Fatalf("conversion changed a published identity or failed to distinguish the sibling checks: %v", ids)
	}
	if want := map[string]string{"implementer": "block-change", "tester": "", "reviewer": "", "planner": "block-publish"}; !reflect.DeepEqual(blocks, want) {
		t.Errorf("the imported block identities by role = %v, want %v: each recorded task's block_id on the task that keeps its identity, none on a converted check", blocks, want)
	}
	for _, task := range tasks {
		switch task.Role {
		case "tester", "reviewer":
			if !reflect.DeepEqual(task.Needs, []string{"change"}) || !reflect.DeepEqual(task.Attests, []string{"change"}) {
				t.Errorf("%s has needs %v and attests %v, want only the implementation", task.Role, task.Needs, task.Attests)
			}
		case "planner":
			if !reflect.DeepEqual(task.Needs, []string{ids["tester"], ids["reviewer"]}) {
				t.Errorf("publish needs %v, want both members of the terminal group", task.Needs)
			}
		}
	}
	if sourceCount != 4 {
		t.Errorf("stage saved %d original step records, want all four", sourceCount)
	}
}

func TestTaskCutoverRecoveryAfterTheLocalStageRollsBack(t *testing.T) {
	t.Parallel()
	const version = taskWorkflowImportsVersion
	st := emptyStore(t)
	ctx := t.Context()
	migrateThrough(t, st, version-1)
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION-209', 'LEGION', 'Retain this issue', 'admitted', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	all := migrationsThrough(t, version)
	all[len(all)-1].SQL += `
		do $$ begin
			if not exists (select from task_workflow_imports where issue = 'LEGION-209') then
				raise exception 'the fault missed the staged issue';
			end if;
			raise exception 'interrupted the transaction after inserting the staged issue';
		end $$;`
	if applied, err := st.pool.pg.Migrate(ctx, all); applied != 0 || err == nil ||
		!strings.Contains(err.Error(), "interrupted the transaction after inserting the staged issue") {
		t.Fatalf("faulted migration applied %d versions and returned %v", applied, err)
	}
	var stageExists, sourceExists, versionRecorded bool
	if err := st.Pool().QueryRow(ctx, `select
		to_regclass('task_workflow_imports') is not null,
		exists(select from issues where key = 'LEGION-209'),
		exists(select from schema_version where version = $1)`, version).Scan(&stageExists, &sourceExists, &versionRecorded); err != nil {
		t.Fatal(err)
	}
	if stageExists || !sourceExists || versionRecorded {
		t.Fatalf("interruption left stage %t, source %t, version %t", stageExists, sourceExists, versionRecorded)
	}
	migrateThrough(t, st, version)
	var converted int
	if err := st.Pool().QueryRow(ctx, `select count(*) from task_workflow_imports where issue = 'LEGION-209'`).Scan(&converted); err != nil || converted != 1 {
		t.Fatalf("recovery staged the issue %d times, error %v", converted, err)
	}
}
