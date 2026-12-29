package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

type plainDispatch struct{ dispatch.Client }

func decideRig(t *testing.T) (plan, *supervisor, *workflowRuntime, *store.Store, claim.Token) {
	t.Helper()
	st := taskCustodyTestStore(t)
	rig := newIssueRig(t)
	rig.sup.store, rig.sup.deps.Store = st, st
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: rig.project,
		dispatch: &taskConfirmationTestClient{}, releaseMark: &projectRelease{}}
	token, err := claim.AgentToken(rig.project, custodyTestIssue, "agent-one")
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, st, time.Now, quietLogger())
	return plan{agentRuns: runs}, rig.sup, w, st, token
}

func TestDecideAgentRunsTurnsTheUnwiredAnswerIntoTheChecks(t *testing.T) {
	t.Parallel()
	p, sup, w, st, token := decideRig(t)
	unwired := p.agentRuns.StartTask(t.Context(), token, "pod-1", shimwire.LauncherStartTask{ID: "ask-0", Generation: 1, Session: "ses-1"})
	if unwired.State != shimwire.StartTaskWait || !strings.Contains(unwired.Reason, "does not decide") {
		t.Fatalf("control: before the boot wires them the answer = %+v, want wait with the unwired reason", unwired)
	}
	if err := decideAgentRuns(t.Context(), p, sup, w, st); err != nil {
		t.Fatalf("wire the agent runs at the boot: %v", err)
	}
	wired := p.agentRuns.StartTask(t.Context(), token, "pod-1", shimwire.LauncherStartTask{ID: "ask-1", Generation: 1, Session: "ses-1"})
	if wired.State == shimwire.StartTaskWait && strings.Contains(wired.Reason, "does not decide") {
		t.Fatalf("after the boot the answer = %+v, want the checks to run, not the unwired reason", wired)
	}
}

func TestADeploymentWithoutAgentRunsWiresNothing(t *testing.T) {
	t.Parallel()
	_, sup, w, st, _ := decideRig(t)
	if err := decideAgentRuns(t.Context(), plan{}, sup, w, st); err != nil {
		t.Fatalf("a deployment that runs no agent program = %v, want it to pass", err)
	}
}

func TestADaemonThatRunsAgentProgramsRefusesToStartWithoutItsDecisions(t *testing.T) {
	t.Parallel()
	p, sup, w, st, _ := decideRig(t)
	for _, tc := range []struct {
		name string
		sup  *supervisor
		w    *workflowRuntime
		st   *store.Store
	}{
		{name: "without its supervision", w: w, st: st},
		{name: "without its workflow", sup: sup, st: st},
		{name: "without its store", sup: sup, w: w},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := decideAgentRuns(t.Context(), p, tc.sup, tc.w, tc.st); err == nil {
				t.Fatal("the boot went on, want it to refuse: the launcher would hold a run that the daemon cannot decide")
			}
		})
	}
	plain := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: plainDispatch{}}
	if err := decideAgentRuns(t.Context(), p, sup, plain, st); err == nil || !strings.Contains(err.Error(), "current one") {
		t.Fatalf("a Dispatch client that cannot read a launch = %v, want a refusal that names it", err)
	}
}

// TestABootedDaemonAnswersMayIStartWithItsChecks is the one test that fails when nobody calls
// decideAgentRuns in the daemon's boot: it asks the runs of a daemon that booted for real.
func TestABootedDaemonAnswersMayIStartWithItsChecks(t *testing.T) {
	t.Parallel()
	cfg := workflowConfig(t, workflowNATS(t))
	cfg.ACPRoles = []claim.Role{claim.RoleImplementer}
	o := fakeRuntime(agentProgramRuntime{Runtime: fake.NewRuntime()}, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	booted := make(chan *taskwayRuns, 1)
	o.bootAgentRuns = func(runs *taskwayRuns) { booted <- runs }
	startDaemon(t, cfg, o)
	var runs *taskwayRuns
	select {
	case runs = <-booted:
	case <-time.After(30 * time.Second):
		t.Fatal("the daemon booted and never named its agent runs")
	}
	if runs == nil {
		t.Fatal("the booted daemon holds no agent runs, and acp_roles names the implementer")
	}
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	answer := runs.StartTask(t.Context(), token, "pod-1", shimwire.LauncherStartTask{ID: "ask-boot", Generation: 1, Session: "ses-boot"})
	if answer.Reason == startTaskUnwired {
		t.Fatalf("the booted daemon answers %+v, want its checks: nobody gave the runs what they decide with", answer)
	}
}

func TestARunOrderedWithAnAgentProgramTakesNoDelivery(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", "S1-2", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 8, PodUID: "pod-8"})
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		&endRecorder{runs: map[claim.Token]store.TaskwayRun{}}, time.Now, quietLogger())
	other, err := claim.NewToken("s1", "S1-3", claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name       string
		runtime    *workflowRuntime
		token      claim.Token
		generation uint64
		want       bool
	}{
		{"the run the daemon ordered this way", &workflowRuntime{agentRuns: runs}, token, 8, true},
		{"another generation of the same claim", &workflowRuntime{agentRuns: runs}, token, 9, false},
		{"a claim that runs the old way", &workflowRuntime{agentRuns: runs}, other, 8, false},
		{"a deployment without the setting", &workflowRuntime{}, token, 8, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := tc.runtime.agentRunOrdered(tc.token, tc.generation); got != tc.want {
				t.Fatalf("agentRunOrdered(%s, %d) = %t, want %t", tc.token, tc.generation, got, tc.want)
			}
		})
	}
}
