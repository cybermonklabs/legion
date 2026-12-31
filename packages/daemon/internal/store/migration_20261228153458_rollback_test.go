package store

import (
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/testrollback"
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

const savedRequestWithPersonWait = `update task_workflow_imports set payload = coalesce(payload,
	jsonb_build_object('import_id', import_id::text, 'person_wait',
		jsonb_build_object('id', '101c99af-6b27-4d91-9bac-39f1fd2193ef',
			'ask_id', '2cc113c2-d5af-4334-a631-9ed5a6f1f614', 'ask_revision', 2), 'attempts', '[]'::jsonb))
	where issue = 'LEGION-211'`

const saveEmptyImport = `update task_workflow_imports set payload = coalesce(payload,
	jsonb_build_object('import_id', import_id::text, 'attempts', '[]'::jsonb))
	where issue = 'LEGION-211'`

const taskTeamAfterTheUpgrade = `insert into task_issue_custody (issue) values ('LEGION-310')`

const takeAfterTheUpgrade = `insert into task_take_requests (issue, task_key, team_run, readiness_revision)
	select issue, 'change', team_run, 1 from task_issue_custody where issue = 'LEGION-310'`

const launchAfterTheUpgrade = `insert into task_agent_launches (issue, task_key, team_run, attempt, launch, claim_token)
	select issue, 'change', team_run, '7a1d4c52-5d8e-4f0b-9c1e-2b6f3a9d8e10', 1, 'claim-legion-310' from task_issue_custody where issue = 'LEGION-310'`

// liveTesterRun is the tester that the earlier release runs on the second step of legacyGroupSeed's
// change when the upgrade comes: its live claim, which serves that step, and the step's open run.
const liveTesterRun = `
	insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		launch_failures, prompt_failures, prompt_retires, uncertain_streak, serving_generation, served_entry)
	values ('legion-legion-legion-209-tester', 'LEGION', 'LEGION-209', 'LEGION-209', 'tester', 3,
		'session-0123456789abcdef', '', 'working', 0, 0, 0, 0, 1, 1);
	insert into step_starts (issue, generation, task, kind, place, starts, claim, run, entry, branch, role, started_at)
	values ('LEGION-209', 1, 'change', 'step', 2, 1, 'legion-legion-legion-209-tester', 'open', 1, 'legion/LEGION-209', 'tester', now());
`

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
		{name: "the daemon saved a request with only a wait for a person", seed: noPlanSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, savedRequestWithPersonWait)
		}},
		{name: "the daemon saved the request and lost the answer", seed: legacyGroupSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, savedRequest)
		}},
		{name: "a worker's report was staged before the import request was saved", seed: legacyGroupSeed + liveTesterRun, refused: true, state: func(t *testing.T, st *Store) {
			stageTheTesterReport(t, st)
		}},
		{name: "a task was taken after the upgrade", seed: legacyGroupSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, taskTeamAfterTheUpgrade, takeAfterTheUpgrade)
		}},
		{name: "a task was launched after the upgrade", seed: legacyGroupSeed, refused: true, state: func(t *testing.T, st *Store) {
			execAll(t, st, taskTeamAfterTheUpgrade, launchAfterTheUpgrade)
		}},
		{name: "the import sent nothing for an issue still in the workflow", seed: noPlanSeed, refused: true, state: func(t *testing.T, st *Store) {
			completeTheEmptyImport(t, st)
		}},
		{name: "the import sent nothing for an issue that left the workflow", seed: noPlanSeed, state: func(t *testing.T, st *Store) {
			completeTheEmptyImport(t, st)
			execAll(t, st, `update issues set status = 'icebox' where key = 'LEGION-211'`)
		}},
		{name: "an issue was recorded after the upgrade", seed: noPlanSeed, refused: true, state: func(t *testing.T, st *Store) {
			completeTheEmptyImport(t, st)
			execAll(t, st, `update issues set status = 'icebox' where key = 'LEGION-211'`)
			recordIssue(t, st, "LEGION-310", "LEGION")
		}},
		// register_plan refuses while an import is pending (api's TestRegisterPlanWaitsForThePendingTaskImport), so
		// Dispatch holds no plan that this state does not show; a plan registered in it would leave no row here.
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
			before := databaseState(t, st)
			_, err := openWayBackConn(t, st).run(t, testrollback.Grouped(t, taskWorkflowImportsVersion-1, 0, []string{"LEGION"}), "")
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
			if extra, missing := shapeDiff(databaseState(t, st), before); len(extra)+len(missing) > 0 {
				t.Fatalf("after the refusal the database differs from before the rollback:\nmissing:\n%s\nextra:\n%s", strings.Join(missing, "\n"), strings.Join(extra, "\n"))
			}
		})
	}
	for _, tc := range []struct {
		name     string
		finished bool
	}{
		{name: "a reopened issue's old plan is staged after a finished empty import", finished: true},
		{name: "the old plan is staged after a saved but unfinished empty import"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkPlanRecapturedAfterEmptyImport(t, tc.finished)
		})
	}
}

