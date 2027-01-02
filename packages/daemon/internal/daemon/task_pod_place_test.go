package daemon

import (
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

type builtPodRuntime struct {
	*fake.Runtime
	slots    []claim.Agent
	building bool
}

func (r builtPodRuntime) IssuePodSlots(string) ([]claim.Agent, bool) { return r.slots, r.building }

func TestAnAgentThatTheRunningPodLacksStartsInAPlaceOfIt(t *testing.T) {
	t.Parallel()
	const newcomer, earlier, repo = "second-helper", "first-helper", "acme/widgets"
	for _, tc := range []struct {
		name     string
		slots    []claim.Agent
		building bool
		had      bool
		reported bool
		planned  bool
		want     claim.Agent
		replaces bool
	}{
		{name: "the pod has a slot of its name", slots: []claim.Agent{"architect", newcomer, "place-1"}, want: newcomer},
		{name: "the pod has no places", slots: []claim.Agent{"architect"}, want: newcomer},
		{name: "the issue has no pod, and no launch builds one", want: newcomer},
		{name: "a launch builds the issue's pod, whose slots are not known yet", building: true},
		{name: "a place that no agent had", slots: []claim.Agent{"architect", "place-1", "place-2"}, want: "place-1"},
		{name: "the next place while another agent works in the first", slots: []claim.Agent{"architect", "place-1", "place-2"}, had: true, want: "place-2"},
		{name: "no place is left while the other agent's task is open", slots: []claim.Agent{"architect", "place-1"}, had: true},
		{name: "the place of an agent whose tasks are over", slots: []claim.Agent{"architect", "place-1"}, had: true, reported: true, want: "place-1", replaces: true},
		{name: "the place of an agent that has a later task", slots: []claim.Agent{"architect", "place-1"}, had: true, reported: true, planned: true, want: "place-1", replaces: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			st := taskCustodyTestStore(t)
			r := newIssueRig(t)
			r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime = st, st, builtPodRuntime{r.rt, tc.slots, tc.building}
			r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
			r.sup.deps.Specs = custodyPlacementSpecs{}
			lost := make(chan string, 4)
			r.sup.deps.SessionLost = func(_ supervise.Claim, _ supervise.SessionLoss, detail string) { lost <- detail }
			if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
				t.Fatal(err)
			}
			snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}
			var first *supervise.Machine
			if tc.had {
				var attempt dispatch.WorkflowAttempt
				first, attempt = worksInPodPlace(t, r, st, dispatch.WorkflowTask{ID: "earlier", Role: "tester", Type: "testing", Agent: earlier, Repository: repo})
				if !tc.reported {
					attempt.Report = nil
				}
				snapshot.Attempts = append(snapshot.Attempts, attempt)
			}
			if tc.planned {
				snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{{ID: "later", Role: "tester", Agent: earlier}}}
				snapshot.Tasks = append(snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: "later", Key: "later", Role: "tester"})
			}
			take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
			if err != nil {
				t.Fatal(err)
			}
			if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
				t.Fatal(err)
			}
			definition := dispatch.WorkflowTask{ID: "build", Role: "implementer", Type: "implementation", Agent: newcomer, Repository: repo}
			slot := dispatch.WorkflowTaskSlot{ID: "build", Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
			snapshot.Tasks = append(snapshot.Tasks, slot)
			snapshot.Attempts = append(snapshot.Attempts, dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun,
				Definition: definition, Current: true})
			client := &custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}
			w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
			w.taskIssues = &taskIssueQueue{work: w, life: ctx}
			w.taskIssues.soon.Store(custodyTestIssue, true)
			before := len(r.rt.CallsOf("Spawn"))
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

			if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
				t.Fatalf("start the task of %s: %v", newcomer, err)
			}
			if first != nil {
				testwait.Returns(t, "the earlier agent's machine to settle", first.Wait)
			}
			launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
			if err != nil {
				t.Fatal(err)
			}
			spawns := r.rt.CallsOf("Spawn")[before:]
			if tc.want == "" {
				if found || len(spawns) != 0 {
					t.Fatalf("with no slot for its agent the daemon reserved %+v (found %t) and started %d processes, want neither", launch, found, len(spawns))
				}
				if !w.taskIssues.owesRetry() {
					t.Error("the daemon owes the issue no later read, so the agent would never start")
				}
				return
			}
			got, _ := launch.Claim.Slot()
			if !found || got != tc.want || len(spawns) != 1 || spawns[0].Spec.Claim != launch.Claim || spawns[0].Spec.ResumeSessionID != "" {
				t.Fatalf("the task runs in slot %q (found %t) with %d starts, want one start of a new session in slot %q", got, found, len(spawns), tc.want)
			}
			if tc.replaces {
				if detail := testwait.Receive(t, "the end of the earlier agent's session", lost); !strings.Contains(detail, earlier) {
					t.Errorf("the session in the place ended with the reason %q, want one that names %s", detail, earlier)
				}
			}
			taken, err := w.readTakenPodPlaces(ctx, snapshot)
			if err != nil {
				t.Fatal(err)
			}
			w.expectPlanAgents(snapshot, taken)
			planned, err := st.PlanAgents(ctx, r.project, custodyTestIssue)
			if err != nil || planned[tc.want] == "" || tc.want != newcomer && planned[newcomer] != "" {
				t.Errorf("the next pod gets the slots %v (%v), want %q as the only slot of %s", planned, err, tc.want, newcomer)
			}
		})
	}
}

