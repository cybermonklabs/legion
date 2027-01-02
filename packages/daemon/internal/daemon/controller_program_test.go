package daemon

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// startSends records each message that the keeper gives Envoy, and answers each with the next of its errors.
type startSends struct {
	mu   sync.Mutex
	sent []notify.Message
	errs []error
	took chan struct{}
}

func newStartSends(errs ...error) *startSends {
	return &startSends{errs: errs, took: make(chan struct{}, 8)}
}

func (s *startSends) send(_ context.Context, message notify.Message) error {
	s.mu.Lock()
	s.sent = append(s.sent, message)
	var err error
	if len(s.errs) > 0 {
		err, s.errs = s.errs[0], s.errs[1:]
	}
	s.mu.Unlock()
	s.took <- struct{}{}
	return err
}

func (s *startSends) all() []notify.Message {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]notify.Message(nil), s.sent...)
}

// keptProgram is a kept controller whose launcher runs its agent program (byCommand) or its plugin, with the keeper's
// Envoy sender over sends.
func keptProgram(t *testing.T, byCommand bool, sends *startSends) (*controllerKeeper, *supervisor, *supervise.Machine) {
	t.Helper()
	k, sup, _, _ := keptController(t, supervise.Claim{State: supervise.StateReady, Session: "ses_controller"}, func(sup *supervisor) {
		sup.deps.TaskByCommand = func(supervise.Claim) bool { return byCommand }
	})
	k.sendStart = controllerStartSender(&workflowRuntime{outbox: &outbox{reportSender: sends.send}}, "legion")
	m, ok := sup.Machine(claim.ControllerToken("legion"))
	if !ok {
		t.Fatal("the supervisor holds no controller machine")
	}
	return k, sup, m
}

// A14 of the review of #21747: the supervisor delivers nothing to an agent program (supervise.ErrTaskByCommand), so
// the keeper gives the controller's program its start message in its session over Envoy, as the daemon's session,
// with one idempotency key for the generation; the controller's plugin still takes it as a delivery.
//
// Control (run first): a ready that does not take the Envoy way for a program asks the supervisor to deliver it,
// which refuses; Envoy gets nothing, and the case fails.
func TestTheKeeperGivesTheControllersProgramItsStartMessageOverEnvoy(t *testing.T) {
	t.Parallel()
	t.Run("program", func(t *testing.T) {
		t.Parallel()
		sends := newStartSends()
		k, _, m := keptProgram(t, true, sends)
		held := m.Claim()
		k.ready(held)
		testwait.ReceiveWithin(t, 20*time.Second, "the start message over Envoy", "the keeper sends it at once", sends.took)
		want := notify.Message{Target: "ses_controller", SourceSession: dispatch.DaemonSession("legion"), Text: ControllerStartMessage,
			IdempotencyKey: fmt.Sprintf("controller-start:%s:%d", held.Token, held.Generation), LiveOnly: true}
		if got := sends.all(); len(got) != 1 || got[0] != want {
			t.Fatalf("Envoy got %+v, want the one message %+v", got, want)
		}
		if pending := m.Claim().Pending; pending != nil {
			t.Errorf("the controller's claim holds the delivery %+v, want none: a program takes nothing from the supervisor", pending)
		}
	})
	t.Run("plugin", func(t *testing.T) {
		t.Parallel()
		sends := newStartSends()
		k, sup, m := keptProgram(t, false, sends)
		conn := fake.NewConn()
		sup.deps.Conns.(*fake.Conns).Register(claim.ControllerToken("legion"), conn)
		k.ready(m.Claim())
		testwait.Returns(t, "the controller's machine's decisions in flight to end", m.Wait)
		if prompts := conn.Prompts(); len(prompts) != 1 || !strings.HasSuffix(prompts[0].Message, ControllerStartMessage) {
			t.Fatalf("the controller's plugin was prompted %+v, want the start message once", prompts)
		}
		if got := sends.all(); len(got) != 0 {
			t.Errorf("Envoy got %+v, want nothing for a plugin", got)
		}
	})
}

