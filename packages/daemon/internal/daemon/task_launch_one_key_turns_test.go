package daemon

import (
	"context"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	checksRepository    = "acme/widgets"
	checksHead          = "9d1f0c3b7a6e5d4c3b2a1f0e9d8c7b6a5f4e3d2c"
	checksBuildAttempt  = "5b0c6f1e-3d4a-4c1b-9e2f-7a8b9c0d1e2f"
	checksTestAttempt   = "8d3e2a71-6c5b-4f09-a1d2-3e4f5a6b7c8d"
	checksReviewAttempt = "c4f1a9e2-0b3d-4e5f-8a7b-6c5d4e3f2a1b"
)

// TestTwoChecksOfOneKeyTakeTurnsAndAChangeOfRoleStartsASessionOfItsOwn gives a test and a review
// of one reported implementation the same agent key. The review waits while the test's turn runs,
// before and after the test reports, and reserves nothing then. Once that turn ends, a review of
// the tester's own role is delivered on the test's session, in the one process. A review of role
// reviewer runs with the reviewer's prompt, so it starts on the same claim in a session of its
// own, in a second process started as role reviewer, and the architect is told once why the test's
// session was replaced. Both checks are confirmed at the implementation's reported commit.
func TestTwoChecksOfOneKeyTakeTurnsAndAChangeOfRoleStartsASessionOfItsOwn(t *testing.T) {
	t.Parallel()
	checkTasksTakeTurnsOnAgent(t, "checker")
}

func checkTasksTakeTurnsOnAgent(t *testing.T, agent string) {
	t.Helper()
	for _, tc := range []struct {
		name, role, roleType string
		fresh                bool
	}{
		{name: "a review of role reviewer", role: "reviewer", roleType: "review", fresh: true},
		{name: "a review of the tester's own role", role: "tester", roleType: "testing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			c := newChecksRig(t, agent, agent)
			c.attempt("review").Definition.Role, c.attempt("review").Definition.Type = tc.role, tc.roleType
			records := record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: c.r.project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
			c.w.records, c.w.log, c.w.handlers = records, quietLogger(), []intake.Handler{engine}
			c.r.sup.deps.SessionLost = c.w.sessionLost
			c.launch("test")
			worker := c.saved("test").Claim
			conn := fake.NewConn()
			c.r.conns.Register(worker, conn)
			m := c.machine(worker)
			c.r.sayReady(worker, m)
			c.confirmed("test")
			c.launch("test")
			testwait.Returns(t, "the test's delivery to settle", m.Wait)
			test := c.saved("test")
			if prompts := conn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != test.BindingID || test.Session == "" {
				t.Fatalf("the keyed worker holds %d prompts and the test launch %+v, want the test delivered to its session", len(prompts), test)
			}
			if err := m.Handle(ctx, supervise.StreamTurnStart{Claim: worker}); err != nil {
				t.Fatal(err)
			}
			if state := m.View().State; state != supervise.StateWorking {
				t.Fatalf("the keyed worker is %s after the test's turn started, want working", state)
			}

			held := func(when string) {
				t.Helper()
				c.launch("review")
				testwait.Returns(t, "the review's pass to settle", m.Wait)
				if review, found := c.find("review"); found {
					t.Fatalf("%s the review reserved launch %+v on the key", when, review)
				}
				if bound := c.client.bindings(checksReviewAttempt); len(bound) != 0 {
					t.Fatalf("%s Dispatch was asked to confirm the review on %+v", when, bound)
				}
				if spawns, prompts := len(c.r.rt.CallsOf("Spawn")), len(conn.Prompts()); spawns != 1 || prompts != 1 {
					t.Fatalf("%s the key ran %d processes and holds %d prompts, want the one process with the test's prompt alone", when, spawns, prompts)
				}
				if p := m.View().Claim.Pending; p == nil || p.TaskLaunch == nil || *p.TaskLaunch != test.TaskLaunch {
					t.Fatalf("%s the keyed worker holds %+v, want the test's delivery", when, p)
				}
			}
			held("while the test's turn runs before its report,")
			c.passed("test", test.Session)
			held("while the test's turn runs after its report,")

			for _, ev := range []supervise.Event{
				supervise.StreamTurnEnd{Claim: worker},
				supervise.StreamPromptResult{Claim: worker, DeliveryID: test.BindingID, AgentInvoked: true, Status: "completed"},
			} {
				if err := m.Handle(ctx, ev); err != nil {
					t.Fatalf("end the test's turn with %T: %v", ev, err)
				}
			}
			testwait.Returns(t, "the test's turn to end", m.Wait)
			c.launch("review")
			testwait.Returns(t, "the review's pass to settle", m.Wait)
			if tc.fresh {
				reviewInItsOwnSession(t, c, m, conn, test)
			} else {
				review, found := c.find("review")
				prompts := conn.Prompts()
				if !found || review.Claim != worker || review.Session != test.Session || review.ProcessGeneration != test.ProcessGeneration ||
					len(prompts) != 2 || prompts[1].DeliveryID != review.BindingID || len(c.r.rt.CallsOf("Spawn")) != 1 {
					t.Fatalf("after the test's turn the review of role %s launched %+v (found %t) with %d prompts and %d processes; want it delivered on %s's session %s",
						tc.role, review, found, len(prompts), len(c.r.rt.CallsOf("Spawn")), worker, test.Session)
				}
				if p := m.View().Claim.Pending; p == nil || p.TaskLaunch == nil || *p.TaskLaunch != review.TaskLaunch {
					t.Fatalf("the keyed worker holds %+v once the review is delivered, want the review's delivery alone", p)
				}
				if bound := c.client.bindings(checksReviewAttempt); len(bound) == 0 || bound[0].Session != test.Session {
					t.Fatalf("Dispatch confirmed the review on %+v, want the test's session %s", bound, test.Session)
				}
			}
			c.wantRevision("test")
			c.wantRevision("review")
		})
	}
}

