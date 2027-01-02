package daemon

import (
	"context"
	"errors"
	"maps"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func agentPodLocator(token claim.Token, generation uint64) *runtime.Locator {
	return &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: token, Incarnation: "pod-uid-" + string(token),
		Sandbox: &runtime.SandboxLocator{PodUID: "pod-uid-" + string(token), Generation: generation, Name: "legion-legion-legion-208"}}
}

func TestAStateOfItsLauncherWorksAClaimOfTheNewWay(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue, claim.RoleImplementer)
	m, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleImplementer,
		Session: "ses-1", Generation: 7, State: supervise.StateReady, Locator: agentPodLocator(token, 7),
	})
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	runs.serve(taskway.NewAgents(), registry, sup.post, recordsRuns{}, time.Now, quietLogger())
	registry.Ordered(token, taskway.Run{Generation: 7, PodUID: "pod-uid-" + string(token)})
	child := shimwire.LauncherChild{Generation: 7, PID: 42,
		AgentSecrets: &shimwire.AgentSecretsHello{Thumbprint: "thumb", PodToken: "pod-token"},
		Agent:        &shimwire.LauncherAgent{Session: "ses-1", Conversation: "conv-1", Turn: "turn-1"}}
	runs.AgentStateTold(token, "pod-uid-"+string(token), 3, child)
	wantMachineState(t, sup, m, supervise.StateWorking, "the open turn its launcher reported")

	child.Agent.Turn = ""
	runs.AgentStateTold(token, "pod-uid-"+string(token), 3, child)
	wantMachineState(t, sup, m, supervise.StateIdle, "the turn its launcher reported as over")
}

func TestTheKeyOfAPanesAgentReachesItsMachine(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	token := mustClaimToken(t, issue, claim.RoleArchitect)
	m, _, err := createPinnedForTest(t, sup, t.Context(), supervise.Claim{
		Token: token, Project: "legion", Tree: issue, Issue: issue, Role: claim.RoleArchitect,
		Session: "ses-1", Generation: 7, State: supervise.StateReady,
		Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: token, Incarnation: "pane-7", Tmux: &runtime.TmuxLocator{Pane: "%7", Generation: 7}},
	})
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	registry := taskway.NewRegistry()
	runs.serve(taskway.NewAgents(), registry, sup.post, recordsRuns{}, time.Now, quietLogger())
	registry.Ordered(token, taskway.Run{Generation: 7})
	key := strings.Repeat("k", 43)
	runs.AgentStateTold(token, "", 3, shimwire.LauncherChild{Generation: 7, PID: 42, ProcessKey: key,
		Agent: &shimwire.LauncherAgent{Session: "ses-1", Conversation: "conv-1", Turn: "turn-1"}})
	wantMachineState(t, sup, m, supervise.StateWorking, "the open turn its launcher reported")
	if got := m.ProcessKey(); got != key {
		t.Errorf("the machine knows its process by the key %q, want %q, which the launcher told", got, key)
	}
	if got := sup.KeyHolders(key); !slices.Equal(got, []claim.Token{token}) {
		t.Errorf("the supervisor finds the claims %v by that key, want %s", got, token)
	}
	if got := sup.KeyHolders(strings.Repeat("x", 43)); len(got) != 0 {
		t.Errorf("the supervisor finds the claims %v by a key that no launcher told, want none", got)
	}
}

func wantMachineState(t *testing.T, sup *supervisor, m *supervise.Machine, want supervise.ClaimState, why string) {
	t.Helper()
	drained := make(chan struct{})
	sup.drained(m.Claim().Token, drained)
	testwait.Receive(t, "the claim's machine to take what its launcher told", drained)
	if got := m.Claim().State; got != want {
		t.Fatalf("the claim is %s after %s, want %s", got, why, want)
	}
}

type recordsRuns struct{ err error }

func (r recordsRuns) RecordTaskwayRun(context.Context, store.TaskwayRun, time.Time) error {
	return r.err
}

