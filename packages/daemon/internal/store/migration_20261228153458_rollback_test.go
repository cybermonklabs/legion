package store

import (
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// TestARollbackPastTheTaskWorkflowImportIsRefusedOnceDispatchHoldsTheWork runs the ways back of a
// rollback from this release to the release before the task import, as
// docs/kubernetes/the-ways-back-a-rollback-runs.md prints and runs them: the way back of each
// migration the store recorded and the target does not hold, newest first, and nothing for a
// migration that carries no way back. The release before #13801 holds every migration below
// 20261228153458_task_workflow_imports and none from it up (git ls-tree 993265ea55fd^1).
//
// docs/rollbacks/20261228153458_task_workflow_imports.md: "Do not roll back a project past
// 20261228153458_task_workflow_imports. Once a project's work is in Dispatch's task workflow,
// Dispatch holds its current work, and no earlier release can take it back." So once Dispatch has
// taken a project's import, a way back must refuse the rollback before it passes the import, and
// the import must stay recorded with the work it holds.
func TestARollbackPastTheTaskWorkflowImportIsRefusedOnceDispatchHoldsTheWork(t *testing.T) {
	t.Parallel()
	st, all, importStage, releaseBefore := withAStagedTaskImport(t)
	staged := rowsAsText(t, st, `select import_id::text from task_workflow_imports where issue = 'LEGION-209'`)
	if len(staged) != 1 {
		t.Fatalf("the upgrade staged %v imports of LEGION-209, want one", staged)
	}
	if err := CompleteTaskWorkflowImport(t.Context(), st.Pool(), "LEGION-209", staged[0], []byte(`{}`), nil); err != nil {
		t.Fatalf("record Dispatch's receipt of the import: %v", err)
	}
	imported := `select issue from task_workflow_imports where imported_at is not null`
	if got := rowsAsText(t, st, imported); !slices.Equal(got, []string{"LEGION-209"}) {
		t.Fatalf("Dispatch holds the imported work of %v, want LEGION-209", got)
	}

	chain, err := migrations.WaysBackAbove(releaseBefore)
	if err != nil {
		t.Fatalf("read the ways back above %d: %v", releaseBefore, err)
	}
	if len(chain) == 0 {
		t.Fatalf("no migration above %d carries a way back, so the rollback would run nothing", releaseBefore)
	}
	conn := openWayBackConn(t, st)
	var refusal error
	refusedBy, refusedAt := "", 0
	for _, wayBack := range chain {
		if _, err := conn.run(t, wayBack.Block, "LEGION"); err != nil {
			refusal, refusedBy, refusedAt = err, wayBack.Name, wayBack.Version
			break
		}
	}

	if refusal == nil {
		left := rowsAsText(t, st, `select version::text from schema_version where version >= $1 order by version`, importStage)
		t.Fatalf("all %d ways back of a rollback to the release before %d ran with no refusal while Dispatch holds LEGION-209's imported work; "+
			"the store still records %s, and %d row(s) of task_workflow_imports remain; "+
			"docs/rollbacks/20261228153458_task_workflow_imports.md says do not roll back past it, and no way back refuses it",
			len(chain), importStage, strings.Join(recordedMigrationNames(t, all, left), ", "), len(rowsAsText(t, st, `select issue from task_workflow_imports`)))
	}
	if !strings.Contains(refusal.Error(), "task_workflow_imports") || refusedWith(refusal) != taskImportRollbackRefusal {
		t.Fatalf("the way back of %s refused with %v (SQLSTATE %q), which does not name task_workflow_imports with SQLSTATE %s: it may be a refusal for another reason",
			refusedBy, refusal, refusedWith(refusal), taskImportRollbackRefusal)
	}
	t.Logf("the way back of %s refused the rollback: %v", refusedBy, refusal)
	var kept []string
	for _, migration := range all {
		if migration.Version >= importStage && migration.Version <= refusedAt {
			kept = append(kept, strconv.Itoa(migration.Version))
		}
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version between $1 and $2 order by version`, importStage, refusedAt); !slices.Equal(got, kept) {
		t.Fatalf("after the refusal the store records %v from the task import to the refusing way back, want each of %v: a way back of the change that brought the import ran before the refusal",
			recordedMigrationNames(t, all, got), recordedMigrationNames(t, all, kept))
	}
	if got := rowsAsText(t, st, imported); !slices.Equal(got, []string{"LEGION-209"}) {
		t.Fatalf("after the refusal Dispatch's imported work is %v, want LEGION-209 kept", got)
	}
}

// TestARollbackPastTheTaskWorkflowImportRunsWhileDispatchHasNotTakenTheImport runs the ways back of
// a rollback from this release to the release before the task import, as
// TestARollbackPastTheTaskWorkflowImportIsRefusedOnceDispatchHoldsTheWork does, while LEGION-209's
// import is only staged: Dispatch has not taken it (imported_at is null).
// docs/rollbacks/20261228153458_task_workflow_imports.md: "A store with no such import rolls back
// past this migration." No way back may refuse.
func TestARollbackPastTheTaskWorkflowImportRunsWhileDispatchHasNotTakenTheImport(t *testing.T) {
	t.Parallel()
	st, _, _, releaseBefore := withAStagedTaskImport(t)
	if got := rowsAsText(t, st, `select issue from task_workflow_imports where imported_at is null`); !slices.Equal(got, []string{"LEGION-209"}) {
		t.Fatalf("the upgrade staged %v imports that Dispatch has not taken, want LEGION-209: the rollback could not meet a staged import", got)
	}
	chain, err := migrations.WaysBackAbove(releaseBefore)
	if err != nil {
		t.Fatalf("read the ways back above %d: %v", releaseBefore, err)
	}
	conn := openWayBackConn(t, st)
	for _, wayBack := range chain {
		if _, err := conn.run(t, wayBack.Block, "LEGION"); err != nil {
			t.Fatalf("the way back of %s refused a rollback while Dispatch has not taken LEGION-209's import (SQLSTATE %q): %v",
				wayBack.Name, refusedWith(err), err)
		}
	}
}

// withAStagedTaskImport migrates a store to the release before the task import, gives it the
// running work of LEGION-209, and upgrades it to this release, which stages LEGION-209's import.
// It answers the store, the embedded migrations, the task import's version and the version of the
// release before it.
func withAStagedTaskImport(t *testing.T) (st *Store, all []migrations.Migration, importStage, releaseBefore int) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return strings.HasSuffix(m.Name, "_task_workflow_imports.up.sql") })
	if at < 1 {
		t.Fatalf("no embedded migration with a migration below it ends with _task_workflow_imports.up.sql (index %d)", at)
	}
	importStage, releaseBefore = all[at].Version, all[at-1].Version

	st = emptyStore(t)
	migrateThrough(t, st, releaseBefore)
	execAll(t, st, `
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
	`)
	if _, err := st.Migrate(t.Context()); err != nil {
		t.Fatalf("upgrade to this release: %v", err)
	}
	return st, all, importStage, releaseBefore
}

// taskImportRollbackRefusal is the SQLSTATE of the refusal of a rollback past the task import.
const taskImportRollbackRefusal = "LGW05"

// fenceTriggerDefinitions answers each fence trigger of the store's schema, with its table and the
// statement that makes it.
const fenceTriggerDefinitions = `select c.relname || ' ' || pg_get_triggerdef(t.oid) from pg_trigger t join pg_class c on c.oid = t.tgrelid
	where c.relnamespace = current_schema()::regnamespace and not t.tgisinternal
	and t.tgfoid = 'legion_tree_fence()'::regprocedure order by 1`

// releaseBeforeTheTreeFence answers the newest migration below 20261222035058_tree_fence.
func releaseBeforeTheTreeFence(t *testing.T, all []migrations.Migration) int {
	t.Helper()
	at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == treeFenceVersion })
	if at < 1 {
		t.Fatalf("the tree fence %d has no migration below it", treeFenceVersion)
	}
	return all[at-1].Version
}

// rollBackBelowTheTreeFence runs, newest first, the given ways back and then each embedded way back
// above the release before the tree fence, as docs/kubernetes/the-ways-back-a-rollback-runs.md
// runs them, and fails on any refusal: the store holds no imported work.
func rollBackBelowTheTreeFence(t *testing.T, st *Store, first ...string) {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	chain, err := migrations.WaysBackAbove(releaseBeforeTheTreeFence(t, all))
	if err != nil {
		t.Fatalf("read the ways back above the tree fence: %v", err)
	}
	if !slices.ContainsFunc(chain, func(wayBack migrations.MigrationWayBack) bool { return wayBack.Version == treeFenceVersion }) {
		t.Fatalf("the %d ways back above the release before the tree fence do not hold the tree fence's", len(chain))
	}
	conn := openWayBackConn(t, st)
	for _, block := range first {
		if _, err := conn.run(t, block, "LEGION"); err != nil {
			t.Fatalf("run the way back %q: %v", block, err)
		}
	}
	for _, wayBack := range chain {
		if _, err := conn.run(t, wayBack.Block, "LEGION"); err != nil {
			t.Fatalf("the way back of %s refused a rollback of a store that holds no imported work: %v", wayBack.Name, err)
		}
	}
	if got := rowsAsText(t, st, `select version::text from schema_version where version = $1`, treeFenceVersion); len(got) != 0 {
		t.Fatalf("after the ways back the store still records the tree fence: %v", got)
	}
}

// TestARollbackBelowTheTreeFenceAndItsRollForwardFenceEveryTableAFreshDatabaseFences runs the ways
// back of a rollback to the release before 20261222035058_tree_fence on a store of this release
// with no imported work, then rolls forward. The tree fence's way back drops legion_tree_fence()
// with cascade, which drops the fence triggers of every table, also those that #13801's
// migrations without a way back made (task_workflow_imports and the others). Those migrations stay
// recorded, so the roll forward does not apply them again. The rollback must run with no refusal,
// and the roll forward must leave every fence trigger that a fresh database has, and no other.
func TestARollbackBelowTheTreeFenceAndItsRollForwardFenceEveryTableAFreshDatabaseFences(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fresh := emptyStore(t)
	if _, err := fresh.Migrate(ctx); err != nil {
		t.Fatalf("migrate a fresh database: %v", err)
	}
	want := rowsAsText(t, fresh, fenceTriggerDefinitions)
	if !slices.ContainsFunc(want, func(line string) bool {
		return strings.HasPrefix(line, "task_workflow_imports CREATE TRIGGER task_workflow_imports_tree_fence ")
	}) {
		t.Fatalf("a fresh database has %d fence triggers, and task_workflow_imports_tree_fence is not among them: the comparison could not see the fault", len(want))
	}

	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate to this release: %v", err)
	}
	rollBackBelowTheTreeFence(t, st)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("roll forward after the rollback: %v", err)
	}
	if extra, missing := shapeDiff(rowsAsText(t, st, fenceTriggerDefinitions), want); len(extra)+len(missing) > 0 {
		t.Fatalf("after a rollback below the tree fence and the roll forward, %d fence triggers that a fresh database has are missing, and %d it lacks are made:\nmissing:\n%s\nextra:\n%s",
			len(missing), len(extra), strings.Join(missing, "\n"), strings.Join(extra, "\n"))
	}
}

func recordedMigrationNames(t *testing.T, all []migrations.Migration, versions []string) []string {
	t.Helper()
	out := make([]string, 0, len(versions))
	for _, text := range versions {
		version, err := strconv.Atoi(text)
		if err != nil {
			t.Fatalf("schema_version holds %q: %v", text, err)
		}
		at := slices.IndexFunc(all, func(m migrations.Migration) bool { return m.Version == version })
		if at < 0 {
			out = append(out, text)
			continue
		}
		out = append(out, strings.TrimSuffix(all[at].Name, ".up.sql"))
	}
	return out
}