// reviewInItsOwnSession wants the review of role reviewer, launched once the test's turn ended, on
// the test's claim in a second process started fresh as role reviewer; once that process is
// ready, the review is delivered on its session alone, and the architect is told once that the
// test's session was replaced and why.
func reviewInItsOwnSession(t *testing.T, c *checksRig, m *supervise.Machine, conn *fake.Conn, test store.SavedTaskLaunch) {
	t.Helper()
	const reviewSession = "ses-reviewer"
	worker := test.Claim
	review, found := c.find("review")
	spawns := c.r.rt.CallsOf("Spawn")
	if !found || review.Claim != worker || review.Session != "" || review.ProcessGeneration == test.ProcessGeneration ||
		len(spawns) != 2 || spawns[1].Spec.Role != claim.RoleReviewer || spawns[1].Spec.Generation != review.ProcessGeneration ||
		spawns[1].Spec.ResumeSessionID != "" || spawns[1].Spec.ResumeSession != "" || spawns[1].Spec.ResumeSessionFile != "" ||
		len(conn.Prompts()) != 1 {
		t.Fatalf("after the test's turn the review launched %+v (found %t), the key started %s and the test's session holds %d prompts; "+
			"want the review bound to a second process of %s, started as role reviewer with no session to resume, and the test's prompt alone on session %s",
			review, found, roleSessionStarts(spawns), len(conn.Prompts()), worker, test.Session)
	}
	if now := m.Claim(); now.Role != claim.RoleReviewer || now.Abandoned.Session != test.Session {
		t.Fatalf("after the review's start the claim runs as role %s and abandoned session %q, want role %s and the test's session %s abandoned",
			now.Role, now.Abandoned.Session, claim.RoleReviewer, test.Session)
	}
	fresh := fake.NewConn()
	c.r.conns.Register(worker, fresh)
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: review.ProcessGeneration, Session: reviewSession,
			SessionFile: "/sessions/reviewer.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: worker, Generation: review.ProcessGeneration, Session: reviewSession},
	} {
		if err := m.Handle(t.Context(), ev); err != nil {
			t.Fatalf("handle %T for the reviewer's process: %v", ev, err)
		}
	}
	c.confirmed("review")
	c.launch("review")
	testwait.Returns(t, "the review's delivery to settle", m.Wait)
	review = c.saved("review")
	if prompts := fresh.Prompts(); review.Session != reviewSession || review.ProcessGeneration != spawns[1].Spec.Generation ||
		len(prompts) != 1 || prompts[0].DeliveryID != review.BindingID || len(conn.Prompts()) != 1 || len(c.r.rt.CallsOf("Spawn")) != 2 {
		t.Fatalf("the ready reviewer's process took the review launch %+v with %d prompts, the test's session holds %d and the key started %d processes; want the review on session %s alone",
			review, len(prompts), len(conn.Prompts()), len(c.r.rt.CallsOf("Spawn")), reviewSession)
	}
	if p := m.View().Claim.Pending; p == nil || p.TaskLaunch == nil || *p.TaskLaunch != review.TaskLaunch {
		t.Fatalf("the keyed worker holds %+v once the review is delivered, want the review's delivery alone", p)
	}
	if bound := c.client.bindings(checksReviewAttempt); len(bound) == 0 || slices.ContainsFunc(bound, func(b report.Binding) bool { return b.Session == test.Session }) {
		t.Fatalf("Dispatch confirmed the review on %+v, want none on the test's session %s", bound, test.Session)
	}
	testwait.Eventually(t, "the architect's notice of the replaced session", func() bool {
		return len(noticesOfKind(t, c.st.Pool(), custodyTestIssue, "session-lost")) != 0
	})
	const why = "the task runs as role reviewer and the previous session ran as tester"
	if notices := noticesOfKind(t, c.st.Pool(), custodyTestIssue, "session-lost"); len(notices) != 1 ||
		!strings.Contains(notices[0].Reason, test.Session) || !strings.Contains(notices[0].Reason, why) {
		t.Fatalf("the architect was told %+v, want one session-lost notice that names the test's session %s and says %q", notices, test.Session, why)
	}
}

