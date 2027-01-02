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

// rig is a quiet decision over the pod runtime's fake, with the agents' launchers and the timers played. The fake
// takes the runtime's steps of a suspend with the launchers' orders, and keeps its record across a restart.
type rig struct {
	t         *testing.T
	rt        *fake.Runtime
	launchers *quiettest.Launchers
	timers    *quiettest.ManualTimers
	d         *quiet.Decider
	// unbooted leaves the decision without its boot; leaky makes its timers fire even when they were stopped.
	unbooted, leaky bool

	mu   sync.Mutex
	hold string
}

// newRig starts a decision over an issue with a pod, after before, and boots it unless before says not to.
func newRig(t *testing.T, before ...func(*rig)) *rig {
	t.Helper()
	g := &rig{t: t, rt: fake.NewRuntime(), launchers: &quiettest.Launchers{}, timers: &quiettest.ManualTimers{}}
	g.rt.ScriptIssuePod(issueKey, "pod-501")
	g.rt.SetAdmitter(g.launchers)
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
	g.d = quiet.New(quiet.Config{Sleeper: g.rt, Release: g.launchers, Timers: timers, Hold: g.holds, Now: g.timers.Now,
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

// wake writes a wake into the record, as the wake's transaction does (store.OweActorResume), and applies it once
// the transaction commits, as the daemon does.
func (g *rig) wake(key string) {
	g.d.Wake(key, g.rt.OweResume(key))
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

func (g *rig) setHold(hold string) {
	g.mu.Lock()
	g.hold = hold
	g.mu.Unlock()
	g.d.HoldChanged(issueKey)
}

func agentOf(t *testing.T, slot claim.Agent) quiet.Agent {
	t.Helper()
	return agentIn(t, issueKey, slot)
}

func agentIn(t *testing.T, issue string, slot claim.Agent) quiet.Agent {
	t.Helper()
	token, err := claim.AgentToken("legion", issue, slot)
	if err != nil {
		t.Fatal(err)
	}
	pod := "pod-" + issue[len("LEGION-"):]
	return quiet.Agent{Token: token, PodUID: pod, Generation: 3}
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

// wantRuns says that the record holds the pod running: no transition, and no open owed.
func (g *rig) wantRuns(when string) {
	g.t.Helper()
	if transition, opens := g.rt.IssueTransition(issueKey), g.rt.IssueOpens(issueKey); transition != "" || len(opens) != 0 {
		g.t.Fatalf("%s: the record holds the transition %q and owes the opens %q, want neither (calls %q)", when, transition, opens, g.rt.Methods())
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

// After the quiet period, and not before, the runtime takes one order: it closes each agent, releases each, reads
// each, and suspends the pod. The record keeps the agents that the suspend closed while the pod sleeps, so that their
// opens are owed across a daemon that stops.
//
// Control (run first): a runtime that records the suspend with no opens leaves IssueOpens empty, and the case fails.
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
	if got := g.rt.Methods(); !slices.Equal(got, []string{"SleepIssue", "SuspendPod"}) {
		t.Errorf("the runtime was called %q, want the one order and the suspend of the pod", got)
	}
	if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 1 || calls[0].PodUID != "pod-501" {
		t.Errorf("the runtime suspended %+v, want the pod pod-501 of the agents", calls)
	}
	if got, want := g.rt.IssueOpens(issueKey), []claim.Token{reviewer.Token, tester.Token}; !slices.Equal(got, want) {
		t.Errorf("the record of the sleep owes the opens %q, want %q", got, want)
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

// Each hold that the launcher counts keeps the issue awake while it stands: the close finds it, the suspend is
// called off, the runtime opens each agent it closed, and the record holds the pod running. The decision tries once
// more after the quiet period; the issue goes to sleep after the hold ends.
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
				g.wantRuns("after the suspend was called off")
				if try == 0 && len(g.rt.CallsOf("OpenAgent")) == 0 {
					t.Fatalf("the runtime was called %q, want the opens of the agents it closed", g.rt.Methods())
				}
			}
			if tries := len(g.rt.CallsOf("SleepIssue")); tries != 2 {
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

// A wake during the release calls the suspend off, by either of its two signs: the decision's own (Wake), or the
// record that the wake's transaction wrote (OweResume), which the runtime reads again before it records the suspend.
// Each case gives one sign alone.
//
// Controls (run first): a decision that does not take a wake during closing suspends the pod in the first case; a
// runtime that does not read the record again suspends it in the second; each fails its case.
func TestAWakeDuringTheReleaseCallsTheSuspendOff(t *testing.T) {
	t.Parallel()
	for name, wake := range map[string]func(*rig){
		"the decision's wake": func(g *rig) { g.d.Wake(issueKey, false) },
		"the record's wake":   func(g *rig) { g.rt.OweResume(issueKey) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester := agentOf(t, "tester")
			g.launchers.OnOrder(func(order quiettest.Order) {
				if order.Op == shimwire.AdmissionOpRelease {
					wake(g)
				}
			})
			g.report(tester, false)
			g.pass(quiet.Period)
			if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 0 {
				t.Fatalf("the runtime suspended %+v after a wake during the release (calls %q)", calls, g.rt.Methods())
			}
			g.wantAsleep(false, "after a wake during the release")
			g.wantGates("after a wake during the release", tester)
			g.wantRuns("after a wake during the release")
			if calls := g.rt.CallsOf("ResumePod"); len(calls) != 0 {
				t.Errorf("the runtime resumed a pod that did not sleep (calls %q)", g.rt.Methods())
			}
		})
	}
}

// A wake while the pod goes to sleep is applied after it: the pod is resumed at once. Either sign of the wake does it:
// the decision's own, or the resume that the record owes after the suspend.
//
// Controls (run first): a decision that forgets a wake during the suspend leaves the pod asleep in the first case; one
// that does not read ResumeOwed from the runtime's answer leaves it asleep in the second; each fails its case.
func TestAWakeWhileTheIssueGoesToSleepWakesItAfterward(t *testing.T) {
	t.Parallel()
	for name, wake := range map[string]func(*rig){
		"the decision's wake": func(g *rig) { g.d.Wake(issueKey, false) },
		"the record's wake":   func(g *rig) { g.rt.OweResume(issueKey) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester := agentOf(t, "tester")
			g.rt.HoldSuspend(func(string) { wake(g) })
			g.report(tester, false)
			g.pass(quiet.Period)
			if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 1 {
				t.Fatalf("the runtime was called %q, want the pod suspended once: the wake came during its suspend", g.rt.Methods())
			}
			g.wantAsleep(false, "after a wake that came while the issue went to sleep")
			if calls := g.rt.CallsOf("ResumePod"); len(calls) != 1 {
				t.Fatalf("the runtime was called %q, want one resume after the sleep", g.rt.Methods())
			}
			g.wantGates("after the resume", tester)
			g.wantRuns("after the resume")
			if got := g.d.Phase(issueKey); got != "awake" {
				t.Errorf("the issue is %s, want awake", got)
			}
		})
	}
}

// A wake of an issue that sleeps resumes it; the runtime opens each agent that the suspend closed, and the issue
// goes to sleep again after another quiet period.
func TestAWakeResumesAnIssueThatSleeps(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.report(tester, false)
	g.pass(quiet.Period)
	g.wantAsleep(true, "after the quiet period")
	g.wake(issueKey)
	g.wantAsleep(false, "after the wake")
	g.wantGates("after the wake", tester)
	g.wantRuns("after the wake")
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
	g.boot()
	g.report(tester, false)
	if armed := g.timers.Armed(); armed != 1 {
		t.Fatalf("%d timers run after the restart, want the one of the issue", armed)
	}
	g.pass(quiet.Period)
	g.wantAsleep(true, "a quiet period after the restart")
}

// A transition that a daemon recorded and did not end is settled at the next boot from its phase, never by a revert:
// a closing ends with the pod running and each closed agent opened; a suspend whose answer may have been lost is sent
// again, and the pod sleeps; an opening sends its opens.
//
// Controls (run first): a boot that resumes every transition resumes the pod in the suspending case; a settle of
// closing that sends no open leaves the gate closed; each fails its case.
func TestABootSettlesATransitionByItsPhase(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		phase   string
		asleep  bool
		suspend int
	}{
		"closing":    {phase: "closing"},
		"suspending": {phase: "suspending", asleep: true, suspend: 1},
		"opening":    {phase: "opening"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tester := agentOf(t, "tester")
			g := newRig(t, func(g *rig) {
				g.rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Transition: "transition-0", Phase: tc.phase}, tester.Token)
				g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.Closed, s.Released = true, true })
			})
			if got := g.rt.IssueTransition(issueKey); got != "" {
				t.Errorf("the transition %q stands after the boot", got)
			}
			if got := len(g.rt.CallsOf("SuspendPod")); got != tc.suspend {
				t.Errorf("the runtime suspended the pod %d times, want %d (calls %q)", got, tc.suspend, g.rt.Methods())
			}
			if got := len(g.rt.CallsOf("ResumePod")); got != 0 {
				t.Errorf("the runtime resumed the pod %d times at the boot, want none (calls %q)", got, g.rt.Methods())
			}
			g.wantAsleep(tc.asleep, "after the boot")
			if tc.asleep {
				if got := g.d.Phase(issueKey); got != "asleep" {
					t.Errorf("the issue is %s, want asleep", got)
				}
				g.wake(issueKey)
			}
			g.wantGates("after the settle", tester)
			g.wantRuns("after the settle")
			g.report(tester, false)
			g.pass(quiet.Period)
			g.wantAsleep(true, "a quiet period after the settle")
		})
	}
}

