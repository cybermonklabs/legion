package daemon

import (
	"context"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	stepplan "github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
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

const placeRepository = "acme/widgets"

func placeImplementer(id, agent string) dispatch.WorkflowTask {
	return dispatch.WorkflowTask{ID: id, Role: "implementer", Type: "implementation", Agent: agent, Repository: placeRepository}
}

func placeChecker(id, agent string) dispatch.WorkflowTask {
	task := ofPlan("checker", stepplan.TypeReview)
	task.ID, task.BlockID, task.Agent, task.Repository = id, id, agent, placeRepository
	return task
}

// placeSwap is a pod whose only place holds an idle agent that reported its task, and the ready task of
// another agent that takes that place.
type placeSwap struct {
	r        *issueRig
	st       *store.Store
	w        *workflowRuntime
	client   *placeTextClient
	first    *supervise.Machine
	old      store.SavedTaskLaunch
	snapshot dispatch.WorkflowSnapshot
	slot     dispatch.WorkflowTaskSlot
	lost     chan string
}

// newPlaceSwap has the agent of left report its task in the pod's only place, and readies next, which
// attests the reports of inputs.
func newPlaceSwap(t *testing.T, left, next dispatch.WorkflowTask, inputs ...dispatch.WorkflowAttempt) placeSwap {
	t.Helper()
	ctx := t.Context()
	lost := make(chan string, 4)
	p := placeSwap{st: taskCustodyTestStore(t), r: newIssueRig(t), lost: lost}
	byCommand := []claim.Role{claim.RoleImplementer, claim.RoleReviewer}
	p.r.sup.store, p.r.sup.deps.Store = p.st, p.st
	p.r.sup.deps.Runtime = builtPodRuntime{Runtime: p.r.rt, slots: []claim.Agent{"architect", "place-1"}}
	p.r.sup.deps.TaskClaim, p.r.sup.deps.TaskProcessHeld = p.st.HasTaskClaim, p.st.TaskProcessHeld
	p.r.sup.deps.Specs = planRoleSpecs(t, p.r.project, claim.RolesByCommand, byCommand)
	p.r.sup.deps.SessionLost = func(_ supervise.Claim, _ supervise.SessionLoss, detail string) { lost <- detail }
	if _, err := p.st.OpenTreeLifecycle(ctx, p.r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	var earlier dispatch.WorkflowAttempt
	p.first, earlier = worksInPodPlace(t, p.r, p.st, left)
	old, found, err := p.st.LatestTaskLaunch(ctx, custodyTestIssue, earlier.TaskKey, earlier.ID)
	if err != nil || !found || old.Session == "" {
		t.Fatalf("the earlier agent's launch = %+v, found %t, %v, want one that holds its session", old, found, err)
	}
	p.old = old
	take, err := p.st.ReserveTaskTake(ctx, custodyTestIssue, next.ID, 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	p.slot = dispatch.WorkflowTaskSlot{ID: next.ID, Key: next.ID, TeamRun: take.TeamRun, Attempt: custodyTestAttempt, LaunchReady: true, ReadinessRevision: 6}
	attempt := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: next.ID, TeamRun: take.TeamRun, Definition: next, Current: true}
	for _, input := range inputs {
		attempt.Inputs = append(attempt.Inputs, dispatch.WorkflowInput{Attempt: input.ID, Attests: true})
	}
	p.snapshot = dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Tasks: []dispatch.WorkflowTaskSlot{p.slot},
		Attempts: append([]dispatch.WorkflowAttempt{earlier, attempt}, inputs...)}
	p.client = &placeTextClient{custodyPlacementClient: custodyPlacementClient{taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}}}
	p.w = &workflowRuntime{pool: p.st.Pool(), bootStore: p.st, records: record.NewStore(), dispatch: p.client, dispatchProject: "LEGION",
		projectID: p.r.project, outbox: &outbox{supervisor: p.r.sup}, log: quietLogger(),
		agentProgramOf: agentPrograms(func(role claim.Role) bool { return slices.Contains(byCommand, role) }, onClaudeCode)}
	p.w.taskIssues = &taskIssueQueue{work: p.w, life: ctx}
	p.w.taskIssues.soon.Store(custodyTestIssue, true)
	return p
}