// A start message that Envoy does not take goes again, with the same idempotency key, until Envoy takes it; once the
// claim leaves the ready of that generation, it goes no more.
//
// Controls (run first): a keeper that sends once takes no second try, and the first case fails; one that does not
// read the claim again before a try sends to the generation that ended, and the second case fails.
func TestTheControllersStartMessageGoesAgainUntilEnvoyTakesIt(t *testing.T) {
	t.Parallel()
	t.Run("Envoy takes the second", func(t *testing.T) {
		t.Parallel()
		sends := newStartSends(errors.New("Envoy is not reachable"))
		k, _, m := keptProgram(t, true, sends)
		k.ready(m.Claim())
		for range 2 {
			testwait.ReceiveWithin(t, 30*time.Second, "a try of the start message", "the second try comes after "+controllerStartRetry.String(), sends.took)
		}
		got := sends.all()
		if len(got) != 2 || got[0] != got[1] {
			t.Fatalf("Envoy got %+v, want the same message twice", got)
		}
	})
	t.Run("the claim leaves the ready", func(t *testing.T) {
		t.Parallel()
		sends := newStartSends(errors.New("Envoy is not reachable"))
		k, sup, m := keptProgram(t, true, sends)
		held := m.Claim()
		k.ready(held)
		testwait.ReceiveWithin(t, 20*time.Second, "the first try of the start message", "the keeper sends it at once", sends.took)
		// The next try waits at least half of controllerStartRetry (backoff.Wait), so the claim leaves the ready before it.
		controllerDies(t, sup, false)
		if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
			c := m.Claim()
			return c.Generation != held.Generation || !supervise.SaidReady(c.State)
		}) {
			t.Fatal("the controller did not leave the ready of its generation, so the case proves nothing: UNKNOWN")
		}
		time.Sleep(controllerStartRetry + 2*time.Second)
		if got := sends.all(); len(got) != 1 {
			t.Errorf("Envoy got %d tries, want the one before the claim left the ready", len(got))
		}
	})
}

// The ready of the controller's agent program goes to the keeper of the controller, which the API's boot sets after
// the agent runs: a ready that comes before it waits for it, and goes to it once. An issue agent's ready goes to the
// workflow.
//
// Controls (run first): an agentReady that gives every ready to the workflow (claimReady) leaves the keeper without
// the controller's; a set that drops a ready that came before it leaves the keeper without it. Each fails its case.
func TestTheReadyOfTheControllersProgramGoesToItsKeeper(t *testing.T) {
	t.Parallel()
	controller := supervise.Claim{Token: claim.ControllerToken("legion"), Role: claim.RoleController, Generation: 4, Session: "ses_controller"}
	for _, early := range []bool{false, true} {
		t.Run(map[bool]string{false: "after the keeper", true: "before the keeper"}[early], func(t *testing.T) {
			t.Parallel()
			w := &workflowRuntime{}
			var got []supervise.Claim
			keeper := func(c supervise.Claim) { got = append(got, c) }
			if !early {
				w.controllerReady.set(keeper)
			}
			w.agentReady(controller)
			if early {
				if len(got) != 0 {
					t.Fatalf("the keeper got %+v before it was set", got)
				}
				w.controllerReady.set(keeper)
			}
			if len(got) != 1 || got[0].Token != controller.Token || got[0].Generation != controller.Generation {
				t.Fatalf("the keeper got %+v, want the controller's ready once", got)
			}
			tester, err := claim.AgentToken("legion", "LEGION-9", "tester")
			if err != nil {
				t.Fatal(err)
			}
			w.agentReady(supervise.Claim{Token: tester, Role: claim.RoleTester, Issue: "LEGION-9", Generation: 1})
			if len(got) != 1 {
				t.Errorf("the keeper got %+v, want no ready of an issue agent", got)
			}
		})
	}
}

// A14 of the review of #21747: the quiet decision takes a report of the controller's ordered agent run under its key,
// the controller's claim token, as it takes an issue agent's under its issue: the quiet timer of that key runs; a run
// of another generation than the ordered one holds the controller awake.
//
// Control (run first): a key of the controller's claim read as an issue's (runtime.QuietKey giving token.Issue())
// names no actor, the timer never runs, and the case fails.
func TestTheQuietDecisionTakesTheControllersOrderedRunUnderItsClaimToken(t *testing.T) {
	t.Parallel()
	token := claim.ControllerToken("legion")
	runs := &taskwayRuns{runs: taskway.NewRegistry()}
	runs.runs.Ordered(token, taskway.Run{Generation: 3, PodUID: "pod-controller"})
	d := quiet.New(quiet.Config{Sleeper: fake.NewRuntime(), Timers: &quiettest.ManualTimers{}, Log: quietLogger()})
	t.Cleanup(d.Close)
	if err := d.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	runs.setQuiet(d, nil)
	child := shimwire.LauncherChild{Generation: 3, PID: 40, Agent: &shimwire.LauncherAgent{Session: "ses_controller", Conversation: "conv"}}
	runs.quietTold(token, "pod-controller", 1, child)
	if !d.Armed(string(token)) {
		t.Fatalf("after the report of the controller's ordered run the quiet timer of %s does not run, want it armed", token)
	}
	other := child
	other.Generation = 2
	runs.quietTold(token, "pod-controller", 2, other)
	if d.Armed(string(token)) {
		t.Error("the quiet timer of the controller runs after its launcher reported a run the daemon did not order, want it stopped")
	}
}
