package daemon

import (
	"errors"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func idleLauncherRuns(c supervise.Claim) *taskwayRuns {
	runs := launcherRuns([]supervise.Claim{c})
	runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation, Session: c.Session, Conversation: c.Session})
	return runs
}

func launchersAgentUnderADueRound(t *testing.T) (*podUpdateRig, supervise.Claim) {
	t.Helper()
	rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
	agent := rig.claimOf(claim.RoleImplementer)
	rig.s.plan.agentRuns, rig.s.plan.taskEnds = idleLauncherRuns(agent), readEnds()
	rig.drifts(podUpdateDrift)
	return rig, agent
}

func (r *podUpdateRig) opensTheRound() {
	r.t.Helper()
	r.tick()
	r.awaitRound(claim.RoleImplementer, podUpdateRound)
	r.awaitRound(claim.RoleTester, podUpdateRound)
	r.settleAll()
	r.clockAt(podUpdateStart.Add(72 * time.Hour))
}

func TestAPodUpdateWaitsForWhatTheLauncherSaysThatItsIdleAgentRuns(t *testing.T) {
	t.Parallel()
	const held = "supervise: the pod of this update round is held; the replacement waits until nothing holds it"
	for _, tc := range []struct {
		name   string
		says   []shimwire.LauncherAdmissionStatus
		silent error
		kinds  []any
	}{
		{name: "a background job", says: []shimwire.LauncherAdmissionStatus{{JobsRunning: true}}, kinds: []any{"job"}},
		{name: "a turn whose start has not come", says: []shimwire.LauncherAdmissionStatus{{TurnOpen: true}}, kinds: []any{"turn"}},
		{name: "a job whose result starts a turn a moment later",
			says: []shimwire.LauncherAdmissionStatus{{ResultWaiting: true}, {TurnOpen: true}}, kinds: []any{"turn"}},
		{name: "no answer", silent: runtime.ErrOrderUnanswered},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, agent := launchersAgentUnderADueRound(t)
			rig.rt.ScriptAgentAdmission(agent.Token, tc.says...)
			rig.rt.FailAgentAdmission(tc.silent)
			rig.opensTheRound()
			rig.sweepsSettled(2)
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("72 hours on, the pod was replaced %d times while its agent's launcher says %s, want it kept", len(calls), tc.name)
			}
			lines := loggedMessages(t, rig.logs.String(), held)
			if len(lines) == 0 {
				t.Fatal("no line says what holds the pod")
			}
			key, want := "background", any(map[string]any{holdName(t, claim.RoleImplementer): tc.kinds})
			if tc.silent != nil {
				key, want = "turnUnread", []any{holdName(t, claim.RoleImplementer)}
			}
			if got := lines[len(lines)-1][key]; !reflect.DeepEqual(got, want) {
				t.Errorf("the line that says what holds the pod names %s %v, want %v", key, got, want)
			}

			rig.rt.FailAgentAdmission(nil)
			rig.rt.ScriptAgentAdmission(agent.Token, shimwire.LauncherAdmissionStatus{})
			rig.sweepsSettled(1)
			if calls := rig.replacements(); len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
				t.Fatalf("first sweep after the launcher says that nothing runs: eviction calls = %+v, want one for %s", calls, podUpdatePod)
			}
		})
	}
}

func TestAPodUpdateReplacesThePodOfALaunchersAgentThatRunsNothing(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		says   shimwire.LauncherAdmissionStatus
		silent error
		closed bool
		asked  bool
	}{
		{name: "nothing", asked: true},
		{name: "work that the next run goes on with", says: shimwire.LauncherAdmissionStatus{WorkOwed: true}, asked: true},
		{name: "a result for the next prompt", says: shimwire.LauncherAdmissionStatus{ResultWaiting: true}, asked: true},
		{name: "a launcher from before the order", silent: runtime.ErrOrderNotTaken, asked: true},
		{name: "an agent with no session open", silent: errors.New("the test's launcher must not be asked"), closed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig, agent := launchersAgentUnderADueRound(t)
			if tc.closed {
				rig.s.plan.agentRuns = launcherRuns([]supervise.Claim{agent})
			}
			rig.rt.ScriptAgentAdmission(agent.Token, tc.says)
			rig.rt.FailAgentAdmission(tc.silent)
			rig.opensTheRound()
			rig.sweepsSettled(1)
			if calls := rig.replacements(); len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
				t.Fatalf("eviction calls = %+v, want one for %s", calls, podUpdatePod)
			}
			if questions := len(rig.rt.CallsOf("AgentAdmission")); (questions > 0) != tc.asked {
				t.Errorf("the launcher was asked %d times, want it asked: %t", questions, tc.asked)
			}
		})
	}
}

func TestAPodUpdateAsksALauncherOnlyWhenNothingElseHoldsTheRoundsPod(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig, agent := launchersAgentUnderADueRound(t)
	rig.rt.ScriptAgentAdmission(agent.Token, shimwire.LauncherAdmissionStatus{})
	rig.driftsBy()
	rig.sweepsSettled(3)
	if questions := len(rig.rt.CallsOf("AgentAdmission")); questions != 0 {
		t.Fatalf("with no update round open, the launcher was asked %d times, want never", questions)
	}
	rig.handle(role, supervise.StreamTurnStart{Claim: agent.Token})
	rig.drifts(podUpdateDrift)
	rig.opensTheRound()
	rig.sweepsSettled(3)
	if questions := len(rig.rt.CallsOf("AgentAdmission")); questions != 0 {
		t.Fatalf("while a turn held the pod, the launcher was asked %d times, want never", questions)
	}
	rig.handle(role, supervise.StreamTurnEnd{Claim: agent.Token})
	rig.sweepsSettled(1)
	if calls := rig.replacements(); len(calls) != 1 {
		t.Fatalf("the turn ended, and the pod was replaced %d times, want once", len(calls))
	}
}