// An issue recorded asleep at the boot stays asleep until a wake, which resumes it. One whose record owes a resume,
// from a wake that came while the daemon was down, is resumed at the boot.
//
// Control (run first): a boot that does not read ResumeOwed leaves the second case asleep, and it fails.
func TestABootKeepsAnIssueThatSleepsUnlessAWakeIsOwed(t *testing.T) {
	t.Parallel()
	for _, owed := range []bool{false, true} {
		t.Run(fmt.Sprintf("owed %t", owed), func(t *testing.T) {
			t.Parallel()
			g := newRig(t, func(g *rig) {
				g.rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Asleep: true, ResumeOwed: owed})
			})
			g.wantAsleep(!owed, "after the boot")
			g.pass(quiet.Period)
			g.wantAsleep(!owed, "a quiet period after the boot")
			g.wake(issueKey)
			g.wantAsleep(false, "after the wake")
			if got := len(g.rt.CallsOf("ResumePod")); got != 1 {
				t.Errorf("the runtime resumed the pod %d times, want once (calls %q)", got, g.rt.Methods())
			}
		})
	}
}

// The suspend is called off when a step fails: a release that an agent's launcher does not confirm, a runtime that
// refuses the suspend, an agent whose launcher takes no admission order, or a last status that does not say that the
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
		"a suspend that the runtime refuses": func(g *rig, _ quiet.Agent) { g.rt.FailSleepIssue(errors.New("no")) },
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
			g.wantRuns("after the step failed")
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

