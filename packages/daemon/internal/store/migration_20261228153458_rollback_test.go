package store

import (
	"strings"
	"testing"
)

const (
	taskImportRollbackRefusal = "LGW05"
	taskFenceTriggersVersion  = 20261231045510
)

const noPlanSeed = `
	insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
	values ('LEGION-211', 'LEGION-211', 'LEGION', 'Plan a recorded change', 'planning', 1, 'in_progress', 'B', 1);
`

const savedRequest = `update task_workflow_imports set payload = coalesce(payload,
	jsonb_build_object('import_id', import_id::text, 'plan', jsonb_build_object('id', issue || '/1'), 'attempts', '[]'::jsonb))
	where issue = 'LEGION-209'`

const savedRequestWithNothingToSend = `update task_workflow_imports set payload = coalesce(payload,
	jsonb_build_object('import_id', import_id::text, 'attempts', '[]'::jsonb))
	where issue = 'LEGION-211'`

const taskTeamAfterTheUpgrade = `insert into task_issue_custody (issue) values ('LEGION-310')`

const takeAfterTheUpgrade = `insert into task_take_requests (issue, task_key, team_run, readiness_revision)
	select issue, 'change', team_run, 1 from task_issue_custody where issue = 'LEGION-310'`

const launchAfterTheUpgrade = `insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token)
	select issue, 'change', team_run, '7a1d4c52-5d8e-4f0b-9c1e-2b6f3a9d8e10', 1, 'claim-legion-310' from task_issue_custody where issue = 'LEGION-310'`

// TestARollbackPastTheTaskWorkflowImportRefusesWhileDispatchHasOrMayHaveTheWork runs the ways back of a
// rollback from this release to the release before 20261228153458_task_workflow_imports, in the one
// grouped transaction that the header of 20261228153509_issue_stopped_by asks for, from each state a
// store can hold after the upgrade. docs/rollbacks/20261228153458_task_workflow_imports.md: "Once a
// project's work is in Dispatch's task workflow, Dispatch holds its current work, and no earlier
// release can take it back." Where Dispatch has or may have the work, the group must refuse with
// SQLSTATE LGW05, name the project and leave the store as it was; where it cannot, the group must run.
func TestARollbackPastTheTaskWorkflowImportRefusesWhileDispatchHasOrMayHaveTheWork(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		seed    string
		state   func(t *testing.T, st *Store)
		refused bool
	}{
		{name: "Dispatch answered the import", seed: legacyGroupSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, savedRequest)
			completeTheImport(t, st, "LEGION-209", []byte(`{}`))
		}},
		{name: "the daemon saved the request and lost the answer", seed: legacyGroupSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, savedRequest)
		}},
		{name: "a task was taken after the upgrade", seed: legacyGroupSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, taskTeamAfterTheUpgrade, takeAfterTheUpgrade)
		}},
		{name: "a task was launched after the upgrade", seed: legacyGroupSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, taskTeamAfterTheUpgrade, launchAfterTheUpgrade)
		}},
		{name: "the import sent nothing for an issue still in the workflow", seed: noPlanSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, savedRequestWithNothingToSend)
			completeTheImport(t, st, "LEGION-211", nil)
		}},
		{name: "the import sent nothing for an issue that left the workflow", seed: noPlanSeed, state: func(t *testing.T, st *Store) {
			execAll(t, st, savedRequestWithNothingToSend)
			completeTheImport(t, st, "LEGION-211", nil)
			execAll(t, st, `update issues set status = 'icebox' where key = 'LEGION-211'`)
		}},
		{name: "an issue was recorded after the upgrade", seed: noPlanSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, `update issues set status = 'icebox' where key = 'LEGION-211'`)
			recordIssue(t, st, "LEGION-310", "LEGION")
		}},
		{name: "the import is only prepared", seed: legacyGroupSeed, state: func(*testing.T, *Store) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			migrateThrough(t, st, taskWorkflowImportsVersion-1)
			execAll(t, st, tc.seed)
			if _, err := st.Migrate(t.Context()); err != nil {
				t.Fatalf("upgrade to this release: %v", err)
			}
			if got := rowsAsText(t, st, `select issue from task_workflow_imports`); len(got) != 1 {
				t.Fatalf("the upgrade staged imports of %v, want one", got)
			}
			tc.state(t, st)
			before := schemaShape(t, st)
			held := rowsAsText(t, st, heldTaskWork)
			_, err := openWayBackConn(t, st).run(t, stopTargetChain(t, taskWorkflowImportsVersion-1), "LEGION")
			if !tc.refused {
				if err != nil {
					t.Fatalf("the ways back of a rollback past the task import refused (SQLSTATE %q) where Dispatch cannot hold the work: %v", refusedWith(err), err)
				}
				return
			}
			if err == nil {
				t.Fatalf("the ways back of a rollback past the task import ran with no refusal where Dispatch has or may have LEGION's work")
			}
			if refusedWith(err) != taskImportRollbackRefusal || !strings.Contains(err.Error(), "LEGION") {
				t.Fatalf("the rollback past the task import refused with %v (SQLSTATE %q), want SQLSTATE %s naming LEGION", err, refusedWith(err), taskImportRollbackRefusal)
			}
			if extra, missing := shapeDiff(schemaShape(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("after the refusal the schema differs from the store before the rollback:\nmissing:\n%s\nextra:\n%s", strings.Join(missing, "\n"), strings.Join(extra, "\n"))
			}
			if extra, missing := shapeDiff(rowsAsText(t, st, heldTaskWork), held); len(extra)+len(missing) > 0 {
				t.Fatalf("after the refusal the task work rows differ:\nmissing:\n%s\nextra:\n%s", strings.Join(missing, "\n"), strings.Join(extra, "\n"))
			}
		})
	}
	t.Run("a reopened issue's old plan is staged on the next upgrade", func(t *testing.T) {
		t.Parallel()
		st := emptyStore(t)
		migrateThrough(t, st, taskWorkflowImportsVersion-1)
		execAll(t, st, noPlanSeed)
		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatalf("upgrade to this release: %v", err)
		}
		execAll(t, st, savedRequestWithNothingToSend)
		completeTheImport(t, st, "LEGION-211", nil)
		execAll(t, st, `update issues set status = 'icebox' where key = 'LEGION-211'`)
		if _, err := openWayBackConn(t, st).run(t, stopTargetChain(t, taskWorkflowImportsVersion-1), "LEGION"); err != nil {
			t.Fatalf("rollback past the empty import: %v", err)
		}
		execAll(t, st, `
			update issues set status = 'in_progress' where key = 'LEGION-211';
			insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
			values ('LEGION-211', 1, 1, 'owner', '13723ecd-e060-4e38-844d-c807b20cf201', 'legion-legion-legion-211-architect', now());
			insert into plan_tasks (issue, generation, task, plan_version, block_text, needs, state)
			values ('LEGION-211', 1, 'reopen', 1, 'Plan the reopened issue.', '{}', 'waiting');
			insert into plan_steps (issue, generation, task, position, role, type)
			values ('LEGION-211', 1, 'reopen', 1, 'planner', 'planning');
		`)
		if _, err := st.Migrate(t.Context()); err != nil {
			t.Fatalf("roll forward after reopening the issue: %v", err)
		}
		got := rowsAsText(t, st, `select task->>'id' from task_workflow_imports i
			cross join lateral jsonb_array_elements(i.tasks) task
			where i.issue = 'LEGION-211' and i.imported_at is null`)
		if len(got) != 1 || got[0] != "reopen" {
			t.Fatalf("the upgrade staged pending tasks %v for the reopened issue, want [reopen]", got)
		}
	})
}