func TestAReadyAgentInAnOpenRoundGetsATaskOnceAnotherAgentWaitsInABegunOne(t *testing.T) {
	t.Parallel()
	const agent, repo = "helper", "acme/widgets"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.Runtime = builtPodRuntime{Runtime: r.rt, slots: []claim.Agent{"architect", "implementer", "place-1"}}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = custodyPlacementSpecs{}
	ends := &taskEnds{}
	r.sup.deps.PodRoundYields = ends.waitsForOthers
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	m, earlier := worksInPodPlace(t, r, st, dispatch.WorkflowTask{ID: "earlier", Role: "tester", Type: "testing", Agent: agent, Repository: repo})
	held := m.Claim()
	conn := fake.NewConn()
	r.conns.Register(held.Token, conn)
	round := supervise.PodRound("pod-1")
	if err := m.Handle(ctx, supervise.PodUpdateOpen{Claim: held.Token, Round: round, Reasons: requestedPodUpdateReasons}); err != nil {
		t.Fatal(err)
	}
	if !m.Claim().InOpenPodRound() {
		t.Fatalf("the claim is in the round %q, want the open round %q", m.Claim().UpdateRound, round)
	}
	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "build", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	slot := dispatch.WorkflowTaskSlot{ID: "build", Key: "build", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Tasks: []dispatch.WorkflowTaskSlot{slot},
		Attempts: []dispatch.WorkflowAttempt{earlier, {ID: custodyTestAttempt, TaskKey: "build", TeamRun: take.TeamRun, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "tester", Type: "testing", Agent: agent, Repository: repo}}}}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: &custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}},
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, log: quietLogger(), taskEnds: ends}
	sent := len(conn.Prompts())
	start := func() store.SavedTaskLaunch {
		t.Helper()
		if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
			t.Fatal(err)
		}
		testwait.Returns(t, "the delivery to settle", m.Wait)
		launch, _, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "build", custodyTestAttempt)
		if err != nil {
			t.Fatal(err)
		}
		return launch
	}

	if launch := start(); launch.Session != "" || len(conn.Prompts()) != sent {
		t.Fatalf("with nobody waiting, the round's pod got the new task: session %q, %d prompts", launch.Session, len(conn.Prompts())-sent)
	}
	other, err := claim.AgentToken(r.project, custodyTestIssue, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	ends.mu.Lock()
	ends.issues = map[string][]taskEnd{custodyTestIssue: {{claim: other, waiting: true}}}
	ends.mu.Unlock()
	if launch := start(); launch.Session != held.Session || launch.Claim != held.Token || len(conn.Prompts()) != sent+1 {
		t.Errorf("while another agent waits, the new task has session %q in %s with %d prompts, want it given to the agent in its place, session %q in %s",
			launch.Session, launch.Claim, len(conn.Prompts())-sent, held.Session, held.Token)
	}
}

func worksInPodPlace(t *testing.T, r *issueRig, st *store.Store, task dispatch.WorkflowTask) (*supervise.Machine, dispatch.WorkflowAttempt) {
	t.Helper()
	token, err := claim.AgentToken(r.project, custodyTestIssue, "place-1")
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, t.Context(), supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleTester, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	r.conns.Register(token, fake.NewConn())
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: task.Repository}
	if err := m.Handle(withTaskLaunch(t.Context(), taskLaunchSpec{Definition: task, Placement: place}), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(token, m)
	return m, recordReadyTaskLaunch(t, st, m.Claim(), task, &place)
}

func TestADeclaredWaitForAnotherLetsTheRoundsPodBeginTasks(t *testing.T) {
	t.Parallel()
	token, err := claim.AgentToken("legion", podUpdateIssue, "implementer")
	if err != nil {
		t.Fatal(err)
	}
	launch := store.SavedTaskLaunch{TaskLaunch: claim.TaskLaunch{Issue: podUpdateIssue, Task: "build", Attempt: custodyTestAttempt, Launch: 1},
		Claim: token, Session: "ses_agent", ProcessGeneration: 3}
	own, other := true, false
	taken := &report.Receipt{ID: "report-1", Issue: podUpdateIssue, Run: custodyTestAttempt, Launch: 1, Session: "ses_agent", Status: report.Accepted}
	for _, tc := range []struct {
		name   string
		issue  string
		taken  *report.Receipt
		change func(*report.TaskWait)
		yields bool
	}{
		{name: "a wait for another task", issue: podUpdateIssue, change: func(w *report.TaskWait) { w.OwnJob = &other }, yields: true},
		{name: "a wait that does not say for what", issue: podUpdateIssue, change: func(w *report.TaskWait) { w.OwnJob = nil }, yields: true},
		{name: "a wait for a job of its own", issue: podUpdateIssue, change: func(w *report.TaskWait) { w.OwnJob = &own }},
		{name: "a wait that is over", issue: podUpdateIssue, change: func(w *report.TaskWait) { w.OwnJob, w.Current = &other, false }},
		{name: "a wait in another issue's pod", issue: "LEGION-7", change: func(w *report.TaskWait) { w.OwnJob = &other }},
		{name: "a task whose report Dispatch took", issue: podUpdateIssue, taken: taken, change: func(w *report.TaskWait) { w.OwnJob, w.Current = &other, true }},
	} {
		snapshot := showsOwnJobWait(launch, tc.taken)
		tc.change(snapshot.People.Waits[0].TaskWait)
		ends := &taskEnds{}
		ends.read(snapshot, []store.SavedTaskLaunch{launch})
		if yields := ends.waitsForOthers(tc.issue); yields != tc.yields {
			t.Errorf("%s: the round lets the pod begin tasks: %t, want %t", tc.name, yields, tc.yields)
		}
	}
}
