package store

import (
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func taskWorkflowImportsVersion(t *testing.T) int {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	const suffix = "_task_workflow_imports.up.sql"
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, suffix) })
	if at < 0 {
		t.Fatalf("no embedded migration ends with %q", suffix)
	}
	return all[at].Version
}

func TestTaskCutoverKeepsAJoinedGroupsOrderAndSource(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	importStage := taskWorkflowImportsVersion(t)
	migrateThrough(t, st, importStage-1)
	ctx := t.Context()
	if _, err := st.Pool().Exec(ctx, `
		insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-209', 'LEGION-209', 'LEGION', 'Check a recorded change', 'testing', 1, 'in_progress', 'A', 1);
		insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-209', 1, 1, 'owner', '13723ecd-e060-4e38-844d-c807b20cf201', 'legion-legion-legion-209-architect', now());
		insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state, running_kind, position)
		values ('LEGION-209', 1, 'change', 1, 'Change the entry and check it.', '{}', 'running', 'step', 2),
		       ('LEGION-209', 1, 'publish', 1, 'Publish the result.', array['change'], 'waiting', '', 0);
		insert into plan_steps (issue, generation, task, position, role, type, together)
		values ('LEGION-209', 1, 'change', 1, 'implementer', 'implementation', false),
		       ('LEGION-209', 1, 'change', 2, 'tester', 'testing', false),
		       ('LEGION-209', 1, 'change', 3, 'reviewer', 'review', true),
		       ('LEGION-209', 1, 'publish', 1, 'planner', 'planning', false);
	`); err != nil {
		t.Fatalf("seed legacy group: %v", err)
	}
	migrateThrough(t, st, importStage)
	var raw []byte
	var sourceCount int
	if err := st.Pool().QueryRow(ctx, `select tasks, jsonb_array_length(legacy->'steps')
		from task_workflow_imports where issue = 'LEGION-209'`).Scan(&raw, &sourceCount); err != nil {
		t.Fatal(err)
	}
	var tasks []struct {
		ID      string   `json:"id"`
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
	ids := map[string]string{}
	for _, task := range tasks {
		ids[task.Role] = task.ID
	}
	if ids["implementer"] != "change" || ids["planner"] != "publish" || ids["tester"] == "" || ids["reviewer"] == "" || ids["tester"] == ids["reviewer"] {
		t.Fatalf("conversion changed a published identity or failed to distinguish the sibling checks: %v", ids)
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
	version := taskWorkflowImportsVersion(t)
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
