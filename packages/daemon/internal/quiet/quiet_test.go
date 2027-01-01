package quiet_test

import (
	"context"
	"errors"
	"fmt"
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
	// unbooted leaves the decision without its boot; leaky makes its timers fire even when they were stopped.
	unbooted, leaky bool

	mu          sync.Mutex
	hold, fence string
}

// newRig starts a decision over an issue with a pod, after before, and boots it unless before says not to.
func newRig(t *testing.T, before ...func(*rig)) *rig {
	t.Helper()
	g := &rig{t: t, rt: fake.NewRuntime(), launchers: &quiettest.Launchers{}, timers: &quiettest.ManualTimers{}}
	g.rt.ScriptIssuePod(issueKey, "pod-501")
	for _, f := range before {
		f(g)
	}
	g.start()
	if !g.unbooted {
		g.boot()
	}
	return g
}

// start starts a decision, as a daemon does at its boot, over the same runtime and launchers.
func (g *rig) start() {
	ids := 0
	var timers quiet.Timers = g.timers
	if g.leaky {
		timers = leakyTimers{g.timers}
	}
	g.d = quiet.New(quiet.Config{Sleeper: g.rt, Admit: g.launchers, Timers: timers, Hold: g.holds, Fence: g.fences, Now: g.timers.Now,
		NewID: func() string { ids++; return "transition-" + string(rune('0'+ids)) }})
	g.t.Cleanup(g.d.Close)
}

// boot reads what the runtime recorded, as the daemon does before it takes wakes.
func (g *rig) boot() {
	g.t.Helper()
	if err := g.d.Boot(context.Background()); err != nil {
		g.t.Fatal(err)
	}
	g.d.Wait()
}

// leakyTimers fire each timer at its time even after it was stopped, as a timer does whose callback already waits for
// the decision's lock when it is stopped.
type leakyTimers struct{ *quiettest.ManualTimers }

func (l leakyTimers) AfterFunc(d time.Duration, f func()) func() bool {
	l.ManualTimers.AfterFunc(d, f)
	return func() bool { return true }
}

func (g *rig) holds(string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.hold
}

func (g *rig) fences(string, []quiet.Agent) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.fence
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
	got, known := g.rt.IssueAsleep(issueKey)
	if !known {
		g.t.Fatalf("%s: the fake runtime has no pod of %s, so whether it sleeps is UNKNOWN", when, issueKey)
	}
	if got != asleep {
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
	if got := g.rt.Methods(); !slices.Equal(got, []string{"RecordIssueSleep", "SleepIssue", "SuspendPod"}) {
		t.Errorf("the runtime was called %q, want the record of the transition, the sleep, and the suspend of the pod", got)
	}
	if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 1 || calls[0].PodUID != "pod-501" {
		t.Errorf("the runtime suspended %+v, want the pod pod-501 of the agents", calls)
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
		"a wait for the agent's own job":  func(s *shimwire.LauncherAdmissionStatus, on bool) { s.OwnJobWait = on },
		"work of the launcher's own": func(s *shimwire.LauncherAdmissionStatus, on bool) {
			s.LauncherWork = map[bool]string{true: "the role command codegraph-warm runs"}[on]
		},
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
	g.rt.HoldSuspend(func(string) { woke = g.d.Wake(context.Background(), issueKey) })
	g.report(tester, false)
	g.pass(quiet.Period)
	if !errors.Is(woke, quiet.ErrInTransition) {
		t.Fatalf("a wake while the issue went to sleep answered %v, want ErrInTransition", woke)
	}
	if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 1 {
		t.Fatalf("the runtime was called %q, want the pod suspended once: the wake came during its suspend", g.rt.Methods())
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
	tester := agentOf(t, "tester")
	g := newRig(t, func(g *rig) {
		g.rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Transition: "transition-0"})
		g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.Closed, s.Released = true, true })
	})
	if got := g.rt.IssueTransition(issueKey); got != "" {
		t.Errorf("the transition %q stands after the boot", got)
	}
	if got := g.rt.CallsOf("WakeIssue"); len(got) != 1 {
		t.Errorf("the runtime was called %q, want one resume: the pod may sleep, so no record alone ends the transition", g.rt.Methods())
	}
	g.report(tester, false)
	g.wantGates("the agent's first report after the boot", tester)
	g.pass(quiet.Period)
	g.wantAsleep(true, "a quiet period after the boot")
}

