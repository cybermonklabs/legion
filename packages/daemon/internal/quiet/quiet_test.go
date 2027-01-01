package quiet_test

import (
	"context"
	"errors"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const issueKey = "LEGION-501"

// rig is a quiet decision over the pod runtime's fake, with the agents' launchers and the timers played.
type rig struct {
	t         *testing.T
	rt        *fake.Runtime
	launchers *quiettest.Launchers
	timers    *quiettest.ManualTimers
	d         *quiet.Decider

	mu   sync.Mutex
	hold string
}

func newRig(t *testing.T) *rig {
	t.Helper()
	g := &rig{t: t, rt: fake.NewRuntime(), launchers: &quiettest.Launchers{}, timers: &quiettest.ManualTimers{}}
	g.start()
	return g
}

// start starts a decision, as a daemon does at its boot, over the same runtime and launchers.
func (g *rig) start() {
	ids := 0
	g.d = quiet.New(quiet.Config{Sleeper: g.rt, Admit: g.launchers, Timers: g.timers, Hold: g.holds,
		NewID: func() string { ids++; return "transition-" + string(rune('0'+ids)) }})
	g.t.Cleanup(g.d.Close)
}

func (g *rig) holds(string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hold
}

func (g *rig) setHold(hold string) {
	g.mu.Lock()
	g.hold = hold
	g.mu.Unlock()
	g.d.HoldChanged(issueKey)
}

func agentOf(t *testing.T, slot claim.Agent) quiet.Agent {
	t.Helper()
	token, err := claim.AgentToken("legion", issueKey, slot)
	if err != nil {
		t.Fatal(err)
	}
	return quiet.Agent{Token: token, PodUID: "pod-501", Generation: 3}
}

func (g *rig) report(agent quiet.Agent, busy bool) {
	g.d.Told(quiet.Report{Agent: agent, Busy: busy, Admits: true})
	g.d.Wait()
}

// pass moves the clock by d, and waits for what the timers started.
func (g *rig) pass(d time.Duration) {
	g.timers.Advance(d)
	g.d.Wait()
}

func (g *rig) wantAsleep(asleep bool, when string) {
	g.t.Helper()
	if got := g.rt.IssueAsleep(issueKey); got != asleep {
		g.t.Fatalf("%s: the pod sleeps = %t, want %t (calls %q, orders %q)", when, got, asleep, g.rt.Methods(), g.launchers.Orders())
	}
}

func (g *rig) wantGates(when string, agents ...quiet.Agent) {
	g.t.Helper()
	for _, agent := range agents {
		if status := g.launchers.Status(agent.Token); status.Closed || status.Released {
			g.t.Errorf("%s: the gate of %s is %+v, want open with its roles held", when, agent.Token, status)
		}
	}
}

func ops(orders []quiettest.Order) []string {
	out := make([]string, len(orders))
	for i, order := range orders {
		out[i] = order.String()
	}
	return out
}

func TestAQuietIssueSleepsAfterTheQuietPeriodAndNotBefore(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester, reviewer := agentOf(t, "tester"), agentOf(t, "reviewer")
	g.report(tester, false)
	g.report(reviewer, false)
	g.pass(quiet.Period - time.Second)
	g.wantAsleep(false, "a second before the quiet period ends")
	if orders := g.launchers.Orders(); len(orders) != 0 {
		t.Fatalf("the launchers got %q before the quiet period ended", ops(orders))
	}
	g.pass(time.Second)
	g.wantAsleep(true, "after the quiet period")
	want := []string{
		string(reviewer.Token) + " close", string(tester.Token) + " close",
		string(reviewer.Token) + " release", string(tester.Token) + " release",
		string(reviewer.Token) + " status", string(tester.Token) + " status",
	}
	if got := ops(g.launchers.Orders()); !slices.Equal(got, want) {
		t.Errorf("the launchers got %q, want %q: close, release and status, each for every agent before the next", got, want)
	}
	if got := g.rt.Methods(); !slices.Equal(got, []string{"RecordIssueSleep", "SleepIssue"}) {
		t.Errorf("the runtime was called %q, want the record of the transition and then the sleep", got)
	}
	if got := g.d.Phase(issueKey); got != "asleep" {
		t.Errorf("the issue is %s, want asleep", got)
	}
	if armed := g.timers.Armed(); armed != 0 {
		t.Errorf("%d timers run for an issue that sleeps, want none", armed)
	}
}

// Each report of work stops the timer, and the quiet period starts again at the next report of none. No timer
// runs while the issue is not quiet, so nothing scans it.
func TestWorkStopsTheTimerAndTheQuietPeriodStartsAgainAfterIt(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.report(tester, false)
	g.pass(5 * time.Minute)
	g.report(tester, true)
	if g.d.Armed(issueKey) || g.timers.Armed() != 0 {
		t.Fatal("a timer runs while the agent is in a turn")
	}
	g.pass(time.Hour)
	g.wantAsleep(false, "an hour into a turn")
	g.report(tester, false)
	g.pass(quiet.Period - time.Second)
	g.wantAsleep(false, "a second before the quiet period after the turn ends")
	g.report(tester, false)
	g.pass(time.Second)
	g.wantAsleep(true, "the quiet period after the turn")
}

// Each hold that the launcher counts keeps the issue awake while it stands: the close finds it, and the suspend is
// called off, the gate opens again and the issue is recorded awake. The decision tries once more after the quiet
// period; the issue goes to sleep after the hold ends.
//
// Control (run first): a decision that ignores the hold's field of the status puts the issue to sleep while it
// stands, and the case fails.
func TestEachHoldThatTheLauncherCountsKeepsTheIssueAwakeUntilItEnds(t *testing.T) {
	t.Parallel()
	for name, set := range map[string]func(*shimwire.LauncherAdmissionStatus, bool){
		"a saved report still to send":    func(s *shimwire.LauncherAdmissionStatus, on bool) { s.ReportsUnsent = on },
		"the end of a turn still to send": func(s *shimwire.LauncherAdmissionStatus, on bool) { s.EndsUnsent = on },
		"a declared wait still to send":   func(s *shimwire.LauncherAdmissionStatus, on bool) { s.WaitsUnsent = on },
		"a turn":                          func(s *shimwire.LauncherAdmissionStatus, on bool) { s.TurnOpen = on },
		"a background job":                func(s *shimwire.LauncherAdmissionStatus, on bool) { s.JobsRunning = on },
		"a job's result":                  func(s *shimwire.LauncherAdmissionStatus, on bool) { s.ResultWaiting = on },
		"owed work":                       func(s *shimwire.LauncherAdmissionStatus, on bool) { s.WorkOwed = on },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester, reviewer := agentOf(t, "tester"), agentOf(t, "reviewer")
			g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { set(s, true) })
			g.report(tester, false)
			g.report(reviewer, false)
			for try := range 3 {
				g.pass(quiet.Period)
				g.wantAsleep(false, "while the hold stands")
				g.wantGates("after the suspend was called off", tester, reviewer)
				if try == 0 && len(g.rt.CallsOf("MarkIssueAwake")) != 1 {
					t.Fatalf("the runtime was called %q, want the record that the issue runs after the suspend was called off", g.rt.Methods())
				}
			}
			if tries := len(g.rt.CallsOf("RecordIssueSleep")); tries != 2 {
				t.Errorf("the decision tried %d times while the hold stood and nothing else came, want twice: once, and once more", tries)
			}
			if slices.Contains(ops(g.launchers.Orders()), string(tester.Token)+" release") {
				t.Error("the agent with the hold was released")
			}
			g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { set(s, false) })
			g.report(tester, false)
			g.pass(quiet.Period)
			g.wantAsleep(true, "the quiet period after the hold ended")
		})
	}
}