func TestARunIsNotOrderedWhenItsRecordIsNotWritten(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	registry := taskway.NewRegistry()
	unwritten := errors.New("the store did not take the run")
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		recordsRuns{err: unwritten}, time.Now, quietLogger())
	if err := runs.Ordered(t.Context(), token, "pod-1", 7, ""); !errors.Is(err, unwritten) {
		t.Fatalf("Ordered = %v, want the failed record", err)
	}
	if _, held := registry.AgentRun(token); held {
		t.Fatal("the registry holds a run whose record was not written")
	}
}

type readTaskwayRuns map[claim.Token]store.TaskwayRun

func (r readTaskwayRuns) TaskwayRuns(context.Context, []claim.Token) (map[claim.Token]store.TaskwayRun, error) {
	return r, nil
}

func TestTheBootHoldsEachRecordedRunOfARoleOfTheNewWay(t *testing.T) {
	t.Parallel()
	implementer := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	reviewer := mustClaimToken(t, "LEGION-208", claim.RoleReviewer)
	unrecorded := mustClaimToken(t, "LEGION-209", claim.RoleImplementer)
	podless := mustClaimToken(t, "LEGION-210", claim.RoleImplementer)
	newer := mustClaimToken(t, "LEGION-211", claim.RoleImplementer)
	inPane := mustClaimToken(t, "LEGION-212", claim.RoleImplementer)
	begun := claim.TaskLaunch{Issue: "LEGION-208", Task: "build", Attempt: "attempt-1", Launch: 1}
	recorded := readTaskwayRuns{
		implementer: {Claim: implementer, Generation: 7, Begun: begun},
		reviewer:    {Claim: reviewer, Generation: 4},
		podless:     {Claim: podless, Generation: 2},
		newer:       {Claim: newer, Generation: 5, Begun: begun},
		inPane:      {Claim: inPane, Generation: 5},
	}
	claims := []supervise.Claim{
		{Token: implementer, Role: claim.RoleImplementer, Generation: 7, Locator: agentPodLocator(implementer, 7)},
		{Token: reviewer, Role: claim.RoleReviewer, Generation: 4, Locator: agentPodLocator(reviewer, 4)},
		{Token: unrecorded, Role: claim.RoleImplementer, Generation: 3, Locator: agentPodLocator(unrecorded, 3)},
		{Token: podless, Role: claim.RoleImplementer, Generation: 2},
		{Token: newer, Role: claim.RoleImplementer, Generation: 6, Locator: agentPodLocator(newer, 6)},
		{Token: inPane, Role: claim.RoleImplementer, Generation: 5, Locator: &runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: inPane,
			Incarnation: "4242:77", Tmux: &runtime.TmuxLocator{Window: "@1", Pane: "%1", Generation: 5}}},
	}
	registry, runs := taskway.NewRegistry(), newTaskwayRuns()
	if err := restoreAgentRuns(t.Context(), recorded, claims, registry, runs); err != nil {
		t.Fatal(err)
	}
	if want := (map[claim.Token]startedTask{implementer: {generation: 7, launch: begun}}); !maps.Equal(runs.started, want) {
		t.Errorf("after its boot the daemon knows the begun tasks %+v, want %+v", runs.started, want)
	}
	for _, tc := range []struct {
		name  string
		token claim.Token
		want  taskway.Run
		held  bool
	}{
		{name: "the implementer's recorded run", token: implementer, held: true,
			want: taskway.Run{Generation: 7, PodUID: "pod-uid-" + string(implementer)}},
		{name: "a recorded living run outside the setting", token: reviewer, held: true,
			want: taskway.Run{Generation: 4, PodUID: "pod-uid-" + string(reviewer)}},
		{name: "the recorded run of a launcher in a tmux pane", token: inPane, held: true,
			want: taskway.Run{Generation: 5, PodUID: string(inPane) + ".5"}},
		{name: "a claim with no record", token: unrecorded},
		{name: "a claim whose pod is gone", token: podless},
		{name: "a claim whose living run is newer than its record", token: newer},
	} {
		t.Run(tc.name, func(t *testing.T) {
			run, held := registry.AgentRun(tc.token)
			if held != tc.held || run != tc.want {
				t.Fatalf("the registry holds %+v (%v) for %s, want %+v (%v)", run, held, tc.token, tc.want, tc.held)
			}
		})
	}
}