// An issue recorded asleep at the boot stays asleep until a wake, which resumes it.
func TestABootKeepsAnIssueThatSleeps(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(g *rig) { g.rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Asleep: true}) })
	g.pass(quiet.Period)
	g.wantAsleep(true, "after the boot")
	if err := g.d.Wake(context.Background(), issueKey); err != nil {
		t.Fatal(err)
	}
	g.wantAsleep(false, "after the wake")
}

// The suspend is called off when a step fails: a release that an agent's launcher does not confirm, a runtime that
// refuses the sleep, an agent whose launcher takes no admission order, or a last status that does not say that the
// gate is closed and the roles given back.
//
// Control (run first): a decision that reads only the gate in the last status puts the issue to sleep with roles that
// were never given back, and the last case fails.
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
		"a status without the release": func(g *rig, a quiet.Agent) {
			g.launchers.OnOrder(func(order quiettest.Order) {
				if order.Op == shimwire.AdmissionOpStatus {
					g.launchers.Set(a.Token, func(s *shimwire.LauncherAdmissionStatus) { s.Released = false })
				}
			})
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

// A suspend whose answer was lost does not count as a refusal: the pod may sleep, so the decision wakes it, and the
// issue counts as awake only once the runtime confirms the resume. A resume that fails is tried again after a wait,
// and a wake meanwhile is not acknowledged.
//
// Controls (run first): a decision that takes any error of the sleep for a refusal records the issue awake with no
// resume; one that does not try a failed resume again leaves the issue waking; each fails the case.
func TestASuspendWhoseAnswerWasLostIsWokenBeforeItCountsAsAwake(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.rt.FailSleepIssueUnanswered(true)
	g.rt.FailWakeIssue(errors.New("the resume got no answer"))
	g.report(tester, false)
	g.pass(quiet.Period)
	if got := g.d.Phase(issueKey); got != "waking" {
		t.Fatalf("the issue is %s after a suspend whose answer was lost and a resume that failed, want waking (calls %q)", got, g.rt.Methods())
	}
	if err := g.d.Wake(context.Background(), issueKey); !errors.Is(err, quiet.ErrInTransition) {
		t.Errorf("a wake while the resume waits to go again answered %v, want ErrInTransition, so that it is not acknowledged", err)
	}
	g.rt.FailWakeIssue(nil)
	g.pass(30 * time.Second)
	if got := len(g.rt.CallsOf("WakeIssue")); got != 2 {
		t.Fatalf("the runtime got %d wakes, want the one that failed and the one after the wait (calls %q)", got, g.rt.Methods())
	}
	if got := g.d.Phase(issueKey); got != "awake" {
		t.Fatalf("the issue is %s once the resume was confirmed, want awake", got)
	}
	g.wantAsleep(false, "after the confirmed resume")
	g.wantGates("after the confirmed resume", tester)
	if calls := g.rt.CallsOf("MarkIssueAwake"); len(calls) != 0 {
		t.Errorf("the runtime was called %q, want no record that the issue runs without a resume", g.rt.Methods())
	}
}

// Until Boot has read what the runtime recorded, the decision acknowledges no wake and arms no timer, so the wake of
// an issue recorded asleep is never taken for the wake of an awake one. A boot whose read fails lets nothing in; the
// next one does.
//
// Controls (run first): a decision that answers wakes before the read acknowledges the wake of an issue that sleeps;
// one that arms timers before it runs a quiet period of an issue it knows nothing of; each fails the case.
func TestNothingIsDecidedBeforeTheBootHasReadTheSleeps(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(g *rig) {
		g.rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Asleep: true})
		g.unbooted = true
	})
	other := agentIn(t, "LEGION-502", "tester")
	if err := g.d.Wake(context.Background(), issueKey); !errors.Is(err, quiet.ErrNotRead) {
		t.Fatalf("a wake before the boot answered %v, want ErrNotRead", err)
	}
	g.d.Told(quiet.Report{Agent: other, Admits: true})
	if armed := g.timers.Armed(); armed != 0 {
		t.Fatalf("%d timers run before the boot, want none", armed)
	}
	g.rt.FailIssueSleeps(errors.New("the store does not answer"))
	if err := g.d.Boot(context.Background()); err == nil {
		t.Fatal("a boot whose read failed answered nil")
	}
	if err := g.d.Wake(context.Background(), issueKey); !errors.Is(err, quiet.ErrNotRead) {
		t.Fatalf("a wake after a boot whose read failed answered %v, want ErrNotRead", err)
	}
	g.rt.FailIssueSleeps(nil)
	g.boot()
	if armed := g.timers.Armed(); armed != 1 {
		t.Errorf("%d timers run after the boot, want the quiet period of LEGION-502", armed)
	}
	if err := g.d.Wake(context.Background(), issueKey); err != nil {
		t.Fatalf("the wake after the boot: %v", err)
	}
	if calls := g.rt.CallsOf("WakeIssue"); len(calls) != 1 {
		t.Errorf("the runtime was called %q, want one resume of the issue recorded asleep", g.rt.Methods())
	}
	g.wantAsleep(false, "after the wake")
}