const heldTaskWork = `select 'import ' || issue || ' ' || coalesce(payload::text, '') || ' ' || coalesce(receipt::text, '') || ' ' || (imported_at is not null)::text from task_workflow_imports
	union all select 'take ' || issue || ' ' || task_key from task_take_requests
	union all select 'launch ' || issue || ' ' || task_key from task_agent_launches`

func completeTheImport(t *testing.T, st *Store, issue string, receipt []byte) {
	t.Helper()
	staged := rowsAsText(t, st, `select import_id::text from task_workflow_imports where issue = $1`, issue)
	if len(staged) != 1 {
		t.Fatalf("the upgrade staged %v imports of %s, want one", staged, issue)
	}
	if err := CompleteTaskWorkflowImport(t.Context(), st.Pool(), issue, staged[0], receipt, nil); err != nil {
		t.Fatalf("complete the import of %s: %v", issue, err)
	}
}

// TestARollbackBelowTheTreeFenceAndEachRollForwardLeaveTheSchemaOfAFreshDatabase runs the ways back of
// a rollback below 20261222035058_tree_fence, whose way back drops legion_tree_fence() with cascade and
// with it the fence triggers of the tables of 20261228153458_task_workflow_imports and
// 20261228153502_task_launch_custody, which carry no way back and stay recorded. Each way forward must
// leave the schema of a fresh database: straight to this release, through the release before the task
// import, and from a store that the release before 20261231045510_task_fence_triggers rolled forward.
func TestARollbackBelowTheTreeFenceAndEachRollForwardLeaveTheSchemaOfAFreshDatabase(t *testing.T) {
	t.Parallel()
	fresh := emptyStore(t)
	if _, err := fresh.Migrate(t.Context()); err != nil {
		t.Fatalf("migrate a fresh database: %v", err)
	}
	want := schemaShape(t, fresh)
	for _, tc := range []struct {
		name    string
		before  int
		between int
	}{
		{name: "straight to this release"},
		{name: "through the release before the task import", between: taskWorkflowImportsVersion - 1},
		{name: "from a store that the release before rolled forward", before: taskFenceTriggersVersion - 1, between: taskFenceTriggersVersion - 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st := emptyStore(t)
			if tc.before == 0 {
				if _, err := st.Migrate(t.Context()); err != nil {
					t.Fatalf("migrate to this release: %v", err)
				}
			} else {
				migrateThrough(t, st, tc.before)
			}
			runTheWaysBack(t, openWayBackConn(t, st), treeFenceVersion-1, 0, "LEGION")
			if tc.between != 0 {
				migrateThrough(t, st, tc.between)
			}
			if tc.before != 0 {
				if got := rowsAsText(t, st, `select tgname from pg_trigger where tgname = 'task_workflow_imports_tree_fence'`); len(got) != 0 {
					t.Fatalf("the release before rolled forward with task_workflow_imports_tree_fence in place: the test could not see the fault")
				}
			}
			if _, err := st.Migrate(t.Context()); err != nil {
				t.Fatalf("roll forward to this release: %v", err)
			}
			if extra, missing := shapeDiff(schemaShape(t, st), want); len(extra)+len(missing) > 0 {
				t.Fatalf("after the rollback below the tree fence and the roll forward, the schema differs from a fresh database's:\nmissing:\n%s\nextra:\n%s",
					strings.Join(missing, "\n"), strings.Join(extra, "\n"))
			}
		})
	}
}
