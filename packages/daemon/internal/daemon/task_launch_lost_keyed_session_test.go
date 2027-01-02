package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// TestALostKeyedSessionStartsTheNextTaskFreshAndTellsTheArchitectOnce ends the process of a keyed
// worker after its task, and no session store holds its session. The key's next task starts a fresh
// session whose launch is built knowing the session was lost, the task goes to that session, and the
// architect is told once, by a notice that names the lost session.
func TestALostKeyedSessionStartsTheNextTaskFreshAndTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	const agent, repo, freshSession = "cd", "acme/widgets", "ses-fresh-cd"
	st := taskCustodyTestStore(t)
	r := newIssueRig(t)
	r.sup.store, r.sup.deps.Store = st, st
	r.sup.deps.TaskClaim, r.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	built := &lostSessionSpecs{reuseModelSpecs: reuseModelSpecs{specs{models: []string{""}}}}
	r.sup.deps.Specs = built
	records := record.NewStore()
	engine := workflow.New(records, workflow.Config{Project: r.project, Repositories: testRepositories}, quietLogger(), workflowtest.Core)
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, records: records, log: quietLogger(), handlers: []intake.Handler{engine},
		dispatchProject: "LEGION", projectID: r.project, outbox: &outbox{supervisor: r.sup}}
	r.sup.deps.SessionLost = w.sessionLost
	_, err := st.OpenTreeLifecycle(ctx, r.project, custodyTestIssue, treelifecycle.AuthorityWorkflow)
	if err != nil {
		t.Fatal(err)
	}
	worker, err := claim.AgentToken(r.project, custodyTestIssue, agent)
	if err != nil {
		t.Fatal(err)
	}
	m, _, err := createPinnedForTest(t, r.sup, ctx, supervise.Claim{Token: worker, Project: r.project, Issue: custodyTestIssue,
		Tree: custodyTestIssue, Role: claim.RoleImplementer, State: supervise.StateQueued})
	if err != nil {
		t.Fatal(err)
	}
	conn := fake.NewConn()
	r.conns.Register(worker, conn)
	placement := report.Placement{Workspace: "issue", PlaceKey: custodyTestIssue, Repository: repo}
	priorTask := dispatch.WorkflowTask{ID: "previous", Role: "implementer", Type: "implementation", Agent: agent, Repository: repo}
	if err := m.Handle(withTaskLaunch(ctx, taskLaunchSpec{Definition: priorTask, Placement: placement}), supervise.RequestSpawn{Claim: worker}); err != nil {
		t.Fatal(err)
	}
	r.sayReady(worker, m)
	held := m.Claim()
	previous := recordReadyTaskLaunch(t, st, held, priorTask, &placement)

	r.rt.ScriptResume(fake.SpawnResult{Err: fmt.Errorf("resume %s: %w: no session store holds %s", worker, runtime.ErrSessionFileMissing, held.Session)})
	if err := m.Handle(ctx, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *held.Locator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		t.Fatalf("end the keyed worker's process: %v", err)
	}
	if ended := m.Claim(); ended.State != supervise.StateQueued || ended.Session != held.Session || ended.ProcessEndedAt().IsZero() ||
		len(r.rt.CallsOf("Resume")) != 0 || len(r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("after its process ended the keyed worker is %s with session %q, %d resumes and %d spawns; want it queued with session %s and no start before its next task",
			ended.State, ended.Session, len(r.rt.CallsOf("Resume")), len(r.rt.CallsOf("Spawn")), held.Session)
	}

	take, err := st.ReserveTaskTake(ctx, custodyTestIssue, "next", 5)
	if err != nil {
		t.Fatal(err)
	}
	if err := st.RecordTaskTake(ctx, take, custodyTestAttempt); err != nil {
		t.Fatal(err)
	}
	next := dispatch.WorkflowAttempt{ID: custodyTestAttempt, TaskKey: "next", TeamRun: take.TeamRun, Current: true,
		Definition: dispatch.WorkflowTask{ID: "next", Role: "implementer", Type: "implementation", Agent: agent, Repository: repo}}
	snapshot := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Attempts: []dispatch.WorkflowAttempt{next, previous}}
	slot := dispatch.WorkflowTaskSlot{ID: "next", Key: "next", TeamRun: take.TeamRun, Attempt: custodyTestAttempt, ReadinessRevision: 6, LaunchReady: true}
	w.dispatch = &taskConfirmationTestClient{team: take.TeamRun, acceptedRevision: 6}

	if err := w.launchSelectedTask(ctx, snapshot, slot); !errors.Is(err, supervise.ErrLaunchWaits) ||
		len(r.rt.CallsOf("Resume")) != 0 || len(r.rt.CallsOf("Spawn")) != 1 {
		t.Fatalf("next task before the old worker's scope ended = %v, want a wait without a resume or start", err)
	}
	if err := r.rt.Stop(ctx, *held.Locator); err != nil {
		t.Fatal(err)
	}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the next task's start to settle", m.Wait)
	resumes, spawns := r.rt.CallsOf("Resume"), r.rt.CallsOf("Spawn")
	if len(resumes) != 1 || resumes[0].Spec.ResumeSessionFile != held.SessionFile && resumes[0].Spec.ResumeSessionID != held.Session {
		t.Fatalf("the next task asked the runtime for %d resumes (%+v), want one of session %s", len(resumes), resumes, held.Session)
	}
	if len(spawns) != 2 || spawns[1].Spec.ResumeSessionFile != "" || spawns[1].Spec.ResumeSessionID != "" || spawns[1].Spec.ResumeSession != "" {
		t.Fatalf("after the failed resume the runtime started %d processes, want a second one that resumes nothing", len(spawns))
	}
	if lost := built.last(t); lost.SessionLost != supervise.SessionLossGone || lost.Abandoned.Session != held.Session || lost.Session != "" {
		t.Fatalf("the fresh launch was built for a claim with SessionLost %q, abandoned %q and session %q; want %q, %s and none",
			lost.SessionLost, lost.Abandoned.Session, lost.Session, supervise.SessionLossGone, held.Session)
	}
	launch, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "next", custodyTestAttempt)
	if err != nil || !found || launch.Claim != worker || launch.ProcessGeneration != spawns[1].Spec.Generation || launch.Session != "" {
		t.Fatalf("the next task's launch is %+v (found %t, err %v), want it bound to the fresh process at generation %d",
			launch, found, err, spawns[1].Spec.Generation)
	}

	fresh := fake.NewConn()
	r.conns.Register(worker, fresh)
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: worker, Generation: launch.ProcessGeneration, Session: freshSession,
			SessionFile: "/sessions/fresh-cd.jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: worker, Generation: launch.ProcessGeneration, Session: freshSession},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("handle %T for the fresh agent: %v", ev, err)
		}
	}
	snapshot.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: launch.Launch, Agent: agent, Placement: &placement}}
	if err := w.launchSelectedTask(ctx, snapshot, slot); err != nil {
		t.Fatal(err)
	}
	testwait.Returns(t, "the next task's delivery to settle", m.Wait)
	delivered, found, err := st.LatestTaskLaunch(ctx, custodyTestIssue, "next", custodyTestAttempt)
	if prompts := fresh.Prompts(); err != nil || !found || delivered.Session != freshSession || len(prompts) != 1 ||
		prompts[0].DeliveryID != delivered.BindingID || len(conn.Prompts()) != 0 {
		t.Fatalf("the next task went to %+v with %d prompts on the fresh session and %d on the lost one; want it on %s alone",
			delivered, len(fresh.Prompts()), len(conn.Prompts()), freshSession)
	}

	testwait.Eventually(t, "the architect's notice of the lost session", func() bool {
		return len(noticesOfKind(t, st.Pool(), custodyTestIssue, "session-lost")) != 0
	})
	notices := noticesOfKind(t, st.Pool(), custodyTestIssue, "session-lost")
	if len(notices) != 1 || !strings.Contains(notices[0].Reason, held.Session) {
		t.Fatalf("the architect was told %+v, want one session-lost notice that names session %s", notices, held.Session)
	}
}

// lostSessionSpecs keeps each claim a launch is built for.
type lostSessionSpecs struct {
	reuseModelSpecs
	mu    sync.Mutex
	built []supervise.Claim
}

func (s *lostSessionSpecs) SpawnSpec(ctx context.Context, c supervise.Claim) (runtime.SpawnSpec, error) {
	s.mu.Lock()
	s.built = append(s.built, c)
	s.mu.Unlock()
	return s.reuseModelSpecs.SpawnSpec(ctx, c)
}

func (s *lostSessionSpecs) last(t *testing.T) supervise.Claim {
	t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.built) == 0 {
		t.Fatal("no launch was built")
	}
	return s.built[len(s.built)-1]
}