// A hold beside the agents' reports, such as an agent that waits for its own job, arms no timer while it stands,
// and its end arms one.
func TestAHoldBesideTheReportsArmsNoTimerWhileItStands(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.setHold("an agent waits for its own job")
	g.report(tester, false)
	if g.timers.Armed() != 0 {
		t.Fatal("a timer runs while the hold stands")
	}
	g.pass(3 * quiet.Period)
	g.wantAsleep(false, "through the quiet period and after it, with the hold")
	g.setHold("")
	g.pass(quiet.Period)
	g.wantAsleep(true, "the quiet period after the hold ended")
}

// A wake during the release is kept for later and calls the suspend off: the agent takes the message.
//
// Control (run first): a decision that acknowledges a wake during the transition and does nothing with it puts
// the issue to sleep, with the agent's message unread, and the case fails.
func TestAWakeDuringTheReleaseCallsTheSuspendOff(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	var woke error
	g.launchers.OnOrder(func(order quiettest.Order) {
		if order.Op == shimwire.AdmissionOpRelease {
			woke = g.d.Wake(context.Background(), issueKey)
		}
	})
	g.report(tester, false)
	g.pass(quiet.Period)
	if !errors.Is(woke, quiet.ErrInTransition) {
		t.Fatalf("a wake during the release answered %v, want ErrInTransition, so that it stays unacknowledged", woke)
	}
	g.wantAsleep(false, "after a wake during the release")
	g.wantGates("after a wake during the release", tester)
	g.launchers.OnOrder(nil)
	if err := g.d.Wake(context.Background(), issueKey); err != nil {
		t.Fatalf("the wake that comes again answered %v, want it acknowledged", err)
	}
	if calls := g.rt.CallsOf("WakeIssue"); len(calls) != 0 {
		t.Errorf("the runtime was asked to wake an issue that did not sleep")
	}
}

// A wake while the issue goes to sleep is applied after it: the issue wakes at once.
func TestAWakeWhileTheIssueGoesToSleepWakesItAfterward(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	var woke error
	g.rt.HoldSleepIssue(func(string) { woke = g.d.Wake(context.Background(), issueKey) })
	g.report(tester, false)
	g.pass(quiet.Period)
	if !errors.Is(woke, quiet.ErrInTransition) {
		t.Fatalf("a wake while the issue went to sleep answered %v, want ErrInTransition", woke)
	}
	g.wantAsleep(false, "after a wake that came while the issue went to sleep")
	if calls := g.rt.CallsOf("WakeIssue"); len(calls) != 1 {
		t.Fatalf("the runtime was called %q, want one wake after the sleep", g.rt.Methods())
	}
	g.wantGates("after the wake", tester)
	if err := g.d.Wake(context.Background(), issueKey); err != nil {
		t.Fatalf("the wake that comes again answered %v, want it acknowledged", err)
	}
}