func TestAnAgentThatTakesThePlaceOfAnotherRunsAsItsOwnRole(t *testing.T) {
	t.Parallel()
	implements := []string{"Push first."}
	reviews := []string{"post a review on GitHub", `"verdict"`}
	for _, tc := range []struct {
		name       string
		left, next dispatch.WorkflowTask
		servesAs   claim.Role
		served     claim.Role
		asks       []string
		never      string
	}{
		{name: "an implementer takes the place of a reviewer of the plan", left: placeChecker("earlier", "first-checker"), next: placeImplementer("build", "builder"),
			served: claim.RoleImplementer, asks: implements, never: `"verdict"`},
		{name: "a reviewer of the plan takes the place of an implementer", left: placeImplementer("earlier", "first-builder"), next: placeChecker("build", "second-checker"),
			servesAs: claim.RoleReviewer, served: claim.RoleReviewer, asks: reviews, never: "Push first."},
		{name: "a new reviewer of the plan takes the place of another", left: placeChecker("earlier", "first-checker"), next: placeChecker("build", "second-checker"),
			servesAs: claim.RoleReviewer, served: claim.RoleReviewer, asks: reviews, never: "Push first."},
		{name: "a new implementer takes the place of another", left: placeImplementer("earlier", "first-builder"), next: placeImplementer("build", "second-builder"),
			served: claim.RoleImplementer, asks: implements, never: `"verdict"`},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			p := newPlaceSwap(t, tc.left, tc.next)
			r, st, client, old := p.r, p.st, p.client, p.old
			spawned, resumed := len(r.rt.CallsOf("Spawn")), len(r.rt.CallsOf("Resume"))
			r.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})

			if err := p.w.launchSelectedTask(ctx, p.snapshot, p.slot); err != nil {
				t.Fatalf("start the task of %s in the place of %s: %v", tc.next.Agent, tc.left.Agent, err)
			}
			testwait.Returns(t, "the place's machine to settle", p.first.Wait)
			if detail := testwait.Receive(t, "the end of the earlier agent's session", p.lost); detail == "" {
				t.Error("the earlier agent's session ended without a reason")
			}
			launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, tc.next.ID, custodyTestAttempt)
			if err != nil || !found {
				t.Fatalf("the new task's launch: found %t, %v", found, err)
			}
			spawns := r.rt.CallsOf("Spawn")[spawned:]
			if place, _ := launch.Claim.Slot(); place != "place-1" || len(spawns) != 1 || len(r.rt.CallsOf("Resume")) != resumed ||
				spawns[0].Spec.Claim != launch.Claim || spawns[0].Spec.ResumeSessionID != "" {
				t.Fatalf("the task runs in %q with %d new processes and %d resumes, want one new session in place-1",
					place, len(spawns), len(r.rt.CallsOf("Resume"))-resumed)
			}
			if spec := spawns[0].Spec; spec.Role != claim.Role(tc.next.Role) || spec.ServesAs != tc.servesAs || spec.AgentProgram != shimwire.AgentProgramClaudeCode {
				t.Errorf("the new process runs as %q, serving as %q, with the program %q, want %q serving as %q by command",
					spec.Role, spec.ServesAs, spec.AgentProgram, tc.next.Role, tc.servesAs)
			}
			sent, texts := client.record()
			if len(texts) != 1 {
				t.Fatalf("the start saved %d texts of its task, want one: %q", len(texts), texts)
			}
			if head := "Work on task " + tc.next.ID + " of " + custodyTestIssue + " as " + tc.next.Role + "."; !strings.HasPrefix(texts[0], head) {
				t.Errorf("the saved text begins %q, want %q", texts[0][:min(len(texts[0]), len(head))], head)
			}
			_, section, cut := strings.Cut(texts[0], "### Report your result")
			if !cut {
				t.Fatalf("the saved text does not say how to report:\n%s", texts[0])
			}
			for _, want := range tc.asks {
				if !strings.Contains(section, want) {
					t.Errorf("the report of the %s lacks %s:\n%s", tc.next.Role, want, section)
				}
			}
			if strings.Contains(section, tc.never) {
				t.Errorf("the report of the %s asks for %s, which is the earlier role's:\n%s", tc.next.Role, tc.never, section)
			}
			if launch.BindingID == old.BindingID || launch.Session == old.Session {
				t.Errorf("the new launch has the binding %s and the session %q, want its own, not %s and %q of the earlier one",
					launch.BindingID, launch.Session, old.BindingID, old.Session)
			}
			for _, binding := range sent {
				if binding.BindingID != launch.BindingID || binding.Session == old.Session {
					t.Errorf("Dispatch was asked to confirm the binding %s with the session %q, want only the new launch's binding %s without the earlier session %q",
						binding.BindingID, binding.Session, launch.BindingID, old.Session)
				}
			}
			c, found, err := st.ReadClaim(ctx, launch.Claim)
			if err != nil || !found || c.Role != claim.Role(tc.next.Role) || c.ServedRole() != tc.served || c.Pending != nil {
				t.Errorf("the place's claim has the role %q, serves as %q and holds %+v (found %t, %v), want the role %q serving as %q with no typed delivery",
					c.Role, c.ServedRole(), c.Pending, found, err, tc.next.Role, tc.served)
			}
		})
	}
}