// TestDefaultTestAndReviewRunTogetherOnTwoAgentsAtOneRevision gives the test and the review of the
// default plan no agent key, as the default steps do. Each starts on its own agent, the review is
// delivered while the test's turn runs, both turns run at once, and both checks are confirmed at
// the implementation's reported commit.
func TestDefaultTestAndReviewRunTogetherOnTwoAgentsAtOneRevision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	c := newChecksRig(t, "", "")
	c.launch("test")
	c.launch("review")
	tester, reviewer := c.saved("test").Claim, c.saved("review").Claim
	if tester == reviewer || len(c.r.rt.CallsOf("Spawn")) != 2 {
		t.Fatalf("the default checks launched on %s and %s with %d processes, want two agents", tester, reviewer, len(c.r.rt.CallsOf("Spawn")))
	}
	testConn, reviewConn := fake.NewConn(), fake.NewConn()
	c.r.conns.Register(tester, testConn)
	c.r.conns.Register(reviewer, reviewConn)
	testWorker, reviewWorker := c.machine(tester), c.machine(reviewer)
	c.r.sayReady(tester, testWorker)
	c.r.sayReady(reviewer, reviewWorker)
	c.confirmed("test")
	c.confirmed("review")

	c.launch("test")
	testwait.Returns(t, "the test's delivery to settle", testWorker.Wait)
	if err := testWorker.Handle(ctx, supervise.StreamTurnStart{Claim: tester}); err != nil {
		t.Fatal(err)
	}
	c.launch("review")
	testwait.Returns(t, "the review's delivery to settle", reviewWorker.Wait)
	if err := reviewWorker.Handle(ctx, supervise.StreamTurnStart{Claim: reviewer}); err != nil {
		t.Fatal(err)
	}
	test, review := c.saved("test"), c.saved("review")
	if prompts := testConn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != test.BindingID {
		t.Fatalf("the tester holds %d prompts, want the test's delivery %s", len(prompts), test.BindingID)
	}
	if prompts := reviewConn.Prompts(); len(prompts) != 1 || prompts[0].DeliveryID != review.BindingID {
		t.Fatalf("the reviewer holds %d prompts while the test's turn runs, want the review's delivery %s", len(prompts), review.BindingID)
	}
	if testState, reviewState := testWorker.View().State, reviewWorker.View().State; testState != supervise.StateWorking || reviewState != supervise.StateWorking {
		t.Fatalf("the tester is %s and the reviewer %s, want both in their turns at once", testState, reviewState)
	}
	if test.Session == "" || review.Session == "" || test.Session == review.Session {
		t.Fatalf("the test runs on session %q and the review on %q, want two sessions", test.Session, review.Session)
	}
	c.wantRevision("test")
	c.wantRevision("review")
}