// A wake of an issue that sleeps records the resume before it answers, opens each agent's gate, and the issue
// goes to sleep again after another quiet period.
func TestAWakeResumesAnIssueThatSleeps(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.report(tester, false)
	g.pass(quiet.Period)
	g.wantAsleep(true, "after the quiet period")
	if err := g.d.Wake(context.Background(), issueKey); err != nil {
		t.Fatal(err)
	}
	g.d.Wait()
	g.wantAsleep(false, "after the wake")
	g.wantGates("after the wake", tester)
	if got := ops(g.launchers.Orders()); got[len(got)-1] != string(tester.Token)+" open" {
		t.Errorf("the launchers got %q, want an open at the end", got)
	}
	g.pass(quiet.Period)
	g.wantAsleep(true, "a quiet period after the wake")
}

// A daemon that starts again loses its timers: the launchers report again when they reconnect, and each report
// arms the issue's timer, so an issue that was quiet before the restart still goes to sleep after it.
//
// Control (run first): a decision that arms a timer only when an agent's report turns from work to none never
// arms one after the restart, and the case fails.
func TestAnIssueQuietBeforeARestartStillSleepsAfterIt(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.report(tester, false)
	g.pass(quiet.Period / 2)
	g.d.Close()
	g.start()
	if err := g.d.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.report(tester, false)
	if armed := g.timers.Armed(); armed != 1 {
		t.Fatalf("%d timers run after the restart, want the one of the issue", armed)
	}
	g.pass(quiet.Period)
	g.wantAsleep(true, "a quiet period after the restart")
}

// A transition that the daemon recorded and did not end is called off at the next boot: the issue is woken, and
// each agent's gate opens at its next report.
//
// Control (run first): a boot that leaves such a transition leaves the agent's gate closed and its roles given
// back, and the case fails.
func TestABootEndsATransitionThatDidNotEnd(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Transition: "transition-0"})
	g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.Closed, s.Released = true, true })
	if err := g.d.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.d.Wait()
	if got := g.rt.IssueTransition(issueKey); got != "" {
		t.Errorf("the transition %q stands after the boot", got)
	}
	g.report(tester, false)
	g.wantGates("the agent's first report after the boot", tester)
	g.pass(quiet.Period)
	g.wantAsleep(true, "a quiet period after the boot")
}

// An issue recorded asleep at the boot stays asleep until a wake, which resumes it.
func TestABootKeepsAnIssueThatSleeps(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Asleep: true})
	if err := g.d.Boot(context.Background()); err != nil {
		t.Fatal(err)
	}
	g.pass(quiet.Period)
	g.wantAsleep(true, "after the boot")
	if err := g.d.Wake(context.Background(), issueKey); err != nil {
		t.Fatal(err)
	}
	g.wantAsleep(false, "after the wake")
}

// The suspend is called off when a step fails: a release that an agent's launcher does not confirm, a runtime that
// refuses the sleep, or an agent whose launcher takes no admission order.
func TestAStepThatFailsCallsTheSuspendOff(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]func(*rig, quiet.Agent){
		"a release that is not confirmed": func(g *rig, a quiet.Agent) {
			g.launchers.Fail(a.Token, shimwire.AdmissionOpRelease, &shimwire.LauncherOrderError{Code: shimwire.OrderNotKnown, Message: "did not confirm"})
		},
		"a sleep that the runtime refuses": func(g *rig, _ quiet.Agent) { g.rt.FailSleepIssue(errors.New("no")) },
		"a launcher without admission": func(g *rig, a quiet.Agent) {
			g.launchers.Fail(a.Token, shimwire.AdmissionOpClose, runtime.ErrOrderNotTaken)
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester := agentOf(t, "tester")
			tc(g, tester)
			g.report(tester, false)
			g.pass(quiet.Period)
			g.wantAsleep(false, "after the step failed")
			g.wantGates("after the step failed", tester)
			if got := g.d.Phase(issueKey); got != "awake" {
				t.Errorf("the issue is %s, want awake", got)
			}
		})
	}
}

// An agent that no launcher runs as an agent run cannot close its admission, so its issue never sleeps.
func TestAnAgentWithoutAdmissionKeepsItsIssueAwake(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	g.d.Told(quiet.Report{Agent: agentOf(t, "tester"), Admits: false})
	g.d.Told(quiet.Report{Agent: agentOf(t, "reviewer"), Admits: true})
	g.pass(3 * quiet.Period)
	g.wantAsleep(false, "with an agent that takes no admission order")
	if g.timers.Armed() != 0 {
		t.Error("a timer runs for an issue that cannot sleep")
	}
}