type unreadableTaskwayRuns struct{ err error }

func (r unreadableTaskwayRuns) TaskwayRuns(context.Context, []claim.Token) (map[claim.Token]store.TaskwayRun, error) {
	return nil, r.err
}

func TestARecordedRunThatCannotBeReadStopsTheBoot(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	unread := errors.New("the store does not answer")
	err := restoreAgentRuns(t.Context(), unreadableTaskwayRuns{err: unread},
		[]supervise.Claim{{Token: token, Role: claim.RoleImplementer, Generation: 7, Locator: agentPodLocator(token, 7)}},
		taskway.NewRegistry(), newTaskwayRuns())
	if !errors.Is(err, unread) {
		t.Fatalf("restoreAgentRuns = %v, want the failed read", err)
	}
}

func TestARunOrderedWithAnAgentProgramIsHeldBeforeItStarts(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	registry := taskway.NewRegistry()
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, recordsRuns{}, time.Now, quietLogger())
	if _, held := registry.AgentRun(token); held {
		t.Fatal("the registry holds a run before any was ordered")
	}
	if err := runs.Ordered(t.Context(), token, "pod-1", 7, ""); err != nil {
		t.Fatal(err)
	}
	if run, held := registry.AgentRun(token); !held || run.Generation != 7 || run.PodUID != "pod-1" {
		t.Fatalf("the registry holds %+v (%v), want run 7 in pod-1", run, held)
	}
	runs.Forgot(token, false)
	if _, held := registry.AgentRun(token); held {
		t.Fatal("the registry holds the run of a claim that left this way")
	}
}

func TestADaemonThatServesNothingYetHoldsNoEnd(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	runs := newTaskwayRuns()
	ended := shimwire.LauncherTurnEnded{ID: "end-1", Generation: 7, Session: "ses-1",
		End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: "completed", At: time.Now().UTC()}}
	if err := runs.TurnEnded(t.Context(), token, "pod-7", ended); err == nil {
		t.Fatal("TurnEnded answered without an error while nothing saves ends: the launcher would drop an end nobody kept")
	}
}

type toldEvents struct {
	mu     sync.Mutex
	events map[claim.Token][]supervise.Event
	takes  bool
}

func newToldEvents(takes bool) *toldEvents {
	return &toldEvents{events: map[claim.Token][]supervise.Event{}, takes: takes}
}

func (e *toldEvents) post(token claim.Token, ev supervise.Event) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	if !e.takes {
		return false
	}
	e.events[token] = append(e.events[token], ev)
	return true
}

func (e *toldEvents) of(token claim.Token) []supervise.Event {
	e.mu.Lock()
	defer e.mu.Unlock()
	return slices.Clone(e.events[token])
}

func agentChild(generation uint64, turn string) shimwire.LauncherChild {
	return shimwire.LauncherChild{Generation: generation, PID: 42,
		Agent: &shimwire.LauncherAgent{Session: "ses-1", Conversation: "conv-1", Turn: turn}}
}

