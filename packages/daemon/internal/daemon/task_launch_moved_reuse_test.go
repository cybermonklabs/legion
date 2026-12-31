package daemon

import (
	"context"
	"fmt"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

func TestAChildsTaskWorkerComesBackInTheTreeItsIssueMovedTo(t *testing.T) {
	t.Parallel()
	t.Run("old stop reaches a replacement in the tree the child returned to", func(t *testing.T) {
		const model, otherModel = "test-provider/model", "test-provider/other"
		const repo, agent, task, moved = "acme/widgets", "same-worker", "next", "LEGION-210"
		const stopReason = "the child moved"
		st := taskCustodyTestStore(t)
		r := newIssueRig(t)
		ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
		defer cancel()
		r.sup.store, r.sup.deps.Store = st, st
		r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
		r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{model, otherModel}}}
		life, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
		if err != nil {
			t.Fatal(err)
		}
		worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
		if err != nil {
			t.Fatal(err)
		}
		atFence, releaseStop := make(chan struct{}), make(chan struct{})
		r.sup.deps.BeforeStartCut = func(ctx context.Context, request supervise.RequestEnd) {
			if request.Claim != worker || request.Reason != stopReason {
				return
			}
			close(atFence)
			select {
			case <-releaseStop:
			case <-ctx.Done():
			}
		}
		m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
			Tree: custodyTestIssue, TreeEpoch: life.Epoch, Role: claim.RoleImplementer, State: supervise.StateQueued})
		if err != nil {
			t.Fatal(err)
		}
		r.conns.Register(worker, fake.NewConn())
		place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
		prior := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Model: model, Repository: repo}
		if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: prior, Placement: place}), supervise.RequestSpawn{Claim: worker}); err != nil {
			t.Fatal(err)
		}
		r.sayReady(worker, m)
		old := m.Claim()
		if old.Generation != 1 || old.State != supervise.StateReady || old.Locator == nil || old.RunsNothing() {
			t.Fatalf("old worker must have a live generation 1, got generation %d, state %s, locator %v", old.Generation, old.State, old.Locator)
		}
		if err := m.Handle(ctx, supervise.StreamAnswered{Claim: worker, Generation: old.Generation, Model: model}); err != nil {
			t.Fatal(err)
		}
		previous := recordReadyTaskLaunch(t, st, m.Claim(), prior, &place)
		if _, err := st.Pool().Exec(ctx, `insert into issues (key, project, tree, title, phase, generation, status, rank, last_dispatch_seq)
			values ($1, 'LEGION', $1, 'Root', 'implementing', 1, 'in_progress', 'AZ', 1)`, moved); err != nil {
			t.Fatal(err)
		}
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
			t.Fatal(err)
		}
		next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: task, TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: task, Role: "implementer", Type: "implementation", Agent: agent, Model: otherModel, Repository: repo}}
		snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous}}
		slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
		client := &holdReuseConfirmation{team: take.TeamRun, placement: place, entered: make(chan report.Binding, 1), proceed: make(chan struct{})}
		ob := &outbox{supervisor: r.sup, pool: st.Pool(), records: record.NewStore(), trees: st, project: r.project, log: quietLogger(), now: time.Now}
		w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: ob}

		launchDone := make(chan error, 1)
		go func() { launchDone <- w.launchSelectedTask(ctx, snapshot, slot) }()
		select {
		case binding := <-client.entered:
			if binding.Session != "" {
				t.Fatalf("the next model must confirm without the old session, got %q", binding.Session)
			}
		case err := <-launchDone:
			t.Fatalf("launch returned before confirmation: %v", err)
		case <-ctx.Done():
			t.Fatal("launch did not reach confirmation")
		}
		if _, err := st.Pool().Exec(ctx, `update issues set tree = $2, parent = $2 where key = $1`, custodyTestIssue, moved); err != nil {
			t.Fatal(err)
		}
		stop := mustOutboxRow(t, custodyTestIssue, record.SuperviseRequest{Op: "end_session", Tree: custodyTestIssue,
			Role: claim.RoleImplementer, Claim: worker, Generation: 1, Reason: stopReason}, time.Now())
		stopDone := make(chan error, 1)
		go func() { stopDone <- ob.execute(ctx, stop) }()
		select {
		case <-atFence:
			if held := m.Claim(); held.Generation != 1 || held.RunsNothing() || len(r.rt.CallsOf("Stop")) != 0 {
				t.Fatalf("stop must reach its fence before generation 1 ends, got generation %d, state %s, stops %d",
					held.Generation, held.State, len(r.rt.CallsOf("Stop")))
			}
		case err := <-stopDone:
			t.Fatalf("old stop returned before its fence: %v", err)
		case <-ctx.Done():
			t.Fatal("old stop did not reach its fence")
		}
		if _, err := st.Pool().Exec(ctx, `update issues set tree = key, parent = null, generation = generation + 2 where key = $1`, custodyTestIssue); err != nil {
			t.Fatal(err)
		}
		r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
		close(client.proceed)
		select {
		case err := <-launchDone:
			if err != nil {
				t.Fatalf("confirm and start the replacement: %v", err)
			}
		case <-ctx.Done():
			t.Fatal("replacement launch did not return")
		}
		spawns, stops := r.rt.CallsOf("Spawn"), r.rt.CallsOf("Stop")
		replacement := m.Claim()
		if len(spawns) != 2 || spawns[1].Spec.Tree != custodyTestIssue || spawns[1].Spec.Model != otherModel ||
			len(stops) != 1 || stops[0].Locator.Incarnation != old.Locator.Incarnation ||
			replacement.Generation != 2 || replacement.State != supervise.StateLaunching || replacement.Locator == nil {
			t.Fatalf("replacement never reached a live generation 2 in %s: starts %d, stops %d, generation %d, state %s, locator %v",
				custodyTestIssue, len(spawns), len(stops), replacement.Generation, replacement.State, replacement.Locator)
		}

		close(releaseStop)
		select {
		case err := <-stopDone:
			after := m.Claim()
			extraStops := len(r.rt.CallsOf("Stop")) - len(stops)
			result := fmt.Sprintf("stale move stop after generation 2 started: err %v, %d extra stops, generation %d, state %s",
				err, extraStops, after.Generation, after.State)
			if err != nil || extraStops != 0 || after.Generation != 2 || after.State != supervise.StateLaunching {
				t.Fatal(result)
			}
			t.Log(result)
		case <-ctx.Done():
			t.Fatal("old stop did not return")
		}
	})
}
