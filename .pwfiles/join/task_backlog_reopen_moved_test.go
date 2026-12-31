package daemon

import "testing"

// A child's task worker starts in its parent's tree, the child moves to a tree of its own, and a person's
// Backlog move stops it. The stop closes the task and the task opens again while the child is parked (#18392);
// after the person's todo the task's new attempt, of the same team, starts its worker once, in the child's own
// tree and in no other, with its claim moved there (#18515).
func TestAMovedChildsStoppedTaskOpensAgainAndStartsInItsOwnTreeAfterItsTodo(t *testing.T) {
	t.Parallel()
	r := newBacklogReopenRigOf(t, true)
	row, err := r.client.IssueRow(r.ctx, r.issue)
	if err != nil || row.Parent == nil {
		t.Fatalf("premise: %s must be a child in Dispatch: parent set %t, %v", r.issue, row.Parent != nil, err)
	}
	parent := *row.Parent
	if _, err := r.w.pool.Exec(r.ctx, `insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $1, 'LEGION', 'Parent', 'implementing', 1, 'in_progress', 'AZ', 1)`, parent); err != nil {
		t.Fatal(err)
	}
	if _, err := r.w.pool.Exec(r.ctx, `update issues set tree = $2, parent = $2 where key = $1`, r.issue, parent); err != nil {
		t.Fatal(err)
	}
	r.reconcile("to start the task")
	_, original, team := r.attempts()
	for pass := 0; pass < 3 && len(r.rt.CallsOf("Spawn")) == 0; pass++ {
		r.reconcile("to launch the task in the parent's tree")
	}
	if first := movedTaskTrees(r.rt.CallsOf("Spawn")); original == "" || team == "" || len(first) != 1 || first[0] != parent {
		t.Fatalf("premise: the task must start once in the parent's tree %s: attempt %q, team %q, workers started in trees %v",
			parent, original, team, first)
	}

	if _, err := r.w.pool.Exec(r.ctx, `update issues set tree = key, parent = null where key = $1`, r.issue); err != nil {
		t.Fatal(err)
	}
	r.receive(r.move("backlog"))
	if by := r.stoppedBy(); by != r.issue {
		t.Fatalf("the person's Backlog move left %s stopped by %q", r.issue, by)
	}
	if _, err := r.w.pool.Exec(r.ctx, `update task_agent_launches set execution_ended_at = date_trunc('milliseconds', now())
		where attempt = $1::uuid and execution_ended_at is null`, original); err != nil {
		t.Fatal(err)
	}
	r.reconcile("while parked")
	r.openWhileParked(original)

	r.receive(r.move("todo"))
	r.move("in_progress")
	if placed, err := r.w.bootStore.IssueTree(r.ctx, r.issue); err != nil || placed != r.issue {
		t.Fatalf("premise: after its todo %s must still be placed in its own tree: placed in %q, %v", r.issue, placed, err)
	}
	r.reconcile("after the todo")
	all, resumed, resumedTeam := r.attempts()
	if resumed == "" || resumed == original || resumedTeam != team || len(all) != 2 {
		t.Fatalf("after the todo the task has attempts %v with current %q of team %q, want one new attempt of team %s besides %s",
			all, resumed, resumedTeam, team, original)
	}
	mark := movedTaskMark(r.rt)
	for pass := 0; pass < 4 && len(movedTaskStarts(r.rt, mark)) == 0; pass++ {
		r.reconcile("to launch the new attempt")
	}
	_, slot := r.read()
	launch, found, err := r.w.bootStore.LatestTaskLaunch(r.ctx, r.issue, slot.Key, resumed)
	if err != nil || !found {
		t.Fatalf("the new attempt %s has no launch: found %t, %v", resumed, found, err)
	}
	var stored string
	if err := r.w.pool.QueryRow(r.ctx, `select tree from claims where token = $1`, launch.Claim).Scan(&stored); err != nil {
		t.Fatal(err)
	}
	if trees := movedTaskTrees(movedTaskStarts(r.rt, mark)); len(trees) != 1 || trees[0] != r.issue || stored != r.issue {
		t.Fatalf("after the todo the new attempt %s started workers in trees %v and its claim %s is stored in tree %s, want one start and the claim in the child's own tree %s, not in the parent's tree %s",
			resumed, trees, launch.Claim, stored, r.issue, parent)
	}
	t.Logf("attempt %s started in the parent's tree %s; after the move and the stop, attempt %s of team %s started in tree %s",
		original, parent, resumed, team, r.issue)
}
