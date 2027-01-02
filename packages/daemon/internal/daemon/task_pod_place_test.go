package daemon

import (
	"cmp"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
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
			p := newPodStartIssue(t, tc.slots, tc.building)
			var first *supervise.Machine
			if tc.had {
				var attempt dispatch.WorkflowAttempt
				first, attempt = p.works(t, "place-1", dispatch.WorkflowTask{ID: "earlier", Role: "tester", Type: "testing", Agent: earlier, Repository: repo})
				if !tc.reported {
					attempt.Report = nil
				}
				p.snapshot.Attempts = append(p.snapshot.Attempts, attempt)
			}
			if tc.planned {
				p.plans(dispatch.WorkflowTask{ID: "later", Role: "tester", Agent: earlier}, false)
			}
			launch, found, spawns := p.start(t, dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{
				ID: "build", Role: "implementer", Type: "implementation", Agent: newcomer, Repository: repo}})
			if first != nil {
				testwait.Returns(t, "the earlier agent's machine to settle", first.Wait)
			}
			if tc.want == "" {
				if found || len(spawns) != 0 {
					t.Fatalf("with no slot for its agent the daemon reserved %+v (found %t) and started %d processes, want neither", launch, found, len(spawns))
				}
				if !p.w.taskIssues.owesRetry() {
					t.Error("the daemon owes the issue no later read, so the agent would never start")
				}
				return
			}
			got, _ := launch.Claim.Slot()
			if !found || got != tc.want || len(spawns) != 1 || spawns[0].Spec.Claim != launch.Claim || spawns[0].Spec.ResumeSessionID != "" {
				t.Fatalf("the task runs in slot %q (found %t) with %d starts, want one start of a new session in slot %q", got, found, len(spawns), tc.want)
			}
			if tc.replaces {
				if detail := testwait.Receive(t, "the end of the earlier agent's session", p.lost); !strings.Contains(detail, earlier) {
					t.Errorf("the session in the place ended with the reason %q, want one that names %s", detail, earlier)
				}
			}
			planned, err := p.nextPodSlots(t)
			if err != nil || planned[tc.want] == "" || tc.want != newcomer && planned[newcomer] != "" {
				t.Errorf("the next pod gets the slots %v (%v), want %q as the only slot of %s", planned, err, tc.want, newcomer)
			}
		})
	}
}

