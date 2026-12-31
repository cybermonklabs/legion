package store

import (
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

// dropsAFenceOnPurpose is a fixture migration above every embedded one. Its statement drops a fence
// trigger that 20261228153458_task_workflow_imports, which carries no way back, makes; its way back
// makes it again.
var dropsAFenceOnPurpose = migrations.Migration{
	Version: 29991231235959,
	Name:    "29991231235959_drops_a_fence_on_purpose.up.sql",
	SQL: `-- 29991231235959_drops_a_fence_on_purpose.up.sql — a fixture: a later migration drops a fence on purpose.
--
-- begin;
-- create trigger task_workflow_imports_truncate_fence before truncate on task_workflow_imports for each statement execute function legion_tree_fence();
-- delete from schema_version where version = 29991231235959;
-- commit;
drop trigger task_workflow_imports_truncate_fence on task_workflow_imports;
`,
}

const dropsAFenceOnPurposeWayBack = `begin;
create trigger task_workflow_imports_truncate_fence before truncate on task_workflow_imports for each statement execute function legion_tree_fence();
delete from schema_version where version = 29991231235959;
commit;`

func withDropsAFenceOnPurpose(t *testing.T) []migrations.Migration {
	t.Helper()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	return append(all, dropsAFenceOnPurpose)
}

// TestALaterMigrationThatDropsAFenceTriggerOnPurposeDropsItAgainAfterTheTreeFenceRunsAgain rolls a
// store below the tree fence and forward again, with a fixture migration above every embedded one
// that drops a fence trigger of a migration without a way back. The tree fence makes that trigger
// again at its place in the order, and the fixture, which the roll forward applies again, drops it
// again: the store ends with the fence triggers of a fresh database with the fixture.
func TestALaterMigrationThatDropsAFenceTriggerOnPurposeDropsItAgainAfterTheTreeFenceRunsAgain(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	fresh := emptyStore(t)
	if _, err := fresh.runMigrations(ctx, withDropsAFenceOnPurpose(t)); err != nil {
		t.Fatalf("migrate a fresh database with the fixture: %v", err)
	}
	want := rowsAsText(t, fresh, fenceTriggerDefinitions)
	hasFence := func(lines []string, name string) bool {
		return slices.ContainsFunc(lines, func(line string) bool {
			return strings.HasPrefix(line, "task_workflow_imports CREATE TRIGGER "+name+" ")
		})
	}
	if hasFence(want, "task_workflow_imports_truncate_fence") || !hasFence(want, "task_workflow_imports_tree_fence") {
		t.Fatalf("a fresh database with the fixture has the fence triggers %q: want task_workflow_imports_tree_fence and not the truncate fence the fixture drops", want)
	}

	st := emptyStore(t)
	if _, err := st.runMigrations(ctx, withDropsAFenceOnPurpose(t)); err != nil {
		t.Fatalf("migrate with the fixture: %v", err)
	}
	rollBackBelowTheTreeFence(t, st, dropsAFenceOnPurposeWayBack)
	if _, err := st.runMigrations(ctx, withDropsAFenceOnPurpose(t)); err != nil {
		t.Fatalf("roll forward with the fixture: %v", err)
	}
	if extra, missing := shapeDiff(rowsAsText(t, st, fenceTriggerDefinitions), want); len(extra)+len(missing) > 0 {
		t.Fatalf("after the rollback and the roll forward with the fixture, the fence triggers differ from a fresh database's:\nmissing:\n%s\nextra:\n%s",
			strings.Join(missing, "\n"), strings.Join(extra, "\n"))
	}
}

// makesAFenceLater is a fixture migration above every embedded one that carries no way back and
// fences task_workflow_imports, a table that stays across a rollback below the tree fence.
var makesAFenceLater = migrations.Migration{
	Version: 29991231235958,
	Name:    "29991231235958_makes_a_fence_later.up.sql",
	SQL: `-- 29991231235958_makes_a_fence_later.up.sql — a fixture: a later migration fences a table that stays.
--
-- It carries no way back.
create trigger task_workflow_imports_later_fence after insert on task_workflow_imports
  for each row execute function legion_tree_fence('issue', 'issue');
`,
}

// TestTheTreeFenceRunsAgainWithoutTheFenceOfAMigrationNotYetRecorded rolls a store of the embedded
// migrations below the tree fence, then forward to a release that also holds a fixture migration
// with no way back that fences a table the rollback kept. The tree fence's rerun must leave that
// trigger to the fixture, which the store has not recorded yet: made at the fence's place, the
// fixture's own create trigger would fail on the roll forward.
func TestTheTreeFenceRunsAgainWithoutTheFenceOfAMigrationNotYetRecorded(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	withFixture := func() []migrations.Migration {
		all, err := migrations.All()
		if err != nil {
			t.Fatalf("read the embedded migrations: %v", err)
		}
		return append(all, makesAFenceLater)
	}
	fresh := emptyStore(t)
	if _, err := fresh.runMigrations(ctx, withFixture()); err != nil {
		t.Fatalf("migrate a fresh database with the fixture: %v", err)
	}
	want := rowsAsText(t, fresh, fenceTriggerDefinitions)
	if !slices.ContainsFunc(want, func(line string) bool {
		return strings.HasPrefix(line, "task_workflow_imports CREATE TRIGGER task_workflow_imports_later_fence ")
	}) {
		t.Fatalf("a fresh database with the fixture has the fence triggers %q, without the fixture's", want)
	}

	st := emptyStore(t)
	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate to this release: %v", err)
	}
	rollBackBelowTheTreeFence(t, st)
	if _, err := st.runMigrations(ctx, withFixture()); err != nil {
		t.Fatalf("roll forward to a release with the fixture: %v", err)
	}
	if extra, missing := shapeDiff(rowsAsText(t, st, fenceTriggerDefinitions), want); len(extra)+len(missing) > 0 {
		t.Fatalf("after the rollback and the roll forward to a release with the fixture, the fence triggers differ from a fresh database's:\nmissing:\n%s\nextra:\n%s",
			strings.Join(missing, "\n"), strings.Join(extra, "\n"))
	}
}