// A suspend whose answer was lost leaves the transition recorded: the decision has the runtime settle it, which sends
// the same suspend again, and tries again after a wait while the settle fails. A wake meanwhile is kept, and resumes
// the pod once the settle ends with it asleep.
//
// Controls (run first): a decision that takes any error of the suspend for a refusal counts the issue awake with the
// transition recorded; one that does not try a failed settle again leaves the issue waking; one that forgets a wake
// while waking leaves the pod asleep; each fails the case.
func TestASuspendWhoseAnswerWasLostIsSettledAndAWakeMeanwhileIsKept(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.rt.FailSleepIssueUnanswered(true)
	g.rt.FailSettleIssue(errors.New("the store does not answer"))
	g.report(tester, false)
	g.pass(quiet.Period)
	if got := g.d.Phase(issueKey); got != "waking" {
		t.Fatalf("the issue is %s after a suspend whose answer was lost and a settle that failed, want waking (calls %q)", got, g.rt.Methods())
	}
	g.d.Wake(issueKey, false)
	g.rt.FailSettleIssue(nil)
	g.pass(29 * time.Second)
	if got := len(g.rt.CallsOf("SettleIssue")); got != 1 {
		t.Fatalf("the runtime got %d settles before the wait ended, want the one that failed (calls %q)", got, g.rt.Methods())
	}
	g.pass(time.Second)
	if got := len(g.rt.CallsOf("SuspendPod")); got != 2 {
		t.Fatalf("the runtime suspended the pod %d times, want the lost answer and the same suspend again (calls %q)", got, g.rt.Methods())
	}
	if got := len(g.rt.CallsOf("ResumePod")); got != 1 {
		t.Fatalf("the runtime resumed the pod %d times, want once for the wake that came while it was waking (calls %q)", got, g.rt.Methods())
	}
	if got := g.d.Phase(issueKey); got != "awake" {
		t.Fatalf("the issue is %s once the resume was confirmed, want awake", got)
	}
	g.wantAsleep(false, "after the confirmed resume")
	g.wantGates("after the confirmed resume", tester)
	g.wantRuns("after the confirmed resume")
}