func TestOnlyTheEndOfATurnThatIsSettledIsToldToTheClaimsMachine(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change func(*shimwire.LauncherTurnEnd)
		told   bool
	}{
		"a turn that completed":        {told: true},
		"a turn that a person stopped": {change: func(e *shimwire.LauncherTurnEnd) { e.Reason = "stopped" }, told: true},
		"a turn that failed with no new try": {change: func(e *shimwire.LauncherTurnEnd) {
			e.Reason, e.Error = "failed", &shimwire.LauncherTurnError{Message: "the model refused"}
		}, told: true},
		"a turn that failed and gets a new try": {change: func(e *shimwire.LauncherTurnEnd) {
			e.Reason, e.Error, e.NextTry = "failed", &shimwire.LauncherTurnError{Message: "overloaded"}, time.Now().Add(time.Minute)
		}},
		"a turn that the end of its run cut off": {change: func(e *shimwire.LauncherTurnEnd) { e.Reason = "interrupted" }},
		"a turn that asked the model nothing":    {change: func(e *shimwire.LauncherTurnEnd) { e.Unasked = true }},
		"a compaction":                           {change: func(e *shimwire.LauncherTurnEnd) { e.Compaction = true }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			registry := taskway.NewRegistry()
			registry.Ordered(token, taskway.Run{Generation: 7, PodUID: "pod-1"})
			told := newToldEvents(true)
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), registry, told.post, recordsRuns{}, time.Now, quietLogger())
			ended := turnEnd(7, "ses-1", "turn-1", 1)
			if tc.change != nil {
				tc.change(&ended.End)
			}
			if err := runs.TurnEnded(t.Context(), token, "pod-1", ended); err != nil {
				t.Fatalf("the end of the turn = %v, want it saved and answered", err)
			}
			got := told.of(token)
			if !tc.told {
				if len(got) != 0 {
					t.Errorf("the machine was told %+v, want nothing of a turn that is not settled", got)
				}
				return
			}
			want := supervise.Event(supervise.StreamTurnEnd{Claim: token, Generation: 7, Saved: "turn-1"})
			if len(got) != 1 || got[0] != want {
				t.Errorf("the machine was told %+v, want only %+v", got, want)
			}
		})
	}
}

func TestOnlyARunTheDaemonOrderedThisWayWorksTheClaimsMachine(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		recorded *taskway.Run
		told     bool
	}{
		{name: "a run of the old way, whose shim tells the daemon itself", recorded: nil},
		{name: "a recorded run of an older generation", recorded: &taskway.Run{Generation: 6, PodUID: "pod-1"}},
		{name: "a recorded run in another pod", recorded: &taskway.Run{Generation: 7, PodUID: "pod-0"}},
		{name: "the run the daemon ordered this way", recorded: &taskway.Run{Generation: 7, PodUID: "pod-1"}, told: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
			registry := taskway.NewRegistry()
			if tc.recorded != nil {
				registry.Ordered(token, *tc.recorded)
			}
			told := newToldEvents(true)
			runs := newTaskwayRuns()
			runs.serve(taskway.NewAgents(), registry, told.post, recordsRuns{}, time.Now, quietLogger())
			runs.AgentStateTold(token, "pod-1", 3, agentChild(7, "turn-1"))
			switch events := told.of(token); {
			case tc.told && len(events) != 4:
				t.Fatalf("the machine was told %v, want the hello of the launcher, its session, its ready and the start of its turn", events)
			case !tc.told && len(events) != 0:
				t.Fatalf("the machine was told %v of a run the daemon did not order this way", events)
			}
		})
	}
}

func TestAStateToldBeforeTheMachinesAreThereIsToldAgainWhenThePumpStarts(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 7, PodUID: "pod-1"})
	agents := taskway.NewAgents()
	early := newToldEvents(false)
	runs := newTaskwayRuns()
	runs.serve(agents, registry, early.post, recordsRuns{}, time.Now, quietLogger())
	runs.AgentStateTold(token, "pod-1", 3, agentChild(7, "turn-1"))
	if events := early.of(token); len(events) != 0 {
		t.Fatalf("a machine that is not there yet took %v", events)
	}
	told := newToldEvents(true)
	runs.serve(agents, registry, told.post, recordsRuns{}, time.Now, quietLogger())
	runs.pumping()
	events := told.of(token)
	if len(events) != 4 {
		t.Fatalf("the machine was told %v when the pump started, want the hello of the launcher, its session, its ready and the start of its turn", events)
	}
	if _, ok := events[0].(supervise.StreamHello); !ok {
		t.Fatalf("the first event is %T, want the hello of the launcher", events[0])
	}
}

