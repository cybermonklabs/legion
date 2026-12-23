package sandbox

import (
	"encoding/json"
	"fmt"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func beforeTheBroker(t *testing.T) (*rig, runtime.Locator, runtime.Locator) {
	t.Helper()
	g := newRig(t, nil, withOptions(builtBeforeTheBroker))
	tester, implementer := g.spawn(workerSpec(t)), g.spawn(childSpec(t))
	for _, loc := range []runtime.Locator{tester, implementer} {
		rewriteRecord(t, g, loc, recordedTheSharedBearer)
	}
	return g, tester, implementer
}

func recordedTheSharedBearer(record map[string]any) {
	told := map[string]any{"variable": "DISPATCH_URL", "name": namedURL(testDispatchURL), "sha256": addressDigest(testDispatchURL)}
	addresses, _ := record["addresses"].([]any)
	replaced := false
	for i, address := range addresses {
		if entry, ok := address.(map[string]any); ok && entry["variable"] == "DISPATCH_URL" {
			addresses[i], replaced = told, true
		}
	}
	if !replaced {
		addresses = append(addresses, told)
	}
	record["addresses"], record["dispatchToken"] = addresses, true
}

func restartedUnder(t *testing.T, g *rig, move func(*Options), locs ...runtime.Locator) *Runtime {
	t.Helper()
	r := secondRuntime(t, g, move)()
	for _, loc := range locs {
		g.connectRunning(loc.Claim, loc.Sandbox.Generation)
	}
	g.eventually("every launcher to report its child to the restarted daemon", func() bool {
		for _, loc := range locs {
			state, connected := r.launchers.state(loc.Claim, loc.Sandbox.PodUID)
			if !connected || state.Child == nil || state.Child.Generation != loc.Sandbox.Generation {
				return false
			}
		}
		return true
	})
	return r
}

func resumedInto(t *testing.T, g *rig, r *Runtime, loc runtime.Locator) runtime.Locator {
	t.Helper()
	spec := workerSpec(t)
	if loc.Claim == childToken {
		spec = childSpec(t)
	}
	spec.Generation, spec.BootToken, spec.ResumeSessionFile = 2, "boot-"+string(loc.Claim)+"-g2", resumeSession
	next, err := r.Resume(g.ctx, &loc, spec)
	if err != nil {
		t.Fatalf("Resume %s: %v", loc.Claim, err)
	}
	if next.Sandbox.PodUID != loc.Sandbox.PodUID {
		t.Fatalf("Resume %s replaced its pod %s; this test is about the pod a launch keeps", loc.Claim, loc.Sandbox.PodUID)
	}
	return next
}

func adoptedAndObserved(t *testing.T, g *rig, r *Runtime, locs ...runtime.Locator) <-chan runtime.Observation {
	t.Helper()
	var known []runtime.Known
	claims := make([]claim.Token, 0, len(locs))
	for _, loc := range locs {
		known = append(known, runtime.Known{Claim: loc.Claim, Locator: &loc})
		claims = append(claims, loc.Claim)
	}
	if err := r.ReconcileOrphans(g.ctx, known, time.Hour); err != nil {
		t.Fatal(err)
	}
	observations, err := r.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, obs := range firstOfEach(t, observations, claims...) {
		if obs.Kind != runtime.Alive {
			t.Fatalf("%s of %s: %s, want Alive", obs.Kind, obs.Locator.Claim, obs.Detail)
		}
	}
	return observations
}

func replacedByItsRound(t *testing.T, g *rig, r *Runtime, observations <-chan runtime.Observation, loc runtime.Locator) {
	t.Helper()
	if err := r.ReplacePod(g.ctx, runtime.Known{Claim: loc.Claim, Locator: &loc}, stillDue); err != nil {
		t.Fatalf("ReplacePod %s: %v", loc.Claim, err)
	}
	ended := testwait.Context(t)
	for {
		select {
		case obs, ok := <-observations:
			if !ok {
				t.Fatalf("the observation channel closed before the Gone of %s", loc.Claim)
			}
			if obs.Locator.Claim == loc.Claim && obs.Kind == runtime.Gone {
				return
			}
		case <-ended.Done():
			t.Fatalf("no Gone of %s after its pod's replacement before its testwait bound expired", loc.Claim)
		}
	}
}

func liveLaunches(t *testing.T, r *Runtime, want int, when string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s, the live launches carrying a Dispatch token to number %d", when, want), func() (int, bool) {
		live := r.DispatchTokens().LiveLaunches
		return live, live == want
	})
}