// Until Boot has read what the runtime recorded, the decision arms no timer and starts no resume. A wake before the
// boot is not lost: the record owes the resume, and the boot resumes the pod. A boot whose read fails lets nothing
// in; the next one does.
//
// Controls (run first): a decision that arms timers before the boot runs a quiet period of an issue it knows nothing
// of; a boot that does not read ResumeOwed leaves the pod asleep; each fails the case.
func TestAWakeBeforeTheBootIsAppliedByTheBoot(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(g *rig) {
		g.rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Asleep: true})
		g.unbooted = true
	})
	other := agentIn(t, "LEGION-502", "tester")
	g.d.Wake(issueKey, g.rt.OweResume(issueKey))
	g.d.Told(quiet.Report{Agent: other, Admits: true})
	if armed := g.timers.Armed(); armed != 0 {
		t.Fatalf("%d timers run before the boot, want none", armed)
	}
	if calls := g.rt.CallsOf("SettleIssue"); len(calls) != 0 {
		t.Fatalf("the runtime was called %q before the boot, want nothing", g.rt.Methods())
	}
	g.rt.FailIssueSleeps(errors.New("the store does not answer"))
	if err := g.d.Boot(context.Background()); err == nil {
		t.Fatal("a boot whose read failed answered nil")
	}
	g.wantAsleep(true, "after a boot whose read failed")
	g.rt.FailIssueSleeps(nil)
	g.boot()
	if armed := g.timers.Armed(); armed != 1 {
		t.Errorf("%d timers run after the boot, want the quiet period of LEGION-502", armed)
	}
	if calls := g.rt.CallsOf("ResumePod"); len(calls) != 1 {
		t.Errorf("the runtime was called %q, want one resume of the issue whose wake came before the boot", g.rt.Methods())
	}
	g.wantAsleep(false, "after the boot")
}