// A daemon that restarted after a turn ended knows of that turn's end only from what the launcher says.
func TestARestartedDaemonLearnsFromTheLaunchersStateThatAnEndIsNotSent(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 7, PodUID: "pod-1"})
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, newToldEvents(true).post, recordsRuns{}, time.Now, quietLogger())
	child := agentChild(7, "")
	runs.AgentStateTold(token, "pod-1", 3, child)
	if runs.owesTurnEnd(token, 7) {
		t.Fatal("a run whose launcher holds no end owes one")
	}
	child.Agent.EndsUnsent = true
	runs.AgentStateTold(token, "pod-1", 3, child)
	if !runs.owesTurnEnd(token, 7) {
		t.Fatal("a run whose launcher says it holds an end not sent owes nothing; its pod could go with the report")
	}
	child.Agent.EndsUnsent = false
	runs.AgentStateTold(token, "pod-1", 3, child)
	if runs.owesTurnEnd(token, 7) {
		t.Fatal("a run whose launcher sent its end still owes one")
	}
}

type keptTaskwayRuns map[claim.Token]store.TaskwayRun

func (r keptTaskwayRuns) RecordTaskwayRun(_ context.Context, run store.TaskwayRun, _ time.Time) error {
	r[run.Claim] = run
	return nil
}

func TestAStateKeptFromTheStartIsNotToldAfterANewerOne(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 7, PodUID: "pod-1"})
	told := newToldEvents(false)
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, told.post, keptTaskwayRuns{}, time.Now, quietLogger())
	runs.AgentStateTold(token, "pod-1", 3, agentChild(7, "turn-1"))
	told.mu.Lock()
	told.takes = true
	told.mu.Unlock()
	runs.AgentStateTold(token, "pod-1", 3, agentChild(7, ""))
	before := len(told.of(token))
	runs.pumping()
	if events := told.of(token); len(events) != before {
		t.Fatalf("the start told %v after the newer state, which had ended that turn", events[before:])
	}
}

func (recordsRuns) SaveTurnEnd(context.Context, claim.Token, shimwire.LauncherTurnEnded, time.Time) (bool, error) {
	return true, nil
}

func (keptTaskwayRuns) SaveTurnEnd(context.Context, claim.Token, shimwire.LauncherTurnEnded, time.Time) (bool, error) {
	return true, nil
}

func TestAClaimThatEndsOrLeavesTheNewWayIsForgottenAtItsDurableState(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	registry := taskway.NewRegistry()
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		recordsRuns{}, time.Now, quietLogger())
	w := &workflowRuntime{agentRuns: runs, agentProgramOf: agentPrograms(func(role claim.Role) bool { return role == claim.RoleImplementer }, onClaudeCode)}
	for _, tc := range []struct {
		name string
		role claim.Role
		over bool
		kept bool
	}{
		{name: "the claim ended", role: claim.RoleImplementer, over: true},
		{name: "a live process left the setting", role: claim.RoleReviewer, kept: true},
		{name: "a live claim is kept", role: claim.RoleImplementer, kept: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			registry.Ordered(token, taskway.Run{Generation: 7, PodUID: "pod-7"})
			c := supervise.Claim{Token: token, Role: tc.role, Generation: 7, Locator: agentPodLocator(token, 7), State: supervise.StateIdle, Over: tc.over}
			if tc.over {
				c.State, c.Locator = supervise.StateQueued, nil
			}
			w.claimDurableState(c, c.State)
			if _, held := registry.AgentRun(token); held != tc.kept {
				t.Fatalf("the registry keeps the claim %t, want %t", held, tc.kept)
			}
		})
	}
}