func logged(t *testing.T, logs *lockedLog, msg string) []map[string]any {
	t.Helper()
	var records []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if line == "" {
			continue
		}
		var record map[string]any
		if err := json.Unmarshal([]byte(line), &record); err != nil {
			t.Fatalf("the runtime logged %q, which is not one JSON record: %v", line, err)
		}
		if record["msg"] == msg {
			records = append(records, record)
		}
	}
	return records
}

// Two launches into kept pods built before the setting carry the transition token: each raises the
// first count, the time of the last is when its start was sent, and both generations are live
// carrying a token, which the transition line names beside the claim and the pod. A daemon
// restarted over those pods counts both again from the record each start wrote, while the pods
// still run, and none of its own boot's transition launches; replacing one pod by its update round
// lets its process go, and the count falls to 1, then, with the other, to 0.
func TestTheDispatchTokenCountsFollowTheLaunches(t *testing.T) {
	t.Parallel()
	g, tester, implementer := beforeTheBroker(t)
	logs := &lockedLog{}
	r2 := restartedUnder(t, g, func(o *Options) {
		dispatchBroker(testTransitionToken)(o)
		o.Log = slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelInfo}))
	}, tester, implementer)
	if got := r2.DispatchTokens(); got != (DispatchTokens{}) {
		t.Fatalf("a daemon that launched nothing yet counts %+v, want nothing", got)
	}

	keptTester := resumedInto(t, g, r2, tester)
	keptImplementer := resumedInto(t, g, r2, implementer)
	sent := *g.now.Load()
	got := r2.DispatchTokens()
	if got.TransitionLaunches != 2 || !got.LastTransitionLaunch.Equal(sent) || got.LiveLaunches != 2 {
		t.Fatalf("after two launches into kept pods with no exchange identity the counts are %+v, want 2 transition launches, the last at %s, and 2 live launches carrying a Dispatch token",
			got, sent.Format(time.RFC3339Nano))
	}
	lines := logged(t, logs, "sandbox: a launch into a pod with no exchange identity carries the transition Dispatch token")
	if len(lines) != 2 {
		t.Fatalf("the runtime logged %d transition launches, want 2: %s", len(lines), logs.String())
	}
	if last := lines[1]; last["claim"] != string(childToken) || last["pod"] != implementer.Sandbox.Name ||
		last["transitionLaunches"] != float64(2) || last["liveLaunchesWithDispatchToken"] != float64(2) {
		t.Errorf("the second transition line is %v, want the implementer's claim and pod with 2 transition launches and 2 live", last)
	}
	var counts []any
	for _, line := range logged(t, logs, "sandbox: live launches carrying a Dispatch token") {
		counts = append(counts, line["count"])
	}
	if len(counts) != 2 || counts[0] != float64(1) || counts[1] != float64(2) {
		t.Errorf("the runtime logged the live count as %v, want it at each change: 1, then 2", counts)
	}

	r3 := restartedUnder(t, g, dispatchBroker(testTransitionToken), keptTester, keptImplementer)
	observations := adoptedAndObserved(t, g, r3, keptTester, keptImplementer)
	got = r3.DispatchTokens()
	if got.LiveLaunches != 2 {
		t.Fatalf("after a restart the live launches carrying a Dispatch token number %d while both kept pods still run, want 2: the record each start wrote says it carried one", got.LiveLaunches)
	}
	if got.TransitionLaunches != 0 || !got.LastTransitionLaunch.IsZero() {
		t.Errorf("a restarted daemon that launched nothing counts %d transition launches, the last at %s, want none of its own boot",
			got.TransitionLaunches, got.LastTransitionLaunch)
	}

	replacedByItsRound(t, g, r3, observations, keptTester)
	liveLaunches(t, r3, 1, "with the tester's pod replaced by its round")
	replacedByItsRound(t, g, r3, observations, keptImplementer)
	liveLaunches(t, r3, 0, "with both pods replaced by their rounds")
}

