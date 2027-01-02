package supervise

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

func TestAWaitForAPodRoundIsNotChargedToTheClaim(t *testing.T) {
	t.Parallel()
	const pod = "legion-legion-legion-208"
	h := newBareHarness(t)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	waiting := fmt.Errorf("launch %s: %w: pod %s carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it",
		testToken, runtime.ErrAwaitingPodRound, pod)
	h.rt.OnResume = func(context.Context) error { return waiting }
	wantWaitLines := func(want int, when string) {
		t.Helper()
		lines := h.records.of(podRoundWaitLine)
		if len(lines) != want {
			t.Fatalf("%s the wait for the pod's round logged %d lines, want %d", when, len(lines), want)
		}
		for _, line := range lines {
			if logged, _ := line.attr("error"); !strings.Contains(logged.String(), "pod "+pod) {
				t.Errorf("the wait's line carries the error %q, want the refusal naming the pod", logged)
			}
		}
	}

	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	c := h.claim()
	if c.Session != session || c.SessionFile != sessionFile {
		t.Fatalf("claim %+v after the refusal, want its session kept", c)
	}
	if !strings.Contains(c.LastStartFailure, "pod "+pod) || !strings.Contains(c.LastStartFailure, "update round") {
		t.Errorf("the claim records the refused start as %q, want the refusal naming the pod and its round", c.LastStartFailure)
	}
	wantWaitLines(1, "at the refusal that began it,")

	h.advance(podRoundRetry)
	h.wantCalls("Resume", 2)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if resumed := h.calls("Resume")[1]; resumed.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("the retry is %+v, want the same session %s", resumed.Spec, sessionFile)
	}
	wantWaitLines(1, "after two refusals in a row,")

	h.rt.OnResume = nil
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 3)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if c := h.claim(); c.Locator == nil || c.SessionFile != sessionFile {
		t.Errorf("claim %+v after the round, want it running its own session again", c)
	}
	wantWaitLines(1, "once a start went through,")

	h.rt.OnResume = func(context.Context) error { return waiting }
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the second death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	wantWaitLines(2, "at a refusal after a start that went through,")
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 5)
	wantWaitLines(2, "after that new wait's retry,")
	h.wantBudgets(Budgets{LaunchFailures: 2})
}

func TestATaskStartThatWaitsIsNotChargedToTheClaim(t *testing.T) {
	t.Parallel()
	for name, refusal := range map[string]error{
		"another tree holds the issue's Sandbox":     runtime.ErrPreviousTreeInUse,
		"the launch names a tree its issue has left": runtime.ErrLaunchOfLeftTree,
		"the operator keeps the issue's pod":         runtime.ErrPodKept,
		"the pod waits for its update round":         &runtime.AwaitingPodRound{Reason: "pod legion-legion-legion-208 carries no exchange identity"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			h := newBareHarness(t)
			h.store.PutClaim(h.ctx, queuedClaim())
			h.start(queuedClaim())
			var began time.Time
			for try := range 2 {
				h.rt.ScriptSpawn(fake.SpawnResult{Err: refusal})
				if err := h.m.StartTaskProcess(h.ctx, "", "", false, EndsWithIssue, nil); !errors.Is(err, refusal) {
					t.Fatalf("the task's start answered %v, want %v", err, refusal)
				}
				h.wantState(StateQueued)
				h.wantBudgets(Budgets{})
				_, since := h.m.AwaitsPod()
				if try == 0 {
					began = since
				} else if !since.Equal(began) {
					t.Fatalf("the next try of the task's start gives the wait the beginning %s, want %s", since, began)
				}
				h.advance(time.Minute)
			}
		})
	}
}

