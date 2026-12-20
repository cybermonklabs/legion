package store

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
)

// memberAgentWaitsVersion is the version of the migration this file tests.
const memberAgentWaitsVersion = 20261220064856

// memberAgentWaitsRelease names the release whose way back the migration's header carries.
const memberAgentWaitsRelease = "the release that keeps a joined step's own agent wait"

// undoMemberAgentWaits runs the way back of the joined steps' agent waits on store, as an operator
// runs each way back newest first before an older one: plan_member_waits holds a foreign key on
// plan_tasks, so a test that runs the way back of the plan tables on a store migrated to this
// release meets the store that order leaves, as undoTaskAttestations does for task_attestations.
func undoMemberAgentWaits(t *testing.T, store *Store) {
	t.Helper()
	if _, err := store.Pool().Exec(context.Background(), wayBackOf(t, memberAgentWaitsVersion, memberAgentWaitsRelease),
		pgx.QueryExecModeSimpleProtocol); err != nil {
		t.Fatalf("run the way back of the joined steps' agent waits: %v", err)
	}
}

// memberWaitsText is each row of plan_member_waits as text, in task and position order.
const memberWaitsText = `select task || ' ' || position::text || ' mark ' || agent_wait_effect::text || ' back ' || start_moved_back::text ||
	' ' || start_reason from plan_member_waits where issue = 'LEGION-208' order by task, position`

// 20261220064856 adds plan_member_waits, a joined step's own wait for its agent. The database is
// migrated through every version below it, with task a written in the columns those versions hold:
// the table is unknown before the migration, which is what shows the fixture is the shape below it.
// The task the migration finds keeps its state and place; a task written in the columns below the
// migration is still written after it. A row of a member's wait is kept, and the checks refuse a
// position below 1 and a mark below 1; a row goes with its task. The way back refuses while a row
// stands, then, drained, drops the table and deletes the version row, leaving the tasks where they
// stood; migrate adds the table again, empty. The way back runs again with no error: where the
// table is gone, and where plan_tasks is gone.
//
// The fault it catches is a way back that drops a standing wait, which the release before cannot
// start, and a row that outlives its task.
func TestMigrationMemberAgentWaits(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := emptyStore(t)
	migrateThrough(t, st, memberAgentWaitsVersion-1)
	exec := func(sql string, args ...any) error {
		_, err := st.Pool().Exec(ctx, sql, args...)
		return err
	}
	if err := exec(`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		values ('LEGION-208', 1, 1, 'owner', 'artifact', 'legion-legion-legion-208-architect', now())`); err != nil {
		t.Fatalf("record the plan of LEGION-208 before the migration: %v", err)
	}
	if err := exec(planTaskBelow, "a", 2); err != nil {
		t.Fatalf("record task a of LEGION-208 before the migration: %v", err)
	}
	if err := exec(`select 1 from plan_member_waits`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a read of plan_member_waits before the migration = %v, want the table unknown: the fixture is not the old shape", err)
	}
	standsBefore := rowsAsText(t, st, planTasksStand)

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate through the joined steps' agent waits: %v", err)
	}
	if got := rowsAsText(t, st, planTasksStand); !slices.Equal(got, standsBefore) {
		t.Fatalf("the tasks after the migration stand %v, want %v, where they stood", got, standsBefore)
	}
	if err := exec(planTaskBelow, "b", 1); err != nil {
		t.Fatalf("the write of task b in the columns below the migration, after it = %v, want it written", err)
	}
	keep := `insert into plan_member_waits (issue, generation, task, position, since, agent_wait_effect, start_moved_back, start_reason)
		values ('LEGION-208', 1, $1, $2, now(), $3, true, 'the steps joined')`
	if err := exec(keep, "a", 3, 7); err != nil {
		t.Fatalf("keep the wait of task a's step 3: %v", err)
	}
	if got := rowsAsText(t, st, memberWaitsText); !slices.Equal(got, []string{"a 3 mark 7 back true the steps joined"}) {
		t.Fatalf("the member waits = %v, want task a's step 3 with mark 7", got)
	}
	for _, c := range []struct {
		position, mark int
		check          string
	}{{0, 7, "plan_member_waits_position_check"}, {3, 0, "plan_member_waits_agent_wait_effect_check"}} {
		if err := exec(keep, "b", c.position, c.mark); err == nil || !strings.Contains(err.Error(), c.check) {
			t.Fatalf("a wait at position %d with mark %d = %v, want the refusal of %s", c.position, c.mark, err, c.check)
		}
	}
	if err := exec(keep, "b", 2, 9); err != nil {
		t.Fatalf("keep the wait of task b's step 2: %v", err)
	}
	if err := exec(`delete from plan_tasks where issue = 'LEGION-208' and task = 'b'`); err != nil {
		t.Fatalf("delete task b: %v", err)
	}
	if got := rowsAsText(t, st, memberWaitsText); !slices.Equal(got, []string{"a 3 mark 7 back true the steps joined"}) {
		t.Fatalf("the member waits after task b went = %v, want task a's alone: a wait goes with its task", got)
	}
	standsWaiting := rowsAsText(t, st, planTasksStand)

	wayBack := wayBackOf(t, memberAgentWaitsVersion, memberAgentWaitsRelease)
	if err := exec(wayBack); err == nil || !strings.Contains(err.Error(), "drain the waits of joined steps") {
		t.Fatalf("the way back with a wait standing = %v, want its refusal", err)
	}
	if err := exec(`delete from plan_member_waits`); err != nil {
		t.Fatalf("drain the joined steps' waits: %v", err)
	}
	for run := 1; run <= 2; run++ {
		if err := exec(wayBack); err != nil {
			t.Fatalf("run %d of the migration's way back: %v", run, err)
		}
	}
	if err := exec(`select 1 from plan_member_waits`); err == nil || !strings.Contains(err.Error(), "does not exist") {
		t.Fatalf("a read of plan_member_waits after the way back = %v, want the table gone", err)
	}
	if got := rowsAsText(t, st, `select count(*)::text from schema_version where version = 20261220064856`); len(got) != 1 || got[0] != "0" {
		t.Fatalf("the version row after the way back = %v, want none", got)
	}
	if got := rowsAsText(t, st, planTasksStand); !slices.Equal(got, standsWaiting) {
		t.Fatalf("the tasks after the way back stand %v, want %v, where they stood", got, standsWaiting)
	}
	if err := exec(planTaskBelow, "c", 1); err != nil {
		t.Fatalf("the write of task c in the columns below the migration, after the way back = %v, want it written", err)
	}

	if _, err := st.Migrate(ctx); err != nil {
		t.Fatalf("migrate again after the way back: %v", err)
	}
	if got := rowsAsText(t, st, memberWaitsText); len(got) != 0 {
		t.Fatalf("the member waits after the roll forward = %v, want none", got)
	}

	if err := exec(wayBack); err != nil {
		t.Fatalf("run the way back to drop the table again: %v", err)
	}
	if err := exec(`drop table plan_tasks cascade`); err != nil {
		t.Fatalf("drop plan_tasks as the way back of 20261117034837 does: %v", err)
	}
	if err := exec(wayBack); err != nil {
		t.Fatalf("the way back once plan_tasks is gone: %v, want each statement to run with no error", err)
	}
}