func rewriteRecord(t *testing.T, g *rig, loc runtime.Locator, edit func(map[string]any)) {
	t.Helper()
	slot, _ := loc.Claim.Slot()
	role := claim.Role(slot)
	s := g.sandbox(loc.Sandbox.Name)
	if s == nil {
		t.Fatalf("sandbox %s is absent", loc.Sandbox.Name)
	}
	var record map[string]any
	if err := json.Unmarshal([]byte(s.Annotations[addressesAnnotation(role)]), &record); err != nil {
		t.Fatalf("read %s's address record %q: %v", loc.Claim, s.Annotations[addressesAnnotation(role)], err)
	}
	edit(record)
	encoded, err := json.Marshal(record)
	if err != nil {
		t.Fatal(err)
	}
	s.Annotations[addressesAnnotation(role)] = string(encoded)
	u, err := encodeSandbox(*s)
	if err != nil {
		t.Fatal(err)
	}
	if err := g.dyn.Tracker().Update(sandboxGVR, u, testNamespace); err != nil {
		t.Fatal(err)
	}
}

// A daemon restarted under the setting counts the live generations an earlier daemon started from
// the record each start wrote: one whose record lacks the field was started by a daemon before it,
// which gave every launch the token while Dispatch was configured, so it counts; one recorded as
// carrying none does not.
func TestARestartCountsGenerationsAnEarlierDaemonStarted(t *testing.T) {
	t.Parallel()
	g, tester, implementer := beforeTheBroker(t)
	rewriteRecord(t, g, tester, func(record map[string]any) { delete(record, "dispatchToken") })
	rewriteRecord(t, g, implementer, func(record map[string]any) { record["dispatchToken"] = false })

	r2 := restartedUnder(t, g, dispatchBroker(testTransitionToken), tester, implementer)
	adoptedAndObserved(t, g, r2, tester, implementer)
	r2.mu.Lock()
	_, testerCounted := r2.dispatchTokenClaims[tester.Claim]
	_, implementerCounted := r2.dispatchTokenClaims[implementer.Claim]
	r2.mu.Unlock()
	if !testerCounted {
		t.Errorf("the tester's generation, whose record a daemon before the field wrote, is not counted as carrying a Dispatch token")
	}
	if implementerCounted {
		t.Errorf("the implementer's generation, recorded as carrying no Dispatch token, is counted as carrying one")
	}
	if got := r2.DispatchTokens(); got.LiveLaunches != 1 || got.TransitionLaunches != 0 {
		t.Errorf("the restarted daemon counts %+v, want 1 live launch carrying a Dispatch token and no transition launch", got)
	}
}

func drained(observations <-chan runtime.Observation) {
	go func() {
		for range observations {
		}
	}()
}

func liveLaunchesComplete(t *testing.T, r *Runtime, want int, when string) {
	t.Helper()
	testwait.Until(t, fmt.Sprintf("%s, the live launches carrying a Dispatch token to be complete at %d", when, want), func() (DispatchTokens, bool) {
		got := r.DispatchTokens()
		return got, got.Complete && got.LiveLaunches == want
	})
}

