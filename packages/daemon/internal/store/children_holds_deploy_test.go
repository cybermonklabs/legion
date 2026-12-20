package store

import (
	"context"
	"testing"
)

// childrenHoldsVersion is the version of the migration that releases the holds open children kept
// on their parents' work and drops the columns of an issue's wait on its children
// (20261219223719_children_holds).
const childrenHoldsVersion = 20261219223719

// childrenHoldsRelease names the release whose way back that migration's header carries, as a
// failure to read that block names it.
const childrenHoldsRelease = "the release that holds no work for open children"

// legacyAgentWaitsVersion is the migration before the children holds' release
// (20261218200127_legacy_agent_waits), through which these tests migrate the release before.
const legacyAgentWaitsVersion = 20261218200127

// A database the release before wrote holds a parent awaiting its open children with the start of
// its tester held on the issue's wait, and a parent held from its retro for its children. The
// deploy releases both: each task runs at its place, waiting for its agent on a start the
// workflow core owes (agent_wait_effect names the start obligation the migration opens), and each
// issue stands at the phase that place gives.
func TestChildrenHoldDeployReleasesStarts(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, legacyAgentWaitsVersion)
	execAll(t, st,
		`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq,
			children_wait_start, children_wait_task, children_wait_reason, children_wait_since, children_wait_owner)
		 values ('LEGION-801', 'LEGION-801', 'LEGION', 'waiting', 'awaiting_children', 1, 'in_progress', 'A', 1,
			'testing', 'Test the work.', 'child open', now(), 'a')`,
		`insert into issues (key, tree, project, title, phase, held_from, hold_reason, generation, status, rank, last_dispatch_seq)
		 values ('LEGION-802', 'LEGION-802', 'LEGION', 'held', 'held', 'retro', 'children', 1, 'in_progress', 'B', 1)`)
	execAll(t, st, planSQL("LEGION-801", "a:running:step:1")...)
	execAll(t, st, planSQL("LEGION-802", "a:running:retro:0")...)
	execAll(t, st,
		`insert into plan_steps (issue, generation, task, position, role, type, agent_key, agent)
		 values ('LEGION-801', 1, 'a', 1, 'tester', 'testing', 'tester', 'tester'),
		        ('LEGION-802', 1, 'a', 1, 'implementer', 'implementation', 'implementer', 'implementer')`,
		`update plan_tasks set state = 'held', hold_reason = 'children' where issue = 'LEGION-802'`)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	for _, tc := range []struct{ issue, phase string }{{"LEGION-801", "testing"}, {"LEGION-802", "retro"}} {
		var phase, state, wait string
		var effect int64
		err := st.Pool().QueryRow(context.Background(), `select i.phase, t.state, t.step_wait, t.agent_wait_effect
			from issues i join plan_tasks t on t.issue = i.key and t.generation = i.generation where i.key = $1`, tc.issue).
			Scan(&phase, &state, &wait, &effect)
		if err != nil {
			t.Fatalf("read %s after deploy: %v", tc.issue, err)
		}
		if phase != tc.phase || state != "running" || wait != "agent" || effect <= 0 {
			t.Errorf("%s after deploy: phase=%s state=%s wait=%s effect=%d; want phase=%s, running with an owed agent start", tc.issue, phase, state, wait, effect, tc.phase)
		}
	}
}

// The control: an issue a person moved to backlog before the deploy, its task stopped, is still
// in backlog with its task stopped after it. The migration releases only the holds of open
// children.
func TestChildrenHoldDeployKeepsBacklogStopped(t *testing.T) {
	t.Parallel()
	st := emptyStore(t)
	migrateThrough(t, st, legacyAgentWaitsVersion)
	execAll(t, st, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-803', 'LEGION-803', 'LEGION', 'backlog', 'admitted', 1, 'backlog', 'C', 1)`)
	execAll(t, st, planSQL("LEGION-803", "a:stopped::0")...)
	if _, err := st.Migrate(context.Background()); err != nil {
		t.Fatalf("deploy: %v", err)
	}
	var status, state string
	if err := st.Pool().QueryRow(context.Background(), `select i.status, t.state from issues i join plan_tasks t on t.issue = i.key where i.key = 'LEGION-803'`).Scan(&status, &state); err != nil {
		t.Fatal(err)
	}
	if status != "backlog" || state != "stopped" {
		t.Fatalf("backlog after deploy: status=%s task=%s; want backlog and stopped", status, state)
	}
}
