package daemon

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/prompts"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A task process ends with its pod when the daemon replaces the pod or something outside ends it. The task
// roster, not the claim's machine, starts a task process again, so the claim must stop reading as running:
// a claim left running in a pod that is gone holds every later pod update of its issue.
func TestATaskClaimWhosePodEndedRunsNothingAndOnlyAnUnreportedTaskStartsAgain(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		name string
		obs  runtime.Observation
	}{
		{"the daemon replaced the pod", runtime.Observation{Kind: runtime.Gone, Displaced: true}},
		{"the launcher froze", runtime.Observation{Kind: runtime.Gone, Cause: runtime.DeathCause{Kind: runtime.DeathPodFroze}}},
		{"something outside ended the pod", runtime.Observation{Kind: runtime.Gone, EndReading: runtime.PodEndNotOurs}},
	} {
		for _, reported := range []bool{true, false} {
			name := end.name + "/unreported"
			if reported {
				name = end.name + "/reported"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				podEndedTask(t, end.obs, reported)
			})
		}
	}
}

func podEndedTask(t *testing.T, ended runtime.Observation, reported bool) {
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	composer, err := prompts.New(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	clock := &heldClock{}
	r.rt.Now = clock.Now
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Clock, r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = clock, st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = &secondDeathSpecs{Specs: specs{project: r.project, stateDir: t.TempDir(), prompts: composer}}

	workspace := "worktree"
	placement := report.Placement{Workspace: workspace, PlaceKey: custodyTestIssue + "/" + secondDeathTask,
		Repository: secondDeathRepo, PullRequest: secondDeathPull, Revision: secondDeathHead}
	client := &secondDeathDispatch{store: st, placement: placement, confirmed: make(map[uint64]report.Binding)}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project,
		outbox: &outbox{supervisor: r.sup}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		PullRequests: []dispatch.WorkflowPull{{Repository: secondDeathRepo, Number: secondDeathPull, Head: secondDeathHead}}}
	slot := dispatch.WorkflowTaskSlot{Key: secondDeathTask, Ready: true, ReadinessRevision: 5}
	reconcile := func(stage string) {
		t.Helper()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatalf("%s: %v", stage, err)
		}
	}
	latest := func() store.SavedTaskLaunch {
		t.Helper()
		l, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, secondDeathTask, custodyTestAttempt)
		if err != nil || !found {
			t.Fatalf("read the task's latest launch: found=%t err=%v", found, err)
		}
		return l
	}
	starts := func() int {
		return len(r.rt.CallsOf("Spawn")) + len(r.rt.CallsOf("Resume"))
	}

	reconcile("take the selected task")
	team, err := st.TaskTeamRun(ctx, custodyTestIssue)
	if err != nil || team == "" {
		t.Fatalf("selected task team = %q, err = %v", team, err)
	}
	snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: custodyTestAttempt, TaskKey: secondDeathTask, TeamRun: team, Current: true,
		Definition: dispatch.WorkflowTask{ID: secondDeathTask, Role: "implementer", Workspace: &workspace,
			Repository: secondDeathRepo, PullRequest: secondDeathPull}}}
	slot = dispatch.WorkflowTaskSlot{Key: secondDeathTask, TeamRun: team, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	reconcile("start the task's process")
	first := latest()
	if first.ProcessGeneration == 0 || first.ProcessLocator == nil || starts() != 1 {
		t.Fatalf("first launch=%+v starts=%d, want one bound process", first, starts())
	}
	m, unpin, found, err := r.sup.MachineOf(ctx, first.Claim)
	if err != nil || !found {
		t.Fatalf("load the task's machine: found=%t err=%v", found, err)
	}
	defer unpin()
	persisted := func() supervise.Claim {
		t.Helper()
		c, found, err := st.ReadClaim(ctx, first.Claim)
		if err != nil || !found {
			t.Fatalf("read the durable claim: found=%t err=%v", found, err)
		}
		return c
	}
	handle := func(event supervise.Event) {
		t.Helper()
		if err := m.Handle(ctx, event); err != nil {
			t.Fatalf("handle %T: %v", event, err)
		}
	}
	r.conns.Register(first.Claim, fake.NewConn())
	r.sayReady(first.Claim, m)
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Placement: &placement}}
	reconcile("bind and deliver the task")
	m.Wait()
	task := persisted().Pending
	if task == nil || task.TaskLaunch == nil || *task.TaskLaunch != first.TaskLaunch {
		t.Fatalf("pending=%+v, want the bound task", task)
	}
	handle(supervise.StreamTurnStart{Claim: first.Claim, DeliveryID: task.ID})
	session := persisted()
	if reported {
		handle(supervise.StreamTurnEnd{Claim: first.Claim, Generation: first.ProcessGeneration})
	}

	clock.advance(time.Second)
	r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	ended.Locator, ended.At = *first.ProcessLocator, clock.Now()
	handle(supervise.RuntimeObservation{Observation: ended})
	m.Wait()
	c := persisted()
	if !c.RunsNothing() || c.ProcessEndedAt().IsZero() || c.Budgets != (supervise.Budgets{}) || starts() != 1 {
		t.Fatalf("after the pod ended: state=%s end=%+v budgets=%+v starts=%d, want a claim that runs nothing, with its process end kept, nothing charged and nothing started by its machine",
			c.State, c.ProcessEnded, c.Budgets, starts())
	}
	if reported {
		return
	}

	reconcile("start the unreported task again")
	reconcile("a second pass starts nothing more")
	second := latest()
	if second.Claim != first.Claim || second.ProcessGeneration != first.ProcessGeneration+1 || second.ProcessLocator == nil || starts() != 2 {
		t.Fatalf("after the pod ended mid-task: launch=%+v starts=%d, want one new process of the same claim", second, starts())
	}
	resume := r.rt.CallsOf("Resume")
	if len(resume) != 1 || session.SessionFile == "" || resume[0].Spec.ResumeSessionFile != session.SessionFile ||
		resume[0].Spec.ResumeSessionID != session.Session || resume[0].Spec.Generation != second.ProcessGeneration {
		t.Fatalf("restart calls %+v, want one resume of session %q and file %q at generation %d",
			resume, session.Session, session.SessionFile, second.ProcessGeneration)
	}
	r.conns.Register(second.Claim, fake.NewConn())
	r.sayReady(second.Claim, m)
	m.Wait()
	if notice := persisted().Pending; notice == nil || !notice.Relaunch() || notice.TaskLaunch != nil {
		t.Fatalf("restarted process pending=%+v, want the recovery notice that hands the unreported task back", notice)
	}
}