func TestAWaitForAPodRoundNamesThePodItWaitsOn(t *testing.T) {
	t.Parallel()
	const podUID = "6b0f2d4e-8a17-4c39-b5e2-1d9a7c3f0e58"
	awaited := podProcess(podUID, 2)
	refusal := fmt.Errorf("launch %s: %w", testToken, &runtime.AwaitingPodRound{Pod: awaited,
		Reason: "pod legion-legion-209 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it"})
	h := newBareHarness(t)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	awaitsPod := func() *runtime.Locator {
		pod, _ := h.m.AwaitsPod()
		return pod
	}
	wantAwaits := func(want *runtime.Locator, when string) {
		t.Helper()
		for name, got := range map[string]*runtime.Locator{
			"Claim": h.claim().AwaitsPod, "View": h.m.View().AwaitsPod, "AwaitsPod": awaitsPod(),
		} {
			if !reflect.DeepEqual(got, want) {
				t.Fatalf("%s %s reports the awaited pod %+v, want %+v", when, name, got, want)
			}
		}
		if stored := h.store.load(testToken).AwaitsPod; stored != nil {
			t.Fatalf("%s the store holds the awaited pod %+v, want none: it is memory only", when, stored)
		}
	}
	wantAwaits(nil, "before any refusal,")

	h.rt.OnResume = func(context.Context) error { return refusal }
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	if c := h.claim(); c.State != StateLaunching || c.Locator != nil {
		t.Fatalf("the refused claim is %s at %+v, want launching with no process", c.State, c.Locator)
	}
	wantAwaits(&awaited, "at the refusal that began the wait,")

	var during *runtime.Locator
	h.rt.OnResume = func(context.Context) error {
		during = awaitsPod()
		return refusal
	}
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 2)
	if !reflect.DeepEqual(during, &awaited) {
		t.Fatalf("while the retry's start ran the view reported the awaited pod %+v, want %+v", during, awaited)
	}
	wantAwaits(&awaited, "at the retry's refusal,")

	h.rt.OnResume = nil
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 3)
	if h.claim().Locator == nil {
		t.Fatal("the start after the round records no process")
	}
	wantAwaits(nil, "once a start went through,")

	h.rt.OnResume = func(context.Context) error { return refusal }
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the second death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	wantAwaits(&awaited, "at a new wait's refusal,")
	h.must(RequestEnd{Claim: testToken})
	h.wantState(StateQueued)
	wantAwaits(nil, "once the daemon's end let the waiting launch go,")
}

func TestAWaitForAPodRoundBeganAtTheRefusalThatFirstNamedItsPod(t *testing.T) {
	t.Parallel()
	first := podProcess("6b0f2d4e-8a17-4c39-b5e2-1d9a7c3f0e58", 2)
	other := podProcess("0d3c9e71-2f45-4b8a-9c16-7e5a4d2b1f03", 2)
	refusing := func(pod runtime.Locator) func(context.Context) error {
		return func(context.Context) error {
			return fmt.Errorf("launch %s: %w", testToken, &runtime.AwaitingPodRound{Pod: pod,
				Reason: "pod legion-legion-209 carries no exchange identity and dispatch_token_transition_file is not set; its update round replaces it"})
		}
	}
	h := newBareHarness(t)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	type reportedWait struct {
		pod   *runtime.Locator
		since time.Time
	}
	wantWait := func(pod runtime.Locator, since time.Time, when string) {
		t.Helper()
		awaited, began := h.m.AwaitsPod()
		c, view := h.claim(), h.m.View()
		for name, got := range map[string]reportedWait{
			"Claim": {c.AwaitsPod, c.AwaitsPodSince}, "View": {view.AwaitsPod, view.AwaitsPodSince}, "AwaitsPod": {awaited, began},
		} {
			if !reflect.DeepEqual(got.pod, &pod) || !got.since.Equal(since) {
				t.Fatalf("%s %s reports the wait on %+v since %s, want %+v since %s", when, name, got.pod, got.since, pod, since)
			}
		}
	}

	h.rt.OnResume = refusing(first)
	began := h.clock.Now()
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: began}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	wantWait(first, began, "at the refusal that began the wait,")

	h.advance(podRoundRetry)
	h.wantCalls("Resume", 2)
	wantWait(first, began, "at a retry refused for the same pod,")

	h.rt.OnResume = refusing(other)
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 3)
	wantWait(other, began.Add(2*podRoundRetry), "at a retry refused for another pod,")
}

func TestAWaitForAPodRoundTellsItsReasonAgainWhenItChanges(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	pod, reason := h.locator(), "it is not known if the pod holds unsent reports"
	h.rt.OnResume = func(context.Context) error { return &runtime.AwaitingPodRound{Pod: pod, Reason: reason} }
	wants := func(lines int) {
		t.Helper()
		logged := h.records.of(podRoundWaitLine)
		if len(logged) != lines {
			t.Fatalf("the wait logged %d lines, want %d", len(logged), lines)
		}
		if said, _ := logged[lines-1].attr("error"); !strings.Contains(said.String(), reason) {
			t.Errorf("the last line of the wait says %q, want %q", said, reason)
		}
	}
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: pod, Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the relaunch answered %v, want the runtime's wait", err)
	}
	wants(1)
	h.advance(podRoundRetry)
	wants(1)
	reason = "the pod holds 1 unsent report"
	h.advance(podRoundRetry)
	wants(2)
	h.advance(podRoundRetry)
	wants(2)
}

// podRoundAsks records what a machine asks of the daemon about its pod's update round.
type podRoundAsks struct {
	landed func() bool
	then   func()
	mu     sync.Mutex
	wanted []string
	due    int
	// dueWhileWaiting counts the task start asks made while the view still showed the wait for the pod.
	dueWhileWaiting int
}