// An issue that a boot finds asleep has no agents known when a wake resumes it. Each agent owes an open all the same:
// it gets one at its first report, and an open that fails goes again after a wait. No quiet period runs while an
// agent owes an open.
//
// Control (run first): a resume that owes opens only to the agents it knows opens none, the agent's gate stays
// closed with its roles given back, and the case fails.
func TestEachAgentGetsAnOpenAfterAResumeThatDidNotKnowIt(t *testing.T) {
	t.Parallel()
	tester := agentOf(t, "tester")
	g := newRig(t, func(g *rig) {
		g.rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Asleep: true})
		g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.Closed, s.Released = true, true })
	})
	if err := g.d.Wake(context.Background(), issueKey); err != nil {
		t.Fatal(err)
	}
	g.d.Wait()
	g.launchers.Fail(tester.Token, shimwire.AdmissionOpOpen, errors.New("the launcher does not answer yet"))
	g.report(tester, false)
	if g.d.Armed(issueKey) {
		t.Error("the quiet period runs while the agent owes an open")
	}
	g.launchers.Fail(tester.Token, shimwire.AdmissionOpOpen, nil)
	g.pass(30 * time.Second)
	g.wantGates("after the open went again", tester)
	if !g.d.Armed(issueKey) {
		t.Error("no quiet period runs after the open was confirmed")
	}
}

