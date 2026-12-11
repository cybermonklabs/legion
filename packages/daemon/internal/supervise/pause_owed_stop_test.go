package supervise

// A project pause's stop names the pod it stopped the role in and when (PauseStop.PodUID, At), and
// a stop whose transaction the store did not take is published on the claim's view while the
// machine owes it (ClaimView.OwedStops, Machine.OwedPauseStops): the daemon counts such a stop as a
// hold of the pod, and as covering that pod, without waiting on the decision in flight.

import (
	"context"
	"slices"
	"sync"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// viewProbe reads the claim's published view (Machine.View) at each call the machine makes out of
// a decision that the test hooks, and keeps every view that shows the claim stopped by a pause:
// suspended by the release's source, as a pause's stop leaves it. A view read there is the last
// one the machine published before that call, so a stopped claim published without its owed stop
// is seen at the next call after that publish.
type viewProbe struct {
	m       func() *Machine
	mu      sync.Mutex
	stopped []probedView
}

// probedView is one view the probe kept, and the call it was read at.
type probedView struct {
	at   string
	view ClaimView
}

func (p *viewProbe) read(at string) {
	m := p.m()
	if m == nil {
		return
	}
	view := m.View()
	if view.State != StateSuspended || view.SuspendedBy != SuspendedByReleased {
		return
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.stopped = append(p.stopped, probedView{at: at, view: view})
}

func (p *viewProbe) views() []probedView {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.stopped)
}

// A pause's stop of an idle claim whose transaction fails with a lost connection (SQLSTATE 08006)
// leaves the store with neither the stop's row nor the hold of the pod, and the machine owes the
// write (persistStop). Every view that shows the claim stopped carries the stop in OwedStops, the
// first one too, with the pod of the claim's process, read before the stop let it go, and the
// machine's clock at the stop; the probe reads the view at the clean stop of the Envoy session,
// which the record's acts send once the failed write has been tried (recorded), and the test reads
// it again once the decision has ended. OwedPauseStops answers the same stops, as a copy. The
// repair's transaction lands, and the stop leaves the view.
//
// The control is persistStop as it stood before the stop was put on the owed mark ahead of the
// publish: the answer's publish showed the claim stopped while the mark was still empty, and the
// probe at the clean stop reads a stopped claim with no owed stop.
func TestAPauseStopWhoseTransactionFailsIsPublishedOwedWithItsPod(t *testing.T) {
	t.Parallel()
	const pod = "pod-of-the-stopped-role"
	var h *harness
	probe := &viewProbe{m: func() *Machine {
		if h == nil {
			return nil
		}
		return h.m
	}}
	h, flag, stops := pauseHarness(t, queuedClaim(), func(d *Deps) {
		d.SessionGone = func(string) { probe.read("the clean stop of the session") }
		transaction := d.PauseStopped
		d.PauseStopped = func(ctx context.Context, c Claim, stop PauseStop) error {
			probe.read("the stop transaction")
			return transaction(ctx, c, stop)
		}
	})
	h.rt.ScriptSpawn(fake.SpawnResult{Locator: podProcess(pod, 1)})
	h.reach(StateIdle)
	flag.set(7)
	stoppedAt := h.clock.Now()
	stops.failNext(1, brokenConnection())

	if err := h.handle(pauseStop(h.token, 7)); err == nil {
		t.Fatal("the stop whose transaction failed returned no error")
	}

	h.wantState(StateSuspended)
	if stored := h.store.load(h.token); stored.State != StateIdle {
		t.Fatalf("the stored claim is %s, want it as it was: the failed transaction wrote nothing", stored.State)
	}
	owed := PauseStop{Pause: 7, PodUID: pod, At: stoppedAt}
	stops.wantStops(t, stopCall{stop: owed})
	probe.read("the end of the decision")
	views := probe.views()
	if len(views) == 0 || views[0].at != "the clean stop of the session" {
		t.Fatalf("the probe read the stopped claim at %+v, want it first at the clean stop of the session, inside the stop's decision", views)
	}
	for _, seen := range views {
		if !slices.EqualFunc(seen.view.OwedStops, []PauseStop{owed}, exactStop) {
			t.Fatalf("the view read at %s shows the claim stopped with owed stops %+v, want %+v: the store holds no record of the stop",
				seen.at, seen.view.OwedStops, owed)
		}
	}
	if calls := h.rt.CallsOf("IssuePod"); len(calls) != 0 {
		t.Errorf("the stop asked the runtime for the issue's pod %+v, want none: the claim's process names its pod", calls)
	}

	read := h.m.OwedPauseStops()
	if !slices.EqualFunc(read, []PauseStop{owed}, exactStop) {
		t.Fatalf("OwedPauseStops = %+v, want %+v", read, owed)
	}
	read[0].PodUID = "a pod the reader wrote"
	if again := h.m.OwedPauseStops(); !slices.EqualFunc(again, []PauseStop{owed}, exactStop) {
		t.Fatalf("OwedPauseStops after its reader wrote its answer = %+v, want %+v: the answer is a copy", again, owed)
	}
	if view := h.m.View(); !slices.EqualFunc(view.OwedStops, []PauseStop{owed}, exactStop) {
		t.Fatalf("View().OwedStops after a reader wrote OwedPauseStops' answer = %+v, want %+v", view.OwedStops, owed)
	}

	h.must(pauseStop(h.token, 7))

	stops.wantStops(t, stopCall{stop: owed}, stopCall{stop: owed, landed: true})
	if stored := h.store.load(h.token); stored.State != StateSuspended || stored.SuspendedBy != SuspendedByReleased {
		t.Fatalf("the stored claim is %s by %q after the repair, want suspended by the release", stored.State, stored.SuspendedBy)
	}
	if view := h.m.View(); view.OwedStops != nil {
		t.Fatalf("View().OwedStops = %+v after the repair landed, want none", view.OwedStops)
	}
	if read := h.m.OwedPauseStops(); read != nil {
		t.Fatalf("OwedPauseStops = %+v after the repair landed, want none", read)
	}
}

// exactStop is whether got is want in every field, the moment compared as a moment.
func exactStop(got, want PauseStop) bool {
	return got.Pause == want.Pause && got.LaunchOwed == want.LaunchOwed && got.PodUID == want.PodUID && got.At.Equal(want.At)
}

// A pause's stop of a claim that records no process names the pod the issue's Sandbox holds, as
// the runtime reads it (runtime.IssuePodReader): the pod the role would have run in. A Sandbox
// that holds no pod, and an issue the runtime cannot read, name none, and the stop covers whatever
// pod the issue has. The claim here is a released one a rule resumes while the project is paused:
// the pause's gate holds the launch and stops the claim in its next decision, a launch owed.
func TestAPauseStopOfAClaimWithNoProcessNamesTheIssuesLivePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		script   func(rt *fake.Runtime, issue string)
		want     string
		wantRead bool
	}{
		{name: "the Sandbox holds a pod", script: func(rt *fake.Runtime, issue string) { rt.ScriptIssuePod(issue, "pod-live") },
			want: "pod-live", wantRead: true},
		{name: "the Sandbox holds no pod", script: func(rt *fake.Runtime, issue string) { rt.ScriptIssuePod(issue, "") }, wantRead: true},
		{name: "the runtime cannot read the issue", script: func(*fake.Runtime, string) {}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := wakeClaim(testToken, StateSuspended)
			c.SuspendedBy = SuspendedByReleased
			h, flag, stops := pauseHarness(t, c, pacedDeps(wakeRate))
			tc.script(h.rt, c.Issue)
			flag.set(7)
			stoppedAt := h.clock.Now()

			h.must(RequestRuleResume{Claim: h.token, Reason: "a listener wake"})
			h.advance(0)

			h.wantState(StateSuspended)
			calls := stops.wantStops(t, stopCall{stop: PauseStop{Pause: 7, LaunchOwed: true}, landed: true})
			if got := calls[0].stop; got.PodUID != tc.want || !got.At.Equal(stoppedAt) {
				t.Fatalf("the stop names pod %q at %s, want %q at %s", got.PodUID, got.At, tc.want, stoppedAt)
			}
			if read := h.rt.CallsOf("IssuePod"); len(read) != 1 || read[0].Issue != c.Issue {
				t.Fatalf("the stop asked the runtime for the issue's pod %+v, want once for %s", read, c.Issue)
			}
		})
	}
}