func watchPodRoundAsks(h *harness) *podRoundAsks {
	asks := &podRoundAsks{landed: func() bool { return true }}
	h.deps.PodRoundWanted = func(issue string) {
		asks.mu.Lock()
		asks.wanted = append(asks.wanted, issue)
		first := len(asks.wanted) == 1
		asks.mu.Unlock()
		if want := h.m.View().Claim.Issue; issue != want {
			h.t.Errorf("the wake asked for the round of %q, want %q", issue, want)
		}
		if decision := h.m.Deciding(); decision != nil {
			h.t.Errorf("the wake saw the machine deciding %T, want no decision", decision)
		}
		if !h.m.mu.TryLock() {
			h.t.Error("the wake ran while the machine still held its lock")
			return
		}
		h.m.mu.Unlock()
		if !asks.landed() {
			stored := h.store.load(h.token)
			h.t.Errorf("the wake came before the machine held what the walk reads: published round %q, published wait %+v, claim writes %d, stored round %q, stored answer %q",
				h.m.View().Claim.UpdateRound, h.m.View().AwaitsPod, len(h.store.history()), stored.UpdateRound, stored.UpdateHead)
		}
		if first && asks.then != nil {
			asks.then()
		}
	}
	h.deps.TaskStartDue = func(Claim, func()) {
		asks.mu.Lock()
		defer asks.mu.Unlock()
		asks.due++
		if awaited, _ := h.m.AwaitsPod(); awaited != nil {
			asks.dueWhileWaiting++
		}
	}
	return asks
}

func (a *podRoundAsks) wantWakes(t *testing.T, n int, when string) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if len(a.wanted) != n {
		t.Fatalf("%s the machine woke the pod round walk %d times, want %d", when, len(a.wanted), n)
	}
}

func (a *podRoundAsks) want(t *testing.T, wanted, due int, when string) {
	t.Helper()
	a.mu.Lock()
	defer a.mu.Unlock()
	if a.dueWhileWaiting != 0 {
		t.Fatalf("%s the machine asked for its task start %d times while its view still showed the wait for the pod",
			when, a.dueWhileWaiting)
	}
	if len(a.wanted) != wanted || a.due != due {
		t.Fatalf("%s the machine asked for its pod's round %d times (%v) and for its task start %d times, want %d and %d",
			when, len(a.wanted), a.wanted, a.due, wanted, due)
	}
	for _, issue := range a.wanted {
		if issue != queuedClaim().Issue {
			t.Fatalf("%s the machine asked for the round of %s, want its issue %s", when, issue, queuedClaim().Issue)
		}
	}
}

func roundRefusal(pod string) error {
	return fmt.Errorf("launch %s: %w", testToken, &runtime.AwaitingPodRound{Pod: podProcess(pod, 1),
		Reason: "pod legion-legion-209 was built without the slot of this agent; its update round replaces it"})
}

func TestATaskStartThatWaitsForItsPodsRoundAsksForItOnceChargesNothingAndIsDueAtItsEnd(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := queuedClaim()
	h.deps.TaskClaim = func(_ context.Context, token claim.Token) (bool, error) { return token == c.Token, nil }
	asks := watchPodRoundAsks(h)
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.rt.ScriptSpawn(fake.SpawnResult{Err: roundRefusal(testRoundPod)}, fake.SpawnResult{Err: roundRefusal(testRoundPod)})

	for n := 1; n <= 2; n++ {
		if err := h.m.StartTaskProcess(h.ctx, "", "", false, EndsWithIssue, nil); !errors.Is(err, runtime.ErrAwaitingPodRound) {
			t.Fatalf("start %d answered %v, want the runtime's wait for the pod's round", n, err)
		}
		h.wantState(StateQueued)
		h.wantBudgets(Budgets{})
		if awaited, _ := h.m.AwaitsPod(); awaited == nil || awaited.Sandbox.PodUID != testRoundPod {
			t.Fatalf("after start %d the claim waits for %+v, want the pod %s", n, awaited, testRoundPod)
		}
		asks.want(t, 1, 0, fmt.Sprintf("after refused start %d,", n))
	}

	h.openUpdate(testRound, testReasons)
	asks.want(t, 2, 0, "at the round's opening,")
	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
	asks.want(t, 2, 1, "at the end of the round,")
	if awaited, _ := h.m.AwaitsPod(); awaited != nil {
		t.Fatalf("after the round the claim still waits for %+v", awaited)
	}
	if err := h.m.StartTaskProcess(h.ctx, "", "", false, EndsWithIssue, nil); err != nil {
		t.Fatalf("the start after the round answered %v", err)
	}
	h.wantCalls("Spawn", 3)
	h.wantBudgets(Budgets{})
	if h.claim().Locator == nil {
		t.Fatal("the start after the round records no process")
	}
}

