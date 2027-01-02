package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A child's own task launches its worker in the tree its issue is placed in, whether the launch creates
// the worker's claim or takes up one that an earlier run of the issue left queued in another tree. A
// claim in another tree than its issue's is one the outbox's next start for the issue ends as carried
// from that tree (outbox.stopElsewhere), and the task launch then starts it again: the worker would
// start, end and start.
func TestAChildsTaskLaunchesItsWorkerInTheTreeItsIssueIsPlacedIn(t *testing.T) {
	t.Parallel()
	const root = "LEGION-208"
	for _, row := range []struct {
		name       string
		placed     string
		leftIn     string
		rootClosed bool
	}{
		{name: "the launch creates the claim", placed: root},
		{name: "a reopened child, its own root now, whose claim is in the old root's tree", placed: custodyTestIssue, leftIn: root, rootClosed: true},
		{name: "a child in its root's tree, whose claim is in a tree of its own", placed: root, leftIn: custodyTestIssue},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := openOutboxStore(t, isolatedOutboxPool(t))
			phase, status, linger := "implementing", "in_progress", (*time.Time)(nil)
			if row.rootClosed {
				until := time.Now().Add(time.Hour)
				phase, status, linger = "done", "done", &until
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
				values ($1, 'LEGION', $1, 'Root', $2, 1, $3, 'A', 1, $4)`, root, phase, status, linger); err != nil {
				t.Fatal(err)
			}
			if _, err := st.Pool().Exec(ctx, `insert into issues (key, tree, parent, project, title, phase, generation, status, rank, last_dispatch_seq)
				values ($1, $2, $3, 'LEGION', 'Build the fixture', 'implementing', 1, 'in_progress', 'B', 1)`, custodyTestIssue, row.placed, root); err != nil {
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
			worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
			var generation uint64
			if row.leftIn != "" {
				generation = 1
				if _, err := st.PutClaim(ctx, supervise.Claim{Token: worker, Project: r.project, Tree: row.leftIn, Issue: custodyTestIssue,
					Role: claim.RoleImplementer, Generation: generation, State: supervise.StateQueued}); err != nil {
					t.Fatal(err)
				}
			}
			client := &custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			starts := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), log: quietLogger(), now: time.Now}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: "legion", outbox: starts}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
				Attempts: []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
					Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Agent: "implementer"}, Current: true}}}
			slot := dispatch.WorkflowTaskSlot{Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}

			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatal(err)
			}

			calls := r.rt.CallsOf("Spawn")
			if len(calls) != 1 || calls[0].Spec.Tree != row.placed {
				t.Fatalf("runtime launches = %+v, want one worker for the child's task in tree %s", calls, row.placed)
			}
			m, found := r.sup.Machine(worker)
			if !found {
				t.Fatalf("no machine for the worker %s", worker)
			}
			started := m.Claim()
			if started.Tree != row.placed || started.Generation != generation+1 {
				t.Errorf("the worker %s started in tree %s at generation %d, want its issue's tree %s at generation %d",
					worker, started.Tree, started.Generation, row.placed, generation+1)
			}
			if err := starts.stopElsewhere(ctx, record.Issue{Key: custodyTestIssue, Tree: row.placed}); err != nil {
				t.Errorf("the next start for %s: %v", custodyTestIssue, err)
			}
			if stops := r.rt.CallsOf("Stop"); len(stops) != 0 || m.Claim().State != started.State {
				t.Errorf("the next start for %s stopped the worker (%s, was %s): %+v", custodyTestIssue, m.Claim().State, started.State, stops)
			}
			var stored string
			if err := st.Pool().QueryRow(ctx, `select tree from claims where token = $1`, worker).Scan(&stored); err != nil || stored != row.placed {
				t.Errorf("the stored claim %s is in tree %q (%v), want %s", worker, stored, err, row.placed)
			}
		})
	}
}