type checksRig struct {
	t        *testing.T
	st       *store.Store
	r        *issueRig
	w        *workflowRuntime
	client   *checkLaunchConfirmations
	attempts []dispatch.WorkflowAttempt
	slots    map[string]dispatch.WorkflowTaskSlot
}

// newChecksRig holds a reported implementation at checksHead and a test and a review that both
// attest it, taken by this daemon, with the given agent keys.
func newChecksRig(t *testing.T, testAgent, reviewAgent string) *checksRig {
	t.Helper()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.sup.deps.Specs = reuseModelSpecs{specs{models: []string{""}}}
	if _, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow); err != nil {
		t.Fatal(err)
	}
	c := &checksRig{t: t, st: st, r: r, slots: make(map[string]dispatch.WorkflowTaskSlot)}
	var team string
	for _, task := range []struct{ key, attempt string }{{"test", checksTestAttempt}, {"review", checksReviewAttempt}} {
		take, err := st.ReserveTaskTake(ctx, custodyTestIssue, task.key, 5)
		if err != nil {
			t.Fatal(err)
		}
		if err := st.RecordTaskTake(ctx, take, task.attempt); err != nil {
			t.Fatal(err)
		}
		if team != "" && take.TeamRun != team {
			t.Fatalf("the two takes hold team runs %s and %s, want the issue's one", team, take.TeamRun)
		}
		team = take.TeamRun
		c.slots[task.key] = dispatch.WorkflowTaskSlot{ID: task.key, Key: task.key, TeamRun: team, Attempt: task.attempt,
			ReadinessRevision: 6, LaunchReady: true}
	}
	check := func(id, key, role, roleType, agent string) dispatch.WorkflowAttempt {
		return dispatch.WorkflowAttempt{ID: id, TaskKey: key, TeamRun: team, Current: true,
			Definition: dispatch.WorkflowTask{ID: key, Role: role, Type: roleType, Agent: agent, Repository: checksRepository},
			Inputs:     []dispatch.WorkflowInput{{Attempt: checksBuildAttempt, Attests: true}}}
	}
	c.attempts = []dispatch.WorkflowAttempt{
		{ID: checksBuildAttempt, TaskKey: "build", TeamRun: team, Current: true,
			Definition: dispatch.WorkflowTask{ID: "build", Role: "implementer", Type: "implementation", Agent: "builder", Repository: checksRepository},
			Launches:   []dispatch.WorkflowLaunch{{Number: 1, Agent: "builder", Session: "ses-builder"}},
			Report: &report.Receipt{ID: "build-report", Issue: custodyTestIssue, Run: checksBuildAttempt, Launch: 1, Session: "ses-builder",
				Status: report.Accepted, Facts: report.Facts{Commit: checksHead, Summary: "Built the widget."}}},
		check(checksTestAttempt, "test", "tester", "testing", testAgent),
		check(checksReviewAttempt, "review", "reviewer", "review", reviewAgent),
	}
	c.client = &checkLaunchConfirmations{team: team}
	c.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: c.client, dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	return c
}

func (c *checksRig) attempt(key string) *dispatch.WorkflowAttempt {
	c.t.Helper()
	for i := range c.attempts {
		if c.attempts[i].TaskKey == key {
			return &c.attempts[i]
		}
	}
	c.t.Fatalf("no attempt of task %s", key)
	return nil
}

func (c *checksRig) snapshot() dispatch.WorkflowSnapshot {
	return dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true,
		Plan: &dispatch.WorkflowPlan{ID: "plan", Source: "default"}, Attempts: slices.Clone(c.attempts)}
}