// TestEachFenceTriggerMentionOfAMigrationWithNoWayBackAboveTheTreeFenceIsAStatementItsRerunMakes
// counts the mentions of legion_tree_fence outside the comment lines of each embedded migration
// above the tree fence that carries no way back. Each must be a literal create trigger statement
// that migrations.FenceTriggersMadeBy finds, so that the tree fence's rerun makes it again; a
// trigger made in another form would stay dropped after a rollback below the fence.
func TestEachFenceTriggerMentionOfAMigrationWithNoWayBackAboveTheTreeFenceIsAStatementItsRerunMakes(t *testing.T) {
	t.Parallel()
	all, err := migrations.All()
	if err != nil {
		t.Fatalf("read the embedded migrations: %v", err)
	}
	found := 0
	for _, migration := range all {
		if migration.Version <= treeFenceVersion {
			continue
		}
		if _, err := migrations.WayBack(migration.Version); !errors.Is(err, migrations.ErrNoWayBack) {
			continue
		}
		mentions := 0
		for line := range strings.SplitSeq(migration.SQL, "\n") {
			if !strings.HasPrefix(strings.TrimSpace(line), "--") {
				mentions += strings.Count(line, "legion_tree_fence")
			}
		}
		made := migrations.FenceTriggersMadeBy(migration)
		if len(made) != mentions {
			t.Errorf("%s carries no way back and mentions legion_tree_fence %d times outside its comments, and %d of them are create trigger statements that the tree fence's rerun makes again",
				migration.Name, mentions, len(made))
		}
		found += len(made)
	}
	kept := migrations.FenceTriggersWithNoWayBack(all)
	if found == 0 || !slices.ContainsFunc(kept, func(trigger migrations.FenceTrigger) bool {
		return trigger.Table == "task_workflow_imports" && trigger.Name == "task_workflow_imports_tree_fence"
	}) {
		t.Fatalf("found %d fence trigger statements in the migrations without a way back, and the rerun makes %d, without task_workflow_imports_tree_fence: the count could not see the fault", found, len(kept))
	}
}

// TestTheFenceTriggersOfMigrationsWithNoWayBackLeaveOutOneALaterSuchMigrationDrops reads fixture
// migrations: one above the tree fence with no way back makes two fence triggers, one with a way
// back makes another, and a later one with no way back drops one of the first two. Only the
// trigger that no later such migration drops comes back with the tree fence's rerun.
func TestTheFenceTriggersOfMigrationsWithNoWayBackLeaveOutOneALaterSuchMigrationDrops(t *testing.T) {
	t.Parallel()
	noWayBack := "-- a fixture.\n--\n-- It carries no way back.\n"
	got := migrations.FenceTriggersWithNoWayBack([]migrations.Migration{
		{Version: treeFenceVersion, Name: "fence", SQL: noWayBack + "create trigger z_tree_fence after insert on z for each row execute function legion_tree_fence('issue', 'issue');\n"},
		{Version: treeFenceVersion + 1, Name: "a", SQL: noWayBack +
			"create table a (issue text);\n" +
			"-- create trigger quoted_tree_fence after insert on quoted for each row execute function legion_tree_fence('issue', 'issue');\n" +
			"create trigger a_tree_fence after insert or update or delete on a\n  for each row execute function legion_tree_fence('issue', 'issue');\n" +
			"create trigger a_truncate_fence before truncate on a\n  for each statement execute function legion_tree_fence();\n"},
		{Version: treeFenceVersion + 2, Name: "b", SQL: "-- a fixture.\n--\n-- begin;\n-- drop table b;\n-- commit;\n" +
			"create table b (issue text);\ncreate trigger b_tree_fence after insert on b for each row execute function legion_tree_fence('issue', 'issue');\n"},
		{Version: treeFenceVersion + 3, Name: "c", SQL: noWayBack + "drop trigger if exists a_truncate_fence on a;\n"},
	})
	want := []migrations.FenceTrigger{{Version: treeFenceVersion + 1, Table: "a", Name: "a_tree_fence",
		Statement: "create trigger a_tree_fence after insert or update or delete on a\n  for each row execute function legion_tree_fence('issue', 'issue');"}}
	if !slices.Equal(got, want) {
		t.Fatalf("the fence triggers of the migrations with no way back = %+v, want %+v", got, want)
	}
}