// A resume whose open fails leaves the record in opening, with the open owed: the decision has the runtime settle it
// again after a wait, and no quiet period runs until the open is confirmed.
//
// Control (run first): a runtime that drops an open that failed leaves the agent's gate closed with its roles given
// back, and the case fails.
func TestAnOpenThatFailsIsSentAgainUntilItIsConfirmed(t *testing.T) {
	t.Parallel()
	tester := agentOf(t, "tester")
	g := newRig(t, func(g *rig) {
		g.rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Asleep: true}, tester.Token)
		g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.Closed, s.Released = true, true })
	})
	g.launchers.Fail(tester.Token, shimwire.AdmissionOpOpen, errors.New("the launcher does not answer yet"))
	g.wake(issueKey)
	if got := g.rt.IssuePhase(issueKey); got != "opening" {
		t.Fatalf("the record holds the phase %q after an open that failed, want opening", got)
	}
	g.report(tester, false)
	if g.d.Armed(issueKey) {
		t.Error("the quiet period runs while the agent owes an open")
	}
	g.launchers.Fail(tester.Token, shimwire.AdmissionOpOpen, nil)
	g.pass(30 * time.Second)
	g.wantGates("after the open went again", tester)
	g.wantRuns("after the open went again")
	g.report(tester, false)
	if !g.d.Armed(issueKey) {
		t.Error("no quiet period runs after the open was confirmed")
	}
}

// A change of the issue's agents during the transition calls the suspend off before the runtime's call: a new agent,
// a new run of an agent, an agent that ends, a slot that runs an agent the transition did not close, or a pod to
// suspend that is not the one the agents run in.
//
// Controls (run first): a decision that takes a report of an agent not in the transition for one of no work, one that
// ignores an end during the transition, one that does not read the other slots, and one that does not compare the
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
		"a slot that runs an agent the transition did not close": {before: func(g *rig, _ quiet.Agent) {
			g.rt.ScriptQuietSlots(issueKey, runtime.SlotAnswer{Token: agentOf(t, "reviewer").Token, Generation: 2, Connection: 1})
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
				t.Fatalf("the runtime was called %q, want the order given once, so that its last check ran", g.rt.Methods())
			}
			if got := g.d.Phase(issueKey); got != "awake" {
				t.Errorf("the issue is %s, want awake", got)
			}
			g.wantRuns("after the suspend was called off")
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

// A wake or a hold that comes after the releases and before the suspend is recorded calls the suspend off: the pod is
// never suspended, and the agents' gates open again. The wake's two signs are separate cases.
//
// Controls (run first): a decision whose last check ignores the wake, or the hold, suspends the pod in its case; a
// runtime that does not read the record again before it records the suspend suspends it in the record's case.
func TestAWakeOrAHoldRightBeforeTheSuspendCallsItOff(t *testing.T) {
	t.Parallel()
	for name, comes := range map[string]func(*rig){
		"the decision's wake": func(g *rig) { g.d.Wake(issueKey, false) },
		"the record's wake":   func(g *rig) { g.rt.OweResume(issueKey) },
		"a hold": func(g *rig) {
			g.mu.Lock()
			g.hold = "an agent waits for its own job"
			g.mu.Unlock()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			g := newRig(t)
			tester := agentOf(t, "tester")
			g.rt.HoldSleepIssue(func(string) { comes(g) })
			g.report(tester, false)
			g.pass(quiet.Period)
			if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 0 {
				t.Fatalf("the runtime suspended %+v, want no suspend (calls %q)", calls, g.rt.Methods())
			}
			g.wantAsleep(false, "after "+name+" right before the suspend")
			g.wantGates("after "+name+" right before the suspend", tester)
			g.wantRuns("after " + name + " right before the suspend")
		})
	}
}

// A hold that comes while the runtime suspends the pod resumes it at once after it.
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
	if calls := g.rt.CallsOf("ResumePod"); len(calls) != 1 {
		t.Fatalf("the runtime was called %q, want one resume after the suspend", g.rt.Methods())
	}
	g.wantAsleep(false, "after a hold that came during the suspend")
}