// A change of the issue's agents during the transition calls the suspend off before the runtime's call: a new agent,
// a new run of an agent, an agent that ends, a launcher that runs an agent the reports have not brought, or a pod to
// suspend that is not the one the agents run in.
//
// Controls (run first): a decision that takes a report of an agent not in the transition for one of no work, one that
// ignores an end during the transition, one that does not ask the launchers' fence, and one that does not compare the
// pod, each suspends the pod, and its case fails.
func TestAChangeOfTheAgentsDuringTheTransitionCallsTheSuspendOff(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		before, during func(*rig, quiet.Agent)
	}{
		"a new agent": {during: func(g *rig, _ quiet.Agent) {
			g.d.Told(quiet.Report{Agent: agentOf(t, "reviewer"), Admits: true})
		}},
		"a new run of the agent": {during: func(g *rig, a quiet.Agent) {
			a.Generation++
			g.d.Told(quiet.Report{Agent: a, Admits: true})
		}},
		"an agent that ends": {during: func(g *rig, a quiet.Agent) { g.d.Gone(a) }},
		"a launcher the reports have not brought": {before: func(g *rig, _ quiet.Agent) {
			g.mu.Lock()
			g.fence = "a launcher of LEGION-501 runs LEGION-501/reviewer, which has not reported"
			g.mu.Unlock()
		}},
		"another pod": {before: func(g *rig, _ quiet.Agent) { g.rt.ScriptIssuePod(issueKey, "pod-502") }},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester := agentOf(t, "tester")
			if tc.before != nil {
				tc.before(g, tester)
			}
			if tc.during != nil {
				g.launchers.OnOrder(func(order quiettest.Order) {
					if order.Op == shimwire.AdmissionOpRelease {
						tc.during(g, tester)
					}
				})
			}
			g.report(tester, false)
			g.pass(quiet.Period)
			if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 0 {
				t.Fatalf("the runtime suspended %+v after the agents changed, want no suspend (calls %q)", calls, g.rt.Methods())
			}
			if len(g.rt.CallsOf("SleepIssue")) != 1 {
				t.Fatalf("the runtime was called %q, want the sleep asked for once, so that its last check ran", g.rt.Methods())
			}
			if got := g.d.Phase(issueKey); got != "awake" {
				t.Errorf("the issue is %s, want awake", got)
			}
		})
	}
}

// A report or an end from a launcher connection that a later one replaced changes nothing: the later connection's
// report stands.
//
// Controls (run first): a decision that takes an end of an older connection forgets the agent; one that takes a report
// of an older connection takes its work; either keeps the issue awake, and the case fails.
func TestAnOlderConnectionChangesNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	tester.Connection = 2
	g.report(tester, false)
	older, elsewhere := tester, tester
	older.Connection = 1
	elsewhere.PodUID, elsewhere.Connection = "pod-502", 3
	g.d.Gone(older)
	g.d.Gone(elsewhere)
	g.d.Told(quiet.Report{Agent: older, Busy: true, Admits: true})
	g.pass(quiet.Period)
	g.wantAsleep(true, "a quiet period after reports and ends of older connections and another pod")
}

// A wake or a hold that comes after the last status and before the runtime's suspend calls the suspend off: the pod is
// never suspended, and the agents' gates open again.
//
// Controls (run first): a decision whose last check ignores the wake, or the hold, suspends the pod, and its case
// fails.
func TestAWakeOrAHoldRightBeforeTheSuspendCallsItOff(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(*rig) error{
		"a wake": func(g *rig) error {
			if err := g.d.Wake(context.Background(), issueKey); !errors.Is(err, quiet.ErrInTransition) {
				return fmt.Errorf("the wake answered %v, want ErrInTransition", err)
			}
			return nil
		},
		"a hold": func(g *rig) error {
			g.mu.Lock()
			g.hold = "an agent waits for its own job"
			g.mu.Unlock()
			return nil
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester := agentOf(t, "tester")
			var err error
			g.rt.HoldSleepIssue(func(string) { err = comes(g) })
			g.report(tester, false)
			g.pass(quiet.Period)
			if err != nil {
				t.Fatal(err)
			}
			if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 0 {
				t.Fatalf("the runtime suspended %+v, want no suspend (calls %q)", calls, g.rt.Methods())
			}
			g.wantAsleep(false, "after "+name+" right before the suspend")
			g.wantGates("after "+name+" right before the suspend", tester)
		})
	}
}

// A hold that comes while the runtime suspends the pod wakes the issue at once after it.
//
// Control (run first): a decision that takes a hold only before the suspend leaves the issue asleep, and the case
// fails.
func TestAHoldDuringTheSuspendWakesTheIssueAfterIt(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.rt.HoldSuspend(func(string) { g.setHold("an agent waits for its own job") })
	g.report(tester, false)
	g.pass(quiet.Period)
	if calls := g.rt.CallsOf("WakeIssue"); len(calls) != 1 {
		t.Fatalf("the runtime was called %q, want one wake after the suspend", g.rt.Methods())
	}
	g.wantAsleep(false, "after a hold that came during the suspend")
}