// A restarted daemon learns the generations an earlier daemon started only as its observer reads
// each claim its reconciliation adopted, so until then its count reads low. The count says so: it
// is not complete before a reconciliation, nor after one while an adopted claim is unread, and it
// is complete once each adopted claim has been read running.
func TestARestartedCountIsCompleteOnlyOnceEachAdoptedClaimIsRead(t *testing.T) {
	t.Parallel()
	g, tester, implementer := beforeTheBroker(t)
	r2 := restartedUnder(t, g, dispatchBroker(testTransitionToken), tester, implementer)
	if got := r2.DispatchTokens(); got.Complete {
		t.Fatalf("a restarted daemon that has reconciled nothing counts %+v, complete", got)
	}
	known := []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: implementer.Claim, Locator: &implementer}}
	if err := r2.ReconcileOrphans(g.ctx, known, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := r2.DispatchTokens(); got.Complete || got.LiveLaunches != 0 {
		t.Fatalf("after adopting two claims whose generations carry a Dispatch token, before any observation, the count is %+v, want 0 and not complete", got)
	}
	observations, err := r2.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	for _, obs := range firstOfEach(t, observations, tester.Claim, implementer.Claim) {
		if obs.Kind != runtime.Alive {
			t.Fatalf("%s of %s: %s, want Alive", obs.Kind, obs.Locator.Claim, obs.Detail)
		}
	}
	if got := r2.DispatchTokens(); !got.Complete || got.LiveLaunches != 2 {
		t.Fatalf("after one running observation of each adopted claim the count is %+v, want 2 and complete", got)
	}
}

// An adopted claim whose generation an observation cannot read running, here because its launcher
// has not reconnected to the restarted daemon, keeps the count incomplete. The count is complete
// once that claim is read running, once it leaves the watch because its generation ended while no
// daemon ran, or once the claim is released with no locator.
func TestAnUncertainAdoptedClaimKeepsTheCountIncomplete(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		act  func(t *testing.T, g *rig, r *Runtime, implementer runtime.Locator)
		want int
	}{
		{
			name: "the implementer's launcher reconnects running its generation", want: 2,
			act: func(_ *testing.T, g *rig, _ *Runtime, implementer runtime.Locator) {
				g.connectRunning(implementer.Claim, implementer.Sandbox.Generation)
			},
		},
		{
			name: "the implementer's launcher reconnects with no child", want: 1,
			act: func(_ *testing.T, g *rig, _ *Runtime, implementer runtime.Locator) {
				g.connectRunning(implementer.Claim, 0)
			},
		},
		{
			name: "the implementer's claim is released with no locator", want: 1,
			act: func(t *testing.T, g *rig, r *Runtime, implementer runtime.Locator) {
				if err := r.Release(g.ctx, runtime.Known{Claim: implementer.Claim}); err != nil {
					t.Fatal(err)
				}
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			g, tester, implementer := beforeTheBroker(t)
			r2 := restartedUnder(t, g, dispatchBroker(testTransitionToken), tester)
			known := []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: implementer.Claim, Locator: &implementer}}
			if err := r2.ReconcileOrphans(g.ctx, known, time.Hour); err != nil {
				t.Fatal(err)
			}
			observations, err := r2.Observe(g.ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, obs := range firstOfEach(t, observations, tester.Claim, implementer.Claim) {
				want := runtime.Alive
				if obs.Locator.Claim == implementer.Claim {
					want = runtime.Uncertain
				}
				if obs.Kind != want {
					t.Fatalf("%s of %s: %s, want %s", obs.Kind, obs.Locator.Claim, obs.Detail, want)
				}
			}
			if got := r2.DispatchTokens(); got.Complete || got.LiveLaunches != 1 {
				t.Fatalf("with the implementer's generation read Uncertain the count is %+v, want 1 and not complete", got)
			}
			drained(observations)
			tc.act(t, g, r2, implementer)
			liveLaunchesComplete(t, r2, tc.want, tc.name)
		})
	}
}

// A reconciliation that cannot adopt a known claim naming a process leaves the count incomplete
// whatever it reads of the others, since that claim's generation may carry a token; the next
// reconciliation that adopts every known claim completes it once each is read.
func TestAReconciliationThatRefusesAKnownClaimLeavesTheCountIncomplete(t *testing.T) {
	t.Parallel()
	g, tester, implementer := beforeTheBroker(t)
	r2 := restartedUnder(t, g, dispatchBroker(testTransitionToken), tester, implementer)
	observations, err := r2.Observe(g.ctx)
	if err != nil {
		t.Fatal(err)
	}
	drained(observations)
	elsewhere, located := implementer, *implementer.Sandbox
	located.Namespace = "elsewhere"
	elsewhere.Sandbox = &located
	if err := r2.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: implementer.Claim, Locator: &elsewhere}}, time.Hour); err == nil {
		t.Fatal("a reconciliation given a locator in another namespace returned no error")
	}
	liveLaunches(t, r2, 1, "with the tester adopted and read")
	if got := r2.DispatchTokens(); got.Complete {
		t.Fatalf("after a reconciliation that refused the implementer's locator the count is %+v, complete", got)
	}
	if err := r2.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: implementer.Claim, Locator: &implementer}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	liveLaunchesComplete(t, r2, 2, "after a reconciliation that adopted both claims")
}