func TestAnAgentWithoutANameStartsUnderTheNameOfItsRole(t *testing.T) {
	t.Parallel()
	const repo = "acme/widgets"
	token := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	works := func(_ *podStartIssue, earlier, _ *dispatch.WorkflowAttempt) { earlier.Report = nil }
	returned := func(_ *podStartIssue, earlier, next *dispatch.WorkflowAttempt) {
		earlier.Current = false
		next.Previous = earlier.ID
	}
	for _, tc := range []struct {
		name     string
		role     string
		agent    string
		in       claim.Agent
		earlier  dispatch.WorkflowTask
		change   func(p *podStartIssue, earlier, next *dispatch.WorkflowAttempt)
		want     claim.Agent
		replaces bool
	}{
		{name: "the first agent of its role", want: "implementer"},
		{name: "after another of its role reported", in: "implementer", want: "implementer", replaces: true},
		{name: "while another of its role works", in: "implementer", change: works, want: "place-1"},
		{name: "while a check of the other's work can start", in: "implementer", want: "place-1",
			change: func(p *podStartIssue, _, _ *dispatch.WorkflowAttempt) {
				p.plans(dispatch.WorkflowTask{ID: "check", Role: "tester", Attests: []string{"earlier"}}, true)
			}},
		{name: "before a check of the other's work that waits for more", in: "implementer", want: "implementer", replaces: true,
			change: func(p *podStartIssue, _, _ *dispatch.WorkflowAttempt) {
				p.plans(dispatch.WorkflowTask{ID: "check", Role: "tester", Attests: []string{"earlier", "build"}}, false)
			}},
		{name: "while the other has a later task", in: "implementer", earlier: dispatch.WorkflowTask{Agent: "helper"}, want: "place-1",
			change: func(p *podStartIssue, _, _ *dispatch.WorkflowAttempt) {
				p.plans(dispatch.WorkflowTask{ID: "later", Role: "implementer", Agent: "helper"}, false)
			}},
		{name: "while the plan names an agent as the role", want: "place-1",
			change: func(p *podStartIssue, _, _ *dispatch.WorkflowAttempt) {
				p.plans(dispatch.WorkflowTask{ID: "later", Role: "implementer", Agent: "implementer"}, false)
			}},
		{name: "a check of work that its named agent wrote", role: "tester", agent: "builder", in: "builder",
			earlier: dispatch.WorkflowTask{Agent: "builder"}, want: "tester",
			change: func(_ *podStartIssue, earlier, next *dispatch.WorkflowAttempt) {
				next.Inputs = []dispatch.WorkflowInput{{Attempt: earlier.ID, Attests: true}}
			}},
		{name: "an agent named as the role after one without a name reported", agent: "implementer", in: "implementer", want: "implementer", replaces: true},
		{name: "an agent named as the role while one without a name works", agent: "implementer", in: "implementer", change: works},
		{name: "a returned task whose agent has a place", in: "place-1", earlier: dispatch.WorkflowTask{ID: "build"}, change: returned, want: "place-1"},
		{name: "a returned task that an import brought under the role's claim", in: "implementer", earlier: dispatch.WorkflowTask{ID: "build"}, want: "implementer",
			change: func(p *podStartIssue, earlier, next *dispatch.WorkflowAttempt) {
				returned(p, earlier, next)
				earlier.Launches[0].Agent = string(token)
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPodStartIssue(t, []claim.Agent{"architect", "planner", "implementer", "tester", "reviewer", "merger", "builder", "place-1"}, false)
			role := cmp.Or(tc.role, "implementer")
			next := dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{ID: "build", Role: role, Agent: tc.agent, Repository: repo}}
			var first *supervise.Machine
			var earlier dispatch.WorkflowAttempt
			if tc.in != "" {
				first, earlier = p.works(t, tc.in, dispatch.WorkflowTask{ID: cmp.Or(tc.earlier.ID, "earlier"), Role: "implementer", Agent: tc.earlier.Agent, Repository: repo})
			}
			if tc.change != nil {
				tc.change(p, &earlier, &next)
			}
			if tc.in != "" {
				p.snapshot.Attempts = append(p.snapshot.Attempts, earlier)
			}
			launch, found, spawns := p.start(t, next)
			if first != nil {
				testwait.Returns(t, "the earlier agent's machine to settle", first.Wait)
			}
			if tc.want == "" {
				if found || len(spawns) != 0 || !p.w.taskIssues.owesRetry() {
					t.Fatalf("the daemon reserved %+v (found %t) and started %d processes, want neither and a later read", launch, found, len(spawns))
				}
				return
			}
			want, err := claim.AgentToken(p.r.project, custodyTestIssue, tc.want)
			if err != nil {
				t.Fatal(err)
			}
			if !found || launch.Claim != want {
				t.Fatalf("the task runs under %q (found %t), want %q", launch.Claim, found, want)
			}
			if tc.replaces {
				testwait.Receive(t, "the end of the earlier agent's session", p.lost)
				if len(spawns) != 1 || spawns[0].Spec.Claim != want || spawns[0].Spec.ResumeSessionID != "" {
					t.Errorf("the next agent had %d starts under the name, want one start of a new session", len(spawns))
				}
			} else if len(p.lost) != 0 {
				t.Errorf("the earlier agent's session ended: %s", <-p.lost)
			}
			if planned, err := p.nextPodSlots(t); err != nil || planned[tc.want] == "" {
				t.Errorf("the next pod gets the slots %v (%v), want %q among them", planned, err, tc.want)
			}
		})
	}
}

func TestAnAgentWithoutANameLeavesItsRolesClaimToTheAgentThatHasIt(t *testing.T) {
	t.Parallel()
	p := newPodStartIssue(t, []claim.Agent{"architect", "implementer", "place-1"}, false)
	p.worksWithoutLaunch(t, "implementer", dispatch.WorkflowTask{ID: "elsewhere", Role: "implementer", Repository: "acme/widgets"})
	launch, found, _ := p.start(t, dispatch.WorkflowAttempt{Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Repository: "acme/widgets"}})
	if slot, _ := launch.Claim.Slot(); !found || slot != "place-1" || len(p.lost) != 0 {
		t.Errorf("beside an agent that the issue has no launch of, the task runs in slot %q (found %t, %d sessions ended), want place-1 and no end", slot, found, len(p.lost))
	}
}

type podStartIssue struct {
	r        *issueRig
	st       *store.Store
	w        *workflowRuntime
	snapshot dispatch.WorkflowSnapshot
	lost     chan string
}