func checkPlanRecapturedAfterEmptyImport(t *testing.T, finished bool) {
	t.Helper()
	st := emptyStore(t)
	migrateThrough(t, st, taskWorkflowImportsVersion-1)
	execAll(t, st, noPlanSeed)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade to this release: %v", err)
	}
	if finished {
		completeTheEmptyImport(t, st)
		execAll(t, st, `update issues set status = 'icebox' where key = 'LEGION-211'`)
	} else {
		execAll(t, st, saveEmptyImport)
	}
	if _, err := openWayBackConn(t, st).run(t, testrollback.Grouped(t, taskWorkflowImportsVersion-1, 0, []string{"LEGION"}), ""); err != nil {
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
		t.Fatalf("roll forward after the earlier release recorded a plan: %v", err)
	}
	got := rowsAsText(t, st, `select task->>'id' from task_workflow_imports i
		cross join lateral jsonb_array_elements(i.tasks) task
		where i.issue = 'LEGION-211' and i.imported_at is null`)
	if len(got) != 1 || got[0] != "reopen" {
		t.Fatalf("the upgrade staged pending tasks %v, want [reopen]", got)
	}
}

func completeTheEmptyImport(t *testing.T, st *Store) {
	t.Helper()
	const issue = "LEGION-211"
	execAll(t, st, saveEmptyImport)
	staged := rowsAsText(t, st, `select import_id::text from task_workflow_imports where issue = $1`, issue)
	if len(staged) != 1 {
		t.Fatalf("the upgrade staged %v imports of %s, want one", staged, issue)
	}
	if err := CompleteTaskWorkflowImport(t.Context(), st.Pool(), issue, staged[0], nil, nil); err != nil {
		t.Fatalf("complete the empty import of %s: %v", issue, err)
	}
}

// stageTheTesterReport stages the completion of liveTesterRun's tester as api's stageLegacyCompletion
// does, while the daemon has not yet saved the import request of its issue.
func stageTheTesterReport(t *testing.T, st *Store) {
	t.Helper()
	facts := report.Facts{Summary: "The change passes its tests", Verdict: "pass", Commit: strings.Repeat("a", 40), Body: "{}"}
	scoped, err := StageLegacyTaskWorkflowReport(t.Context(), st.Pool(), "LEGION-209", "legion-legion-legion-209-tester",
		"session-0123456789abcdef", 3, facts)
	if err != nil || !scoped {
		t.Fatalf("stage the live tester's report before the import request is saved: staged %t, error %v", scoped, err)
	}
	got := rowsAsText(t, st, `select (i.payload is null and i.imported_at is null)::text
		from task_workflow_imports i join task_workflow_import_reports r using (issue)`)
	if len(got) != 1 || got[0] != "true" {
		t.Fatalf("the staged reports stand on imports %v, want one report on an import with no saved request", got)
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