// A launch this daemon makes counts from its own start, so it leaves a complete count complete.
func TestALaunchOfThisDaemonLeavesACompleteCountComplete(t *testing.T) {
	t.Parallel()
	g, tester, implementer := beforeTheBroker(t)
	r2 := restartedUnder(t, g, dispatchBroker(testTransitionToken), tester, implementer)
	drained(adoptedAndObserved(t, g, r2, tester, implementer))
	if got := r2.DispatchTokens(); !got.Complete || got.LiveLaunches != 2 {
		t.Fatalf("after adopting and reading both claims the count is %+v, want 2 and complete", got)
	}
	resumedInto(t, g, r2, tester)
	if got := r2.DispatchTokens(); !got.Complete || got.LiveLaunches != 2 || got.TransitionLaunches != 1 {
		t.Fatalf("after this daemon's launch into the tester's kept pod the count is %+v, want 2, complete, and 1 transition launch", got)
	}
}

// A launch this daemon makes counts from its own start, so it completes the count for an adopted
// claim that no observation has read yet.
func TestALaunchOfThisDaemonCompletesAnUnreadClaim(t *testing.T) {
	t.Parallel()
	g, tester, implementer := beforeTheBroker(t)
	r2 := restartedUnder(t, g, dispatchBroker(testTransitionToken), tester, implementer)
	known := []runtime.Known{{Claim: tester.Claim, Locator: &tester}, {Claim: implementer.Claim, Locator: &implementer}}
	if err := r2.ReconcileOrphans(g.ctx, known, time.Hour); err != nil {
		t.Fatal(err)
	}
	resumedInto(t, g, r2, tester)
	if got := r2.DispatchTokens(); got.Complete {
		t.Fatalf("with the implementer adopted and not read the count is %+v, complete", got)
	}
	resumedInto(t, g, r2, implementer)
	if got := r2.DispatchTokens(); !got.Complete || got.LiveLaunches != 2 || got.TransitionLaunches != 2 {
		t.Fatalf("after this daemon launched both adopted claims, with no observation, the count is %+v, want 2, complete, and 2 transition launches", got)
	}
}

// The minute sweep reads its claims before it reconciles, so it can adopt a claim's earlier
// locator after a relaunch let the claim go (forget) and before the relaunch records its own. A
// relaunch whose pod ended records its locator with no start (Launch's ended path, which calls
// join alone), and that leaves no unread entry of the earlier locator to keep the count
// incomplete until the next restart.
func TestARelaunchAfterAStaleAdoptionLeavesNoUnreadClaim(t *testing.T) {
	t.Parallel()
	g, tester, _ := beforeTheBroker(t)
	r2 := restartedUnder(t, g, dispatchBroker(testTransitionToken), tester)
	r2.forget(tester.Claim)
	if err := r2.ReconcileOrphans(g.ctx, []runtime.Known{{Claim: tester.Claim, Locator: &tester}}, time.Hour); err != nil {
		t.Fatal(err)
	}
	if got := r2.DispatchTokens(); got.Complete {
		t.Fatalf("with the earlier locator adopted and not read the count is %+v, complete", got)
	}
	relaunched := tester
	relaunched.Incarnation = tester.Incarnation + "-relaunched"
	r2.join(relaunched)
	if got := r2.DispatchTokens(); !got.Complete {
		t.Fatalf("after the relaunch recorded its own locator the count is %+v, not complete: the earlier locator's unread entry is left", got)
	}
}