// The earliest deadline of the agents' declared waits goes with the sleep, and the decision starts the resume 75
// seconds before it, inside the window of 60 to 75 seconds, in the same daemon and after a restart, whose boot arms
// the resume again from the record.
//
// Controls (run first): a decision that keeps the last agent's deadline in place of the earliest; one that sends no
// deadline with the sleep; one whose boot does not arm the resume again; one that resumes 59 seconds before the
// deadline; each fails a case.
func TestAnIssueThatSleepsResumes60To75SecondsBeforeItsEarliestDeadline(t *testing.T) {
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
			g.pass(time.Hour - 75*time.Second - time.Second)
			g.wantAsleep(true, "76 seconds before the deadline")
			g.pass(time.Second)
			g.wantAsleep(false, "75 seconds before the deadline")
			if now := g.timers.Now(); deadline.Sub(now) > 75*time.Second || deadline.Sub(now) < 60*time.Second {
				t.Errorf("the resume came %s before the deadline, want 60 to 75 seconds", deadline.Sub(now))
			}
			if calls := g.rt.CallsOf("ResumePod"); len(calls) != 1 {
				t.Errorf("the runtime was called %q, want one resume for the deadline", g.rt.Methods())
			}
		})
	}
}

// A deadline whose resume time passed while the suspend ran resumes the pod right after the suspend.
//
// Control (run first): a decision that arms the deadline's resume only for a time still ahead leaves the pod asleep
// past its deadline, and the case fails.
func TestADeadlineThatPassesDuringTheSuspendResumesRightAfterIt(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	deadline := quiettest.Start.Add(quiet.Period + 10*time.Minute)
	g.launchers.Set(tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.EarliestDeadline = deadline })
	g.rt.HoldSuspend(func(string) { g.timers.Advance(10 * time.Minute) })
	g.report(tester, false)
	g.pass(quiet.Period)
	g.pass(0)
	if calls := g.rt.CallsOf("ResumePod"); len(calls) != 1 {
		t.Fatalf("the runtime was called %q, want one resume right after the suspend", g.rt.Methods())
	}
	g.wantAsleep(false, "after a suspend that ran past the resume time of its deadline")
}

// An issue whose earliest deadline is too close to sleep for DeadlineRoom and resume DeadlineLead before it stays
// awake.
//
// Control (run first): a decision that suspends whenever the resume still comes before the deadline suspends the pod
// a second short of the room, and the case fails.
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
				g.wantRuns(name)
				if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 0 {
					t.Errorf("the runtime was called %q, want no suspend", g.rt.Methods())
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

// The project's controller is a quiet key beside the issues: its agent's reports arm its quiet period, the runtime
// gets the order with the controller's claim token for its key, and a wake of the controller resumes it.
//
// Control (run first): a decision that keys reports by the token's issue drops the controller's reports, and the case
// fails.
func TestTheControllerSleepsAndWakesAsAQuietKey(t *testing.T) {
	t.Parallel()
	controller := claim.ControllerToken("legion")
	key := string(controller)
	g := newRig(t, func(g *rig) { g.rt.ScriptIssuePod(key, "pod-controller") })
	agent := quiet.Agent{Token: controller, PodUID: "pod-controller", Generation: 2}
	g.report(agent, false)
	g.pass(quiet.Period)
	if calls := g.rt.CallsOf("SuspendPod"); len(calls) != 1 || calls[0].Issue != key || calls[0].PodUID != "pod-controller" {
		t.Fatalf("the runtime suspended %+v, want the controller's pod under the key %s (calls %q)", calls, key, g.rt.Methods())
	}
	if asleep, _ := g.rt.IssueAsleep(key); !asleep {
		t.Fatalf("the controller does not sleep after the quiet period (calls %q)", g.rt.Methods())
	}
	g.wake(key)
	if asleep, _ := g.rt.IssueAsleep(key); asleep {
		t.Fatalf("the controller sleeps after its wake (calls %q)", g.rt.Methods())
	}
	g.wantGates("after the controller's wake", agent)
}

// A settle that finds no live actor for the UID drops the key from the decision: no retry goes, and the next report of
// the key starts afresh.
//
// Control (run first): a decision that tries every failed settle again keeps a retry armed, and the case fails.
func TestASettleOfAnActorThatIsGoneDropsIt(t *testing.T) {
	t.Parallel()
	g := newRig(t, func(g *rig) { g.rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Asleep: true}) })
	g.rt.FailSettleIssue(fmt.Errorf("%w: pod-501", runtime.ErrNoActor))
	g.wake(issueKey)
	if armed := g.timers.Armed(); armed != 0 {
		t.Fatalf("%d timers run after a settle of an actor that is gone, want none", armed)
	}
	if got := g.d.Phase(issueKey); got != "awake" {
		t.Errorf("the key is %s after it was dropped, want a fresh awake entry", got)
	}
	g.pass(time.Hour)
	if got := len(g.rt.CallsOf("SettleIssue")); got != 1 {
		t.Errorf("the runtime got %d settles, want the one that found no actor (calls %q)", got, g.rt.Methods())
	}
}