// The earliest deadline of the agents' declared waits goes with the sleep, and the decision wakes the issue
// DeadlineLead before it, in the same daemon and after a restart, whose boot arms the wake again from the record.
//
// Controls (run first): a decision that keeps the last agent's deadline in place of the earliest; one that sends no
// deadline with the sleep; one whose boot does not arm the wake again; each fails a case.
func TestAnIssueThatSleepsWakesBeforeItsEarliestDeadline(t *testing.T) {
	t.Parallel()
	for _, restart := range []bool{false, true} {
		t.Run(map[bool]string{false: "the same daemon", true: "after a restart"}[restart], func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester, reviewer := agentOf(t, "tester"), agentOf(t, "reviewer")
			deadline := quiettest.Start.Add(quiet.Period + time.Hour)
			g.launchers.Set(reviewer.Token, func(s *shimwire.LauncherAdmissionStatus) { s.EarliestDeadline = deadline })
			g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.EarliestDeadline = deadline.Add(time.Hour) })
			g.report(tester, false)
			g.report(reviewer, false)
			g.pass(quiet.Period)
			g.wantAsleep(true, "after the quiet period")
			if got := g.rt.IssueDeadline(issueKey); !got.Equal(deadline) {
				t.Fatalf("the sleep was recorded with the deadline %s, want the earliest %s", got, deadline)
			}
			if restart {
				g.d.Close()
				g.start()
				g.boot()
			}
			g.pass(time.Hour - quiet.DeadlineLead - time.Second)
			g.wantAsleep(true, "a second before the wake for the deadline")
			g.pass(time.Second)
			g.wantAsleep(false, "DeadlineLead before the deadline")
			if calls := g.rt.CallsOf("WakeIssue"); len(calls) != 1 {
				t.Errorf("the runtime was called %q, want one wake for the deadline", g.rt.Methods())
			}
		})
	}
}

// An issue whose earliest deadline is too close to sleep for DeadlineRoom and wake DeadlineLead before it stays awake.
//
// Control (run first): a decision that suspends whenever the wake still comes before the deadline suspends the pod a
// second short of the room, and the case fails.
func TestADeadlineTooCloseKeepsTheIssueAwake(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		room   time.Duration
		asleep bool
	}{
		"a second short of the room": {room: -time.Second},
		"a second over the room":     {room: time.Second, asleep: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester := agentOf(t, "tester")
			deadline := quiettest.Start.Add(quiet.Period + quiet.DeadlineLead + quiet.DeadlineRoom + tc.room)
			g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.EarliestDeadline = deadline })
			g.report(tester, false)
			g.pass(quiet.Period)
			g.wantAsleep(tc.asleep, name)
			if !tc.asleep {
				g.wantGates(name, tester)
				if calls := g.rt.CallsOf("SleepIssue"); len(calls) != 0 {
					t.Errorf("the runtime was called %q, want no sleep", g.rt.Methods())
				}
			}
		})
	}
}

// An agent whose launcher does not take the orders of a suspend keeps its issue awake: its gate is never closed.
//
// Control (run first): a decision that does not ask the launcher closes the gate of a launcher that cannot release,
// and the case fails.
func TestAnAgentWhoseLauncherTakesNoReleaseIsNeverClosed(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.launchers.RefuseRelease(tester.Token)
	g.report(tester, false)
	g.pass(3 * quiet.Period)
	if orders := g.launchers.Orders(); len(orders) != 0 {
		t.Fatalf("the launcher that takes no release got %q, want no order", ops(orders))
	}
	g.wantAsleep(false, "with a launcher that takes no release")
}