func TestARelaunchThatWaitsForItsPodsRoundAsksForItOnceAndRunsAtItsEnd(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	asks := watchPodRoundAsks(h)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)
	h.rt.OnResume = func(context.Context) error { return roundRefusal(testRoundPod) }

	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	asks.want(t, 1, 0, "at the refusal that began the wait,")
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 2)
	asks.want(t, 1, 0, "at a retry refused for the same pod,")

	h.rt.OnResume = nil
	h.openUpdate(testRound, testReasons)
	h.must(PodUpdateEnded{Claim: h.token, Round: testRound})
	h.wantCalls("Resume", 3)
	if h.claim().Locator == nil {
		t.Fatal("the relaunch at the round's end records no process")
	}
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 3)
	asks.want(t, 2, 0, "after the round,")
}

func TestARoundOpenedOnAClaimAndItsWorkersAnswerEachAskForTheRound(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	asks := watchPodRoundAsks(h)
	h.store.PutClaim(h.ctx, queuedClaim())
	h.start(queuedClaim())
	h.reach(StateIdle)

	h.openUpdate(testRound, testReasons)
	asks.want(t, 1, 0, "at the round's opening, whose ask to the worker the next walk sends,")
	h.openUpdate(testRound, testReasons)
	asks.want(t, 1, 0, "at an opening of the round the claim is in,")

	h.signalUpdate("c0ffee")

	asks.want(t, 2, 0, "at the worker's answer,")
}

func endedArchitectWithATask(t *testing.T, stands func() (bool, error)) *harness {
	t.Helper()
	h := newBareHarness(t)
	c := rootClaim()
	h.token = c.Token
	var exact atomic.Bool
	h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return exact.Load(), nil }
	h.deps.StepStands = func(context.Context, Claim, Delivery) (bool, error) { return stands() }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	h.reach(StateIdle)
	exact.Store(true)
	h.observe(runtime.Gone)
	h.wantState(StateQueued)
	h.wantCalls("Resume", 0)
	return h
}

func TestAnAskedStartOfAnArchitectWithATaskIsMadeAfterEachWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		refusal error
		retry   time.Duration
	}{
		{"its pod's update round", roundRefusal(testRoundPod), podRoundRetry},
		{"what its launch reads", ErrLaunchWaits, testProbe},
		{"the session store", runtime.ErrSessionStore, sessionStoreRetry},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := endedArchitectWithATask(t, func() (bool, error) { return true, nil })

			h.rt.OnResume = func(context.Context) error { return tc.refusal }
			if err := h.handle(RequestRetry{Claim: h.token, Start: startOfPhase, Row: 1}); !errors.Is(err, tc.refusal) {
				t.Fatalf("the asked start answered %v, want its wait %v", err, tc.refusal)
			}
			h.advance(tc.retry)
			h.wantCalls("Resume", 2)
			h.wantState(StateLaunching)

			h.rt.OnResume = nil
			h.advance(tc.retry)
			h.wantCalls("Resume", 3)
			if h.claim().Locator == nil {
				t.Fatal("the start after its waits records no process")
			}
			h.advance(tc.retry)
			h.wantCalls("Resume", 3)
		})
	}
}

func TestAnAskedStartOfAnArchitectWithATaskReadsItsWorkAfterAWait(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		stands bool
		read   error
		state  ClaimState
		starts int
	}{
		{"its issue left the work", false, nil, StateQueued, 1},
		{"one read of the work failed", true, errBoom, StateLaunching, 2},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			stands, read := true, error(nil)
			h := endedArchitectWithATask(t, func() (bool, error) { return stands, read })

			h.rt.OnResume = func(context.Context) error { return ErrLaunchWaits }
			if err := h.handle(RequestRetry{Claim: h.token, Start: startOfPhase, Row: 1}); !errors.Is(err, ErrLaunchWaits) {
				t.Fatalf("the asked start answered %v, want its wait", err)
			}
			h.wantCalls("Resume", 1)

			h.rt.OnResume = nil
			stands, read = tc.stands, tc.read
			h.advance(testProbe)
			h.wantCalls("Resume", 1)
			h.wantState(tc.state)

			read = nil
			h.advance(testProbe)
			h.wantCalls("Resume", tc.starts)
		})
	}
}

func TestAMessageStartsNoArchitectWhoseTaskHasNotLaunchedIt(t *testing.T) {
	t.Parallel()
	h := newBareHarness(t)
	c := rootClaim()
	h.token = c.Token
	h.deps.TaskClaim = func(context.Context, claim.Token) (bool, error) { return true, nil }
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)

	h.must(RequestRetry{Claim: h.token, Start: startOfPhase, Row: 1})
	h.advance(podRoundRetry)
	h.wantCalls("Spawn", 0)
	h.wantCalls("Resume", 0)
}
