package supervise

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/runtime"
)

// A start the runtime refuses because the live pod it would keep carries no exchange identity and
// the deployment names no transition token (runtime.ErrAwaitingPodRound) is the pod's state, not
// the claim's failing: the claim keeps its session, its failure budget stays as it was, and the
// same session is started again a minute later, and every minute after that until the pod's update
// round has replaced the pod. A round can take hours, so the wait logs one line, naming the pod, at
// the refusal that begins it, and none at the retries of it; a refusal after a start that went
// through begins a new wait, which logs its own line.
func TestAWaitForAPodRoundIsNotChargedToTheClaim(t *testing.T) {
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

	// The death's relaunch reports the refusal to its caller, which is how a start that nothing
	// charged is still visible as a failure.
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1}) // the death's charge alone: the wait costs nothing
	c := h.claim()
	if c.Session != session || c.SessionFile != sessionFile {
		t.Fatalf("claim %+v after the refusal, want its session kept", c)
	}
	if !strings.Contains(c.LastStartFailure, "pod "+pod) || !strings.Contains(c.LastStartFailure, "update round") {
		t.Errorf("the claim records the refused start as %q, want the refusal naming the pod and its round", c.LastStartFailure)
	}
	wantWaitLines(1, "at the refusal that began it,")

	// A minute later the same session is started again, and the second refusal is charged nothing
	// either, and is the same wait, which logs nothing more.
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 2)
	h.wantState(StateLaunching)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if resumed := h.calls("Resume")[1]; resumed.Spec.ResumeSessionFile != sessionFile {
		t.Errorf("the retry is %+v, want the same session %s", resumed.Spec, sessionFile)
	}
	wantWaitLines(1, "after two refusals in a row,")

	// Once the round has replaced the pod, the next minute's start goes through, on that session,
	// with the budget still as the death left it.
	h.rt.OnResume = nil
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 3)
	h.wantBudgets(Budgets{LaunchFailures: 1})
	if c := h.claim(); c.Locator == nil || c.SessionFile != sessionFile {
		t.Errorf("claim %+v after the round, want it running its own session again", c)
	}
	wantWaitLines(1, "once a start went through,")

	// A refusal after that start is a new wait, which logs a line of its own, and its own retry
	// logs nothing more.
	h.rt.OnResume = func(context.Context) error { return waiting }
	if err := h.handle(RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}); !errors.Is(err, runtime.ErrAwaitingPodRound) {
		t.Fatalf("the second death's relaunch answered %v, want the runtime's wait for the pod's round", err)
	}
	wantWaitLines(2, "at a refusal after a start that went through,")
	h.advance(podRoundRetry)
	h.wantCalls("Resume", 5)
	wantWaitLines(2, "after that new wait's retry,")
	h.wantBudgets(Budgets{LaunchFailures: 2}) // the two deaths' charges: neither wait costs anything
}

// The claim keeps the pod its start waits on while it waits (Claim.AwaitsPod): it records no
// process, and the daemon's update round has nothing else to open over that pod or to replace it
// through. The pod is the refusal's own locator (runtime.AwaitingPodRound), reported by Claim and
// by the view the sweep reads without waiting on the machine (View, Machine.AwaitsPod), from the
// refusal that begins the wait, through the next minute's retry — while that retry's own start
// runs, too — and until a start goes through, which records its process and names no pod. A
// suspension ends the wait, and the pod with it: an operator's is held for the wait's retry
// (holdSuspendUntilReady), which suspends the claim in place of launching it. The store is never
// written the pod.
func TestAWaitForAPodRoundNamesThePodItWaitsOn(t *testing.T) {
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

	// The retry lets nothing go, and the sweep that reads the view while its start is in the
	// runtime still finds the pod.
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
	if err := h.handle(RequestSuspend{Claim: testToken, By: SuspendedByOperator}); !errors.Is(err, ErrSuspendHeld) {
		t.Fatalf("the operator's suspension of the waiting claim answered %v, want it held for the wait's retry", err)
	}
	wantAwaits(&awaited, "while the operator's suspension is held for the retry,")
	h.advance(podRoundRetry)
	h.wantState(StateSuspended)
	h.wantCalls("Resume", 4)
	wantAwaits(nil, "once the retry ran the held suspension,")
}

// A wait for a pod's round began at the refusal that first named its pod (Claim.AwaitsPodSince):
// a retry refused for the same pod keeps that moment, and a refusal naming another pod begins a
// new wait at its own moment. Claim, the view the sweep reads and Machine.AwaitsPod each report
// the pod with that moment.
func TestAWaitForAPodRoundBeganAtTheRefusalThatFirstNamedItsPod(t *testing.T) {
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
