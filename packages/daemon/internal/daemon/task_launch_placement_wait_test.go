package daemon

import (
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
)

// Until the tree the child's issue is placed in is recorded, the launch of its own task starts nothing: it
// reserves no launch and makes no claim, which it would otherwise make in a tree named after the child.
// Once the tree is recorded, the next launch starts the worker there.
func TestAChildsTaskStartsNothingUntilTheTreeItsIssueIsPlacedInIsRecorded(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	ctx := t.Context()
	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'A', 1)`, root); err != nil {
		t.Fatal(err)
	}
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Specs = custodyPlacementSpecs{}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	client := &custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer"}, Current: true}}}
	slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	spawnTrees := func() []string {
		var trees []string
		for _, call := range r.rt.CallsOf("Spawn") {
			trees = append(trees, call.Spec.Tree)
		}
		return trees
	}
	count := func(query string) int {
		var n int
		if err := st.Pool().QueryRow(ctx, query, custodyTestIssue).Scan(&n); err != nil {
			t.Fatalf("count %q for %s: %v", query, custodyTestIssue, err)
		}
		return n
	}

	err = w.launchSelectedTask(ctx, snapshot, slot)
	trees, claims, launches := spawnTrees(), count(`select count(*) from claims where issue = $1`), count(`select count(*) from task_agent_launches where issue = $1`)
	if err != nil || len(trees) != 0 || claims != 0 || launches != 0 {
		t.Fatalf("with no recorded tree for %s the launch returned %v, started workers in trees %v and left %d claims and %d launches, "+
			"want nothing started, claimed or reserved", custodyTestIssue, err, trees, claims, launches)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, $2, 'LEGION', 'Build the fixture', 'implementing', 1, 'in_progress', 'B', 1)`, custodyTestIssue, root); err != nil {
		t.Fatalf("record %s in the tree of %s: %v", custodyTestIssue, root, err)
	}
	err = w.launchSelectedTask(ctx, snapshot, slot)
	trees = spawnTrees()
	var tree string
	if scanErr := st.Pool().QueryRow(ctx, `select tree from claims where issue = $1`, custodyTestIssue).Scan(&tree); scanErr != nil {
		t.Fatalf("read the task claim of %s: %v", custodyTestIssue, scanErr)
	}
	if err != nil || !slices.Equal(trees, []string{root}) || tree != root {
		t.Fatalf("once %s is recorded in tree %s the launch returned %v, started workers in trees %v and claimed in tree %s, want one worker started there",
			custodyTestIssue, root, err, trees, tree)
	}
}
