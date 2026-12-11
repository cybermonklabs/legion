package store

import (
	"slices"
	"strings"
	"testing"
)

const planStepDeclaredKeyVersion = 20261211144945

// A declaration is absent before this migration, empty on every existing step after it, and
// writable without changing the fresh effective agent. The way back drops only that column and
// its version, runs twice even after plan_steps is dropped, and lets a roll forward add it empty.
// One-site control in migrations/20261211144945_plan_step_declared_key.up.sql:
// old: -- delete from schema_version where version = 20261211144945;
// new: -- delete from schema_version where version = 0;
// The version assertion fails with "the way back must delete the declared-key version".
func TestPlanStepDeclaredKeyMigrationAndItsWayBackKeepTheFreshAgent(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := emptyStore(t)
	migrateThrough(t, st, planStepDeclaredKeyVersion-1)
	seedPlanSteps(t, st, "LEGION-208", 1, [2]string{"implementer", "build"}, [2]string{"reviewer", "judge"})
	seedPlanSteps(t, st, "LEGION-209", 2, [2]string{"tester", ""})
	exec := func(statement string) {
		t.Helper()
		if _, err := st.Pool().Exec(ctx, statement); err != nil {
			t.Fatalf("execute %s: %v", statement, err)
		}
	}
	if _, err := st.Pool().Exec(ctx, `select declared_key from plan_steps`); err == nil || !strings.Contains(err.Error(), "declared_key") {
		t.Fatalf("reading declared_key before the migration = %v, want the unknown-column negative control", err)
	}
	migrateThrough(t, st, planStepDeclaredKeyVersion)
	if got := rowsAsText(t, st, `select declared_key from plan_steps order by issue, generation, task, position`); !slices.Equal(got, []string{"", "", ""}) {
		t.Fatalf("every existing step must start with an empty declaration: %q", got)
	}
	if got := rowsAsText(t, st, `select is_nullable || ':' || column_default from information_schema.columns
		where table_schema = current_schema() and table_name = 'plan_steps' and column_name = 'declared_key'`); !slices.Equal(got, []string{"NO:''::text"}) {
		t.Fatalf("declared_key must be non-null text with an empty default: %v", got)
	}
	exec(`update plan_steps set agent = 'reviewer-2', agent_key = '', declared_key = 'judge' where issue = 'LEGION-208' and position = 2`)
	if got := rowsAsText(t, st, `select agent || ':' || agent_key || ':' || declared_key from plan_steps where issue = 'LEGION-208' and position = 2`); !slices.Equal(got, []string{"reviewer-2::judge"}) {
		t.Fatalf("the written declaration must survive beside the fresh identity: %v", got)
	}
	back := wayBackOf(t, planStepDeclaredKeyVersion, "the declaration before a fresh step agent")
	exec(back)
	exec(back)
	if got := rowsAsText(t, st, `select column_name from information_schema.columns where table_schema = current_schema()
		and table_name = 'plan_steps' and column_name = 'declared_key'`); len(got) != 0 {
		t.Fatalf("the way back must drop declared_key: %v", got)
	}
	if got := timesRecorded(t, st, planStepDeclaredKeyVersion); got != 0 {
		t.Fatalf("the way back must delete the declared-key version: %d", got)
	}
	if got := rowsAsText(t, st, `select agent || ':' || agent_key from plan_steps where issue = 'LEGION-208' and position = 2`); !slices.Equal(got, []string{"reviewer-2:"}) {
		t.Fatalf("the way back must never restore the declared agent: %v", got)
	}
	// The earlier release names every column it writes and therefore writes the default.
	seedPlanSteps(t, st, "LEGION-210", 1, [2]string{"reviewer", ""})
	migrateThrough(t, st, planStepDeclaredKeyVersion)
	if got := rowsAsText(t, st, `select declared_key from plan_steps order by issue, generation, task, position`); !slices.Equal(got, []string{"", "", "", ""}) {
		t.Fatalf("roll-forward must add empty declarations rather than restore discarded ones: %q", got)
	}
	if got := rowsAsText(t, st, `select agent || ':' || agent_key from plan_steps where issue = 'LEGION-208' and position = 2`); !slices.Equal(got, []string{"reviewer-2:"}) {
		t.Fatalf("roll-forward must keep the fresh effective identity: %v", got)
	}
	// Exercise the missing shape the issue_plans way back leaves, not a full release rollback.
	exec(`drop table plan_steps cascade`)
	exec(back)
	exec(back)
	if got := timesRecorded(t, st, planStepDeclaredKeyVersion); got != 0 {
		t.Fatalf("the way back after plan_steps is dropped must delete its version: %d", got)
	}
}