func TestARefusedStartInThePlaceOfAnotherAgentTellsTheArchitectTheRoleOfTheTask(t *testing.T) {
	t.Parallel()
	reported := func(id, commit string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: "input-" + id, Definition: dispatch.WorkflowTask{ID: id, Role: "implementer", Repository: placeRepository},
			Report: &report.Receipt{Facts: report.Facts{Commit: commit}}}
	}
	for _, tc := range []struct {
		name       string
		left, next dispatch.WorkflowTask
	}{
		{name: "an implementer in the place of a reviewer of the plan", left: placeChecker("earlier", "first-checker"), next: placeImplementer("build", "builder")},
		{name: "a reviewer of the plan in the place of an implementer", left: placeImplementer("earlier", "first-builder"), next: placeChecker("build", "second-checker")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			p := newPlaceSwap(t, tc.left, tc.next, reported("a", strings.Repeat("1", 40)), reported("b", strings.Repeat("2", 40)))
			p.client.shows = &p.snapshot
			spawned := len(p.r.rt.CallsOf("Spawn"))

			if err := p.w.launchSelectedTask(t.Context(), p.snapshot, p.slot); err != nil {
				t.Fatalf("start the task of %s, whose inputs name no one commit, in the place of %s: %v", tc.next.Agent, tc.left.Agent, err)
			}
			if spawns := len(p.r.rt.CallsOf("Spawn")) - spawned; spawns != 0 {
				t.Errorf("the refused start made %d new processes, want none", spawns)
			}
			notices := noticesOfKind(t, p.st.Pool(), custodyTestIssue, "worker-died")
			if len(notices) != 1 || notices[0].Role != claim.Role(tc.next.Role) ||
				notices[0].Reason != "Task "+tc.next.ID+", attempt "+custodyTestAttempt+", launch 1." ||
				notices[0].Failure == nil || !strings.Contains(notices[0].Failure.Detail, "attests inputs a, b") {
				t.Fatalf("the architect was told %+v, want one notice that names the %s of the refused task, not the %s that held the place", notices, tc.next.Role, tc.left.Role)
			}
		})
	}
}

type placeTextClient struct {
	custodyPlacementClient
	shows *dispatch.WorkflowSnapshot
	mu    sync.Mutex
	sent  []report.Binding
	saved []string
}

func (c *placeTextClient) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if c.shows == nil || issue != c.shows.Issue {
		return c.custodyPlacementClient.WorkflowSnapshot(ctx, issue)
	}
	return *c.shows, nil
}

func (c *placeTextClient) ConfirmTaskLaunch(ctx context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	word, err := c.custodyPlacementClient.ConfirmTaskLaunch(ctx, issue, attempt, number, binding)
	c.sent = append(c.sent, binding)
	if err != nil || binding.TaskText == nil {
		return word, err
	}
	c.saved = append(c.saved, binding.TaskText.Text)
	at := time.Now()
	word.TaskText = &report.SavedTaskText{Text: binding.TaskText.Text, BoundAt: &at}
	return word, nil
}

func (c *placeTextClient) record() ([]report.Binding, []string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.sent), slices.Clone(c.saved)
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
