package daemon

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

// A child's own task launches its worker in the tree its issue is placed in, its root's, not in a tree
// named after the child. A claim in another tree than its issue's is one the outbox's next start for the
// issue ends as carried from that tree (outbox.stopElsewhere), and the task launch then starts it again:
// the worker would start, end and start.
func TestAChildsTaskLaunchesItsWorkerInTheTreeItsIssueIsPlacedIn(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const root = "LEGION-208"
	st := openOutboxStore(t, isolatedOutboxPool(t))
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'A', 1)`, root); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ($1, $2, $2, 'LEGION', 'Build the fixture', 'implementing', 1, 'in_progress', 'B', 1)`, custodyTestIssue, root); err != nil {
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
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	if calls := r.rt.CallsOf("Spawn"); len(calls) != 1 {
		t.Fatalf("runtime launches = %+v, want one worker for the child's task", calls)
	}
	var token, tree string
	if err := st.Pool().QueryRow(ctx, `select token, tree from claims where issue = $1`, custodyTestIssue).Scan(&token, &tree); err != nil {
		t.Fatalf("read the task claim of %s: %v", custodyTestIssue, err)
	}
	if tree != root {
		t.Fatalf("the task claim %s of %s is in tree %s, want its issue's tree %s: the next start for %s would end it as carried from tree %s",
			token, custodyTestIssue, tree, root, custodyTestIssue, tree)
	}
}