func newPodStartIssue(t *testing.T, slots []claim.Agent, building bool) *podStartIssue {
	t.Helper()
	ctx, st, r := t.Context(), taskCustodyTestStore(t), newIssueRig(t)
	p := &podStartIssue{r: r, st: st, lost: make(chan string, 4),
		snapshot: dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true}}
	r.sup.store, r.sup.deps.Store, r.sup.deps.Runtime = st, st, builtPodRuntime{r.rt, slots, building}
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = custodyPlacementSpecs{}
	r.sup.deps.SessionLost = func(_ supervise.Claim, _ supervise.SessionLoss, detail string) { p.lost <- detail }
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	p.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}, log: quietLogger()}
	p.w.taskIssues = &taskIssueQueue{work: p.w, life: ctx}
	p.w.taskIssues.soon.Store(custodyTestIssue, true)
	return p
}

func (p *podStartIssue) plans(task dispatch.WorkflowTask, ready bool) {
	p.snapshot.Plan = &dispatch.WorkflowPlan{Tasks: []dispatch.WorkflowTask{task}}
	p.snapshot.Tasks = append(p.snapshot.Tasks, dispatch.WorkflowTaskSlot{ID: task.ID, Key: task.ID, Role: task.Role, Ready: ready})
}

func (p *podStartIssue) works(t *testing.T, slot claim.Agent, task dispatch.WorkflowTask) (*supervise.Machine, dispatch.WorkflowAttempt) {
	t.Helper()
	return worksInPodPlace(t, p.r, p.st, slot, task)
}

func (p *podStartIssue) worksWithoutLaunch(t *testing.T, slot claim.Agent, task dispatch.WorkflowTask) {
	t.Helper()
	readyInSlot(t, p.r, slot, task)
}

func (p *podStartIssue) start(t *testing.T, attempt dispatch.WorkflowAttempt) (store.SavedTaskLaunch, bool, []fake.Call) {
	t.Helper()
	ctx, task := t.Context(), attempt.Definition.ID
	take, err := p.st.ReserveTaskTake(ctx, custodyTestIssue, task, 6)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	attempt.ID, attempt.TaskKey, attempt.TeamRun, attempt.Current = custodyTestAttempt, task, take.TeamRun, true
	slot := dispatch.WorkflowTaskSlot{ID: task, Key: task, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 7}
	p.snapshot.Tasks = append(p.snapshot.Tasks, slot)
	p.snapshot.Attempts = append(p.snapshot.Attempts, attempt)
	p.w.dispatch = &custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 7}}
	before := len(p.r.rt.CallsOf("Spawn"))
	p.r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := p.w.launchSelectedTask(ctx, p.snapshot, slot); err != nil {
		t.Fatalf("start the task %s of agent %q: %v", task, attempt.Definition.Agent, err)
	}
	launch, found, err := p.st.LatestTaskLaunch(ctx, custodyTestIssue, task, custodyTestAttempt)
	if err != nil {
		t.Fatal(err)
	}
	return launch, found, p.r.rt.CallsOf("Spawn")[before:]
}

func (p *podStartIssue) nextPodSlots(t *testing.T) (map[claim.Agent]claim.Role, error) {
	t.Helper()
	taken, err := p.w.readTakenPodPlaces(t.Context(), p.snapshot)
	if err != nil {
		return nil, err
	}
	p.w.expectPlanAgents(p.snapshot, taken)
	return p.st.PlanAgents(t.Context(), p.r.project, custodyTestIssue)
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
	m, earlier := worksInPodPlace(t, r, st, "place-1", dispatch.WorkflowTask{ID: "earlier", Role: "tester", Type: "testing", Agent: agent, Repository: repo})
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

func worksInPodPlace(t *testing.T, r *issueRig, st *store.Store, slot claim.Agent, task dispatch.WorkflowTask) (*supervise.Machine, dispatch.WorkflowAttempt) {
	t.Helper()
	m, place := readyInSlot(t, r, slot, task)
	return m, recordReadyTaskLaunch(t, st, m.Claim(), task, &place)
}

func readyInSlot(t *testing.T, r *issueRig, slot claim.Agent, task dispatch.WorkflowTask) (*supervise.Machine, report.Placement) {
	t.Helper()
	token, err := claim.AgentToken(r.project, custodyTestIssue, slot)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, t.Context(), supervise.Claim{Token: token, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.Role(task.Role), State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	r.conns.Register(token, fake.NewConn())
	place := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: task.Repository}
	if err := m.Handle(withTaskLaunch(t.Context(), taskLaunchSpec{Definition: task, Placement: place}), supervise.RequestSpawn{Claim: token}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(token, m)
	return m, place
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