func (c *checksRig) launch(key string) {
	c.t.Helper()
	if err := c.w.launchSelectedTask(c.t.Context(), c.snapshot(), c.slots[key]); err != nil {
		c.t.Fatalf("launch the %s: %v", key, err)
	}
}

func (c *checksRig) find(key string) (store.SavedTaskLaunch, bool) {
	c.t.Helper()
	launch, found, err := c.st.LatestTaskLaunch(c.t.Context(), custodyTestIssue, key, c.slots[key].Attempt)
	if err != nil {
		c.t.Fatal(err)
	}
	return launch, found
}

func (c *checksRig) saved(key string) store.SavedTaskLaunch {
	c.t.Helper()
	launch, found := c.find(key)
	if !found {
		c.t.Fatalf("the %s has no launch", key)
	}
	return launch
}

func (c *checksRig) machine(worker claim.Token) *supervise.Machine {
	c.t.Helper()
	m, ok := c.r.sup.Machine(worker)
	if !ok {
		c.t.Fatalf("no machine supervises %s", worker)
	}
	return m
}

// confirmed has the snapshot list the check's first launch with the placement Dispatch confirmed,
// as Dispatch does once it confirms a launch.
func (c *checksRig) confirmed(key string) {
	c.t.Helper()
	bound := c.client.bindings(c.slots[key].Attempt)
	if len(bound) == 0 {
		c.t.Fatalf("Dispatch confirmed no launch of the %s", key)
	}
	c.attempt(key).Launches = []dispatch.WorkflowLaunch{{Number: 1, Agent: bound[0].AgentKey, Placement: &report.Placement{
		Workspace: "issue", PlaceKey: custodyTestIssue, Repository: checksRepository, Revision: bound[0].Revision}}}
}

func (c *checksRig) passed(key, session string) {
	a := c.attempt(key)
	a.Report = &report.Receipt{ID: key + "-pass", Issue: custodyTestIssue, Run: a.ID, Launch: 1, Session: session,
		Status: report.Accepted, Facts: report.Facts{Commit: checksHead, Summary: "The " + key + " passed."}}
}

func (c *checksRig) wantRevision(key string) {
	c.t.Helper()
	bound := c.client.bindings(c.slots[key].Attempt)
	if len(bound) == 0 {
		c.t.Fatalf("Dispatch confirmed no launch of the %s", key)
	}
	for _, b := range bound {
		if b.Repository != checksRepository || b.Revision != checksHead || b.PullRequest != 0 {
			c.t.Fatalf("Dispatch confirmed the %s at %s@%s (pull %d), want %s@%s, the implementation's reported commit",
				key, b.Repository, b.Revision, b.PullRequest, checksRepository, checksHead)
		}
	}
}

// checkLaunchConfirmations confirms each launch of custodyTestIssue's team run at the binding's own
// placement and keeps the bindings of each attempt.
type checkLaunchConfirmations struct {
	dispatch.Client
	dispatch.TaskWorkflowClient
	dispatch.TaskLaunchTextClient
	team  string
	mu    sync.Mutex
	bound map[string][]report.Binding
}

func (*checkLaunchConfirmations) WorkflowSnapshot(context.Context, string) (dispatch.WorkflowSnapshot, error) {
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound}
}

func (c *checkLaunchConfirmations) ConfirmTaskLaunch(_ context.Context, issue, attempt string, number uint64, binding report.Binding) (report.Confirmation, error) {
	if issue != custodyTestIssue || number != 1 || binding.TeamRun != c.team || binding.BindingID == "" || binding.ReadinessRevision != 6 {
		return report.Confirmation{}, &dispatch.Error{Status: http.StatusConflict}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.bound == nil {
		c.bound = make(map[string][]report.Binding)
	}
	c.bound[attempt] = append(c.bound[attempt], binding)
	return report.Confirmation{ReportWriteRoute: "reports", Placement: &report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue,
		Repository: binding.Repository, PullRequest: binding.PullRequest, Revision: binding.Revision}}, nil
}

func (c *checkLaunchConfirmations) bindings(attempt string) []report.Binding {
	c.mu.Lock()
	defer c.mu.Unlock()
	return slices.Clone(c.bound[attempt])
}