// A wake of an actor that the decision holds awake, whose record owes a resume all the same, as after a suspend that
// the decision did not make, resumes it.
//
// Control (run first): a decision that takes every wake of an awake actor for the start of a quiet period leaves the
// pod asleep, and the case fails.
func TestAWakeOfAnActorSuspendedOutsideTheDecisionResumesIt(t *testing.T) {
	t.Parallel()
	g := newRig(t)
	tester := agentOf(t, "tester")
	g.report(tester, false)
	g.rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Asleep: true})
	g.wake(issueKey)
	if calls := g.rt.CallsOf("ResumePod"); len(calls) != 1 {
		t.Fatalf("the runtime was called %q, want one resume", g.rt.Methods())
	}
	g.wantAsleep(false, "after the wake")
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
// starts no settle and no timer. After Close, a wake and a report start nothing.
//
// Controls (run first): a boot that does not look at Close, and a decision that starts work after Close (goRun),
// each fail the case. A wake that does not look at Close still starts nothing, because each start goes through goRun
// or arm, which look at Close; so this case cannot test the wake's own look.
func TestNothingStartsOnceTheDecisionCloses(t *testing.T) {
	t.Parallel()
	t.Run("a boot read that comes back during Close", func(t *testing.T) {
		t.Parallel()
		rt, timers := fake.NewRuntime(), &quiettest.ManualTimers{}
		rt.ScriptIssuePod(issueKey, "pod-501")
		rt.SetAdmitter(&quiettest.Launchers{})
		rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Transition: "transition-0", Phase: "closing"})
		rt.ScriptIssueSleep(runtime.IssueSleep{Key: "LEGION-502", UID: "pod-502", Asleep: true, Deadline: timers.Now().Add(time.Hour)})
		sleeps := slowSleeps{Runtime: rt, reading: make(chan struct{}), release: make(chan struct{})}
		d := quiet.New(quiet.Config{Sleeper: sleeps, Timers: timers, Now: timers.Now})
		booted := make(chan error, 1)
		go func() { booted <- d.Boot(context.Background()) }()
		<-sleeps.reading
		d.Close()
		close(sleeps.release)
		if err := <-booted; !errors.Is(err, quiet.ErrClosed) {
			t.Errorf("a boot read that came back after Close answered %v, want ErrClosed", err)
		}
		d.Wait()
		if calls := rt.CallsOf("SettleIssue"); len(calls) != 0 {
			t.Errorf("the runtime was called %q after Close, want no settle", rt.Methods())
		}
		if armed := timers.Armed(); armed != 0 {
			t.Errorf("%d timers run after Close, want none", armed)
		}
	})
	t.Run("a wake and a report after Close", func(t *testing.T) {
		t.Parallel()
		tester := agentOf(t, "tester")
		g := newRig(t, func(g *rig) { g.rt.ScriptIssueSleep(runtime.IssueSleep{Key: issueKey, Asleep: true}) })
		g.d.Close()
		g.wake(issueKey)
		g.report(tester, false)
		if calls := g.rt.CallsOf("SettleIssue"); len(calls) != 0 {
			t.Errorf("the runtime was called %q after Close, want nothing", g.rt.Methods())
		}
		if orders := g.launchers.Orders(); len(orders) != 0 {
			t.Errorf("the launchers were sent %q after Close, want nothing", ops(orders))
		}
	})
}