// The pod a pause's stop names is the first of three that can be named (pauseStopPod): the pod of
// the claim's process, from the locator read before the stop let it go; else the pod the claim's
// launch waits on, for its round (Machine.awaitsPod); else the issue's live pod as the runtime
// reads it. A process in no pod names none of its own, and the next is asked.
func TestAPauseStopNamesItsProcesssPodThenTheAwaitedPodThenTheIssuesPod(t *testing.T) {
	t.Parallel()
	tmux := runtime.Locator{Runtime: runtime.RuntimeTmux, Claim: testToken, Incarnation: "41:7",
		Tmux: &runtime.TmuxLocator{Window: "legion", Pane: "%3"}}
	for _, tc := range []struct {
		name    string
		process *runtime.Locator
		awaited *runtime.Locator
		want    string
	}{
		{name: "a process in a pod, a launch waiting on another", process: new(podProcess("pod-process", 2)),
			awaited: new(podProcess("pod-awaited", 1)), want: "pod-process"},
		{name: "no process, a launch waiting on a pod", awaited: new(podProcess("pod-awaited", 1)), want: "pod-awaited"},
		{name: "a process in no pod, a launch waiting on a pod", process: &tmux, awaited: new(podProcess("pod-awaited", 1)),
			want: "pod-awaited"},
		{name: "no process and no launch waiting", want: "pod-live"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.rt.ScriptIssuePod(queuedClaim().Issue, "pod-live")
			h.m.mu.Lock()
			if tc.awaited != nil {
				h.m.awaitsPod = &podRoundWait{pod: *tc.awaited, since: h.clock.Now()}
			}
			got := h.m.pauseStopPod(tc.process)
			h.m.mu.Unlock()
			if got != tc.want {
				t.Fatalf("the stop names pod %q, want %q", got, tc.want)
			}
		})
	}
}