// A timer callback that fires after its timer was stopped, as one that waited for the lock does, does nothing: a
// quiet period that work stopped does not end early.
//
// Control (run first): a decision that runs each callback that fires puts the issue to sleep a quiet period after the
// first report, though work came between, and the case fails.
func TestAStoppedTimerThatFiresDoesNothing(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(g *rig) { g.leaky = true })
	tester := agentOf(t, "tester")
	g.report(tester, false)
	g.pass(quiet.Period / 2)
	g.report(tester, true)
	g.report(tester, false)
	g.pass(quiet.Period / 2)
	g.wantAsleep(false, "a quiet period after the first report, with work between")
	g.pass(quiet.Period / 2)
	g.wantAsleep(true, "a quiet period after the work ended")
}

// slowSleeps holds the boot read of the issues recorded asleep until the test lets it go.
type slowSleeps struct {
	*fake.Runtime
	reading, release chan struct{}
}

func (s slowSleeps) IssueSleeps(ctx context.Context) ([]runtime.IssueSleep, error) {
	close(s.reading)
	<-s.release
	return s.Runtime.IssueSleeps(ctx)
}

// Nothing starts once the decision closes. A boot read that comes back after Close began answers ErrClosed and
// starts no resume and no timer. After Close, a wake answers ErrClosed, and a report of an agent that owes an open
// sends none.
//
// Controls (run first): a boot that does not look at Close, a decision that starts work after Close, and a wake that
// does not look at Close each fail the case.
func TestNothingStartsOnceTheDecisionCloses(t *testing.T) {
	t.Parallel()
	t.Run("a boot read that comes back during Close", func(t *testing.T) {
		t.Parallel()
		rt, timers := fake.NewRuntime(), &quiettest.ManualTimers{}
		rt.ScriptIssuePod(issueKey, "pod-501")
		rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Transition: "transition-0"})
		rt.ScriptIssueSleep(runtime.IssueSleep{Issue: "LEGION-502", Asleep: true, Deadline: timers.Now().Add(time.Hour)})
		sleeps := slowSleeps{Runtime: rt, reading: make(chan struct{}), release: make(chan struct{})}
		d := quiet.New(quiet.Config{Sleeper: sleeps, Admit: &quiettest.Launchers{}, Timers: timers, Now: timers.Now})
		booted := make(chan error, 1)
		go func() { booted <- d.Boot(context.Background()) }()
		<-sleeps.reading
		d.Close()
		close(sleeps.release)
		if err := <-booted; !errors.Is(err, quiet.ErrClosed) {
			t.Errorf("a boot read that came back after Close answered %v, want ErrClosed", err)
		}
		d.Wait()
		if calls := rt.CallsOf("WakeIssue"); len(calls) != 0 {
			t.Errorf("the runtime was called %q after Close, want no resume", rt.Methods())
		}
		if armed := timers.Armed(); armed != 0 {
			t.Errorf("%d timers run after Close, want none", armed)
		}
	})
	t.Run("a wake and a report after Close", func(t *testing.T) {
		t.Parallel()
		tester := agentOf(t, "tester")
		g := newRig(t, func(g *rig) {
			g.rt.ScriptIssueSleep(runtime.IssueSleep{Issue: issueKey, Transition: "transition-0"})
			g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.Closed, s.Released = true, true })
		})
		if got := g.d.Phase(issueKey); got != "awake" {
			t.Fatalf("the issue is %s after the boot, want awake with each agent owing an open", got)
		}
		g.d.Close()
		if err := g.d.Wake(context.Background(), issueKey); !errors.Is(err, quiet.ErrClosed) {
			t.Errorf("a wake after Close answered %v, want ErrClosed", err)
		}
		g.report(tester, false)
		if orders := g.launchers.Orders(); len(orders) != 0 {
			t.Errorf("the launchers were sent %q after Close, want nothing", ops(orders))
		}
	})
}

func agentIn(t *testing.T, issue string, slot claim.Agent) quiet.Agent {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, slot)
	if err != nil {
		t.Fatal(err)
	}
	return quiet.Agent{Token: token, PodUID: "pod-" + issue, Generation: 3}
}
