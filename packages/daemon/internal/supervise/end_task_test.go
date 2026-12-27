package supervise

import (
	"context"
	"errors"
	"fmt"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const endTaskText = "carry the phase on"

func readyWithAPhaseTask(t *testing.T, h *harness) string {
	t.Helper()
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: endTaskText, Phase: phase.Implementing})
	p := h.claim().Pending
	if p == nil || p.Task != endTaskText {
		t.Fatalf("control: the ready claim holds %+v, want the task of its phase", p)
	}
	return p.ID
}

type harnessPreflightRuntime struct {
	runtime.Runtime
	refusal error
	before  runtime.Locator
	next    uint64
}

func (r *harnessPreflightRuntime) PrepareHarnessStart(_ context.Context, previous runtime.Locator, generation uint64, _ func(context.Context) (runtime.Backend, error)) (func(context.Context) context.Context, func(), error) {
	r.before, r.next = previous, generation
	if r.refusal != nil {
		return nil, nil, r.refusal
	}
	return func(ctx context.Context) context.Context { return ctx }, func() {}, nil
}

func TestARefusedHarnessPreparationLeavesTheRegisteredGenerationUsable(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	before := h.claim()
	bad := errors.New("the selected harness could not be fetched")
	rt := &harnessPreflightRuntime{Runtime: h.rt, refusal: bad}
	h.m.deps.Runtime = rt
	starts, resumes, stops := len(h.calls("Spawn")), len(h.calls("Resume")), len(h.calls("Stop"))
	if err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin); !errors.Is(err, bad) {
		t.Fatalf("relaunch with the unavailable executable returned %v", err)
	}
	if rt.before.Incarnation != before.Locator.Incarnation || rt.next != before.Generation+1 {
		t.Fatalf("preflight was given %+v and generation %d, want the replacement of %+v", rt.before, rt.next, before.Locator)
	}
	for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
		if after.State != before.State || after.Generation != before.Generation || after.Locator == nil ||
			after.Locator.Incarnation != before.Locator.Incarnation || string(after.BootTokenHash) != string(before.BootTokenHash) ||
			string(after.CapabilityHash) != string(before.CapabilityHash) || after.Session != before.Session {
			t.Fatalf("the refused candidate changed the serving generation: before %+v, after %+v", before, after)
		}
	}
	h.wantCalls("Spawn", starts)
	h.wantCalls("Resume", resumes)
	h.wantCalls("Stop", stops)
	rt.refusal = nil
	if err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin); err != nil {
		t.Fatalf("relaunch after restoring the executable: %v", err)
	}
	h.wantCalls("Resume", resumes+1)
	h.wantCalls("Stop", stops)
	if after := h.claim(); after.Generation != before.Generation+1 || after.State != StateLaunching {
		t.Fatalf("recovered candidate did not start the next generation: %+v", after)
	}
}

func TestUnconfirmedReplacementWithoutPreflightSnapshotDoesNotStopOrRetry(t *testing.T) {
	t.Parallel()
	h := newHarness(t)
	h.reach(StateIdle)
	before := h.claim()
	stops, resumes, spawns := len(h.calls("Stop")), len(h.calls("Resume")), len(h.calls("Spawn"))
	h.rt.OnResume = func(context.Context) error { return runtime.ErrHarnessUnconfirmed }
	if err := h.m.launchNow(h.ctx, false, false, false, noEnd); !errors.Is(err, runtime.ErrHarnessUnconfirmed) {
		t.Fatalf("unconfirmed launch returned %v", err)
	}
	h.wantCalls("Stop", stops)
	h.wantCalls("Resume", resumes+1)
	h.wantCalls("Spawn", spawns)
	h.wantState(StateFailed)
	after := h.claim()
	if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Locator != nil {
		t.Fatal("an unconfirmed replacement must not open a blank session or report a live process")
	}
}

func TestOnlyAnExplicitHarnessPrecommitRefusalRestoresTheServingGeneration(t *testing.T) {
	t.Parallel()
	for _, preserved := range []bool{true, false} {
		t.Run(fmt.Sprintf("preserved=%t", preserved), func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			generation := h.generation()
			h.m.claim.Locator = &runtime.Locator{
				Runtime: runtime.RuntimeSandbox, Claim: h.token, Incarnation: runtime.SandboxIncarnation("pod-uid", generation),
				Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "pod", PodUID: "pod-uid", Container: runtime.IssuePodContainer, Generation: generation},
			}
			before := h.claim()
			h.m.deps.Runtime = &harnessPreflightRuntime{Runtime: h.rt}
			bad := fmt.Errorf("candidate session proof failed: %w", runtime.ErrSessionFileMissing)
			h.rt.OnResume = func(context.Context) error {
				if preserved {
					return &runtime.HarnessStartPreserved{Previous: *before.Locator, Cause: bad}
				}
				return errors.Join(runtime.ErrHarnessUnconfirmed, bad)
			}
			stops := len(h.calls("Stop"))
			err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin)
			if err == nil {
				t.Fatalf("the candidate refusal returned %v", err)
			}
			if !preserved {
				h.wantCalls("Stop", stops)
				h.wantState(StateFailed)
				if h.claim().Session != before.Session || h.claim().SessionFile != before.SessionFile || h.claim().Locator != nil {
					t.Fatal("an uncertain replacement must preserve the recorded session, not assert a surviving process")
				}
				return
			}
			for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
				if after.Generation != before.Generation || after.State != before.State ||
					after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
					string(after.CapabilityHash) != string(before.CapabilityHash) ||
					string(after.BootTokenHash) != string(before.BootTokenHash) {
					t.Fatalf("the precommit refusal did not preserve the serving registration: before %+v, after %+v", before, after)
				}
			}
			h.wantCalls("Stop", stops)
		})
	}
}

func TestLateHarnessFailureResumesTheSameSessionWithANewBootToken(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"available", nil},
		{"transcript unavailable", runtime.ErrSessionFileMissing},
		{"credential refused", errors.New("credential refused")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			checkLateHarnessRecovery(t, tc.err)
		})
	}
}

func checkLateHarnessRecovery(t *testing.T, recoveryFault error) {
	t.Helper()
	h := newHarness(t)
	h.reach(StateIdle)
	gen := h.generation()
	h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
		Incarnation: runtime.SandboxIncarnation("pod", gen),
		Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: gen}}
	if err := h.m.claim.Locator.Validate(); err != nil {
		t.Fatal(err)
	}
	before := h.claim()
	h.m.deps.Runtime = &harnessPreflightRuntime{Runtime: h.rt}
	failure := &runtime.HarnessStartRecovery{
		Cause: runtime.ErrSessionFileMissing, Claim: h.token, PodUID: "pod", LauncherID: "launcher",
		FailedGeneration: gen + 1, Receipt: shimwire.LauncherHarnessRecovery{ID: "held", StoppedGeneration: gen},
	}
	attempts := 0
	h.rt.OnResume = func(ctx context.Context) error {
		attempts++
		if attempts == 1 {
			return failure
		}
		if runtime.HarnessRecoveryFrom(ctx) != failure {
			t.Fatal("the retry lost the executable held by the previous launcher")
		}
		return recoveryFault
	}
	starts, resumes := len(h.calls("Spawn")), len(h.calls("Resume"))
	err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin)
	if !errors.Is(err, recoveryFault) {
		t.Fatal(err)
	}
	h.wantCalls("Spawn", starts)
	h.wantCalls("Resume", resumes+2)
	calls := h.calls("Resume")[resumes:]
	failed, recovered := calls[0].Spec, calls[1].Spec
	if failed.BootToken == recovered.BootToken || recovered.BootToken == "" || recovered.Generation != gen+2 ||
		failed.ResumeSessionFile != recovered.ResumeSessionFile || failed.ResumeSession != recovered.ResumeSession {
		t.Fatal("the recovery reused the failed credentials, changed generation order or abandoned the session")
	}
	for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
		if recoveryFault != nil {
			if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Locator != nil ||
				after.State != StateFailed || len(after.BootTokenHash) != 0 || len(after.CapabilityHash) != 0 {
				t.Fatal("a refused recovery changed the session or left a launch credential active")
			}
			continue
		}
		if after.Session != before.Session || after.SessionFile != before.SessionFile || after.Locator == nil ||
			after.Generation != recovered.Generation || string(after.BootTokenHash) != string(HashBootToken(recovered.BootToken)) {
			t.Fatal("the recorded generation does not resume the serving session with its new credentials")
		}
	}
}

func TestASelectedReplacementWithNoRuntimeStartKeepsTheServingClaim(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"read spec", "hold session"} {
		t.Run(fault, func(t *testing.T) {
			t.Parallel()
			h := newHarness(t)
			h.reach(StateIdle)
			h.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: h.token,
				Incarnation: runtime.SandboxIncarnation("pod", h.generation()),
				Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: h.generation()}}
			before := h.claim()
			h.m.deps.Runtime = &harnessPreflightRuntime{Runtime: h.rt}
			broken := errors.New("candidate dependency is unavailable")
			if fault == "read spec" {
				h.specs.err = broken
			} else {
				h.m.heldNames = nil
				h.store.fail("HoldSessions", broken)
			}
			starts, resumes, stops := len(h.calls("Spawn")), len(h.calls("Resume")), len(h.calls("Stop"))
			if err := h.m.launchNow(h.ctx, false, false, false, endStalePlugin); !errors.Is(err, broken) {
				t.Fatalf("relaunch answered %v", err)
			}
			h.wantCalls("Spawn", starts)
			h.wantCalls("Resume", resumes)
			h.wantCalls("Stop", stops)
			for _, after := range []Claim{h.claim(), h.store.load(h.token)} {
				if after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
					after.Generation != before.Generation || after.State != before.State {
					t.Fatalf("serving claim changed after candidate dependency refusal: %+v", after)
				}
			}
		})
	}
}

func TestASelectedClaudeProfileChangeKeepsTheServingSessionUntilItCanEnd(t *testing.T) {
	t.Parallel()
	r := newProfileRig(t, runtime.BackendClaude, "old")
	r.reach(StateIdle)
	r.m.claim.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: r.token,
		Incarnation: runtime.SandboxIncarnation("pod", r.generation()),
		Sandbox:     &runtime.SandboxLocator{Namespace: "test", Name: "test", PodUID: "pod", Container: runtime.IssuePodContainer, Generation: r.generation()}}
	before := r.claim()
	r.m.deps.Runtime = &harnessPreflightRuntime{Runtime: r.rt}
	r.profiles.set("new")
	starts, stops := len(r.calls("Spawn")), len(r.calls("Stop"))
	if err := r.m.launchNow(r.ctx, false, false, false, endStalePlugin); err == nil {
		t.Fatal("changed Claude profile replaced the serving session")
	}
	r.wantCalls("Spawn", starts)
	r.wantCalls("Stop", stops)
	for _, after := range []Claim{r.claim(), r.store.load(r.token)} {
		if after.Locator == nil || after.Locator.Incarnation != before.Locator.Incarnation ||
			after.Generation != before.Generation || after.State != before.State ||
			after.Session != before.Session || after.SessionFile != before.SessionFile {
			t.Fatalf("session changed before its previous claim naturally released: before %+v after %+v", before, after)
		}
	}
}

func TestEveryEndOfASessionKeepsOrRetiresThePhaseTaskByWhoEndsIt(t *testing.T) {
	t.Parallel()
	ofClaim := func(c Claim, end func(h *harness)) func(t *testing.T) (*harness, string) {
		return func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, c)
			held := readyWithAPhaseTask(t, h)
			end(h)
			return h, held
		}
	}
	askStop := func(h *harness) { h.must(RequestStop{Claim: h.token, By: AskedByOperator}) }
	ownExit := func(h *harness) { h.exit() }
	closeTree := func(h *harness) { h.must(RequestTreeClose{Claim: h.token}) }
	daemonEnds := func(h *harness) { h.must(RequestEnd{Claim: h.token, Reason: "the issue moved to backlog"}) }
	for _, row := range []struct {
		name string
		end  func(t *testing.T) (*harness, string)
		kept bool
	}{
		{name: "a worker's stop", end: ofClaim(queuedClaim(), askStop), kept: true},
		{name: "a worker's exit", end: ofClaim(queuedClaim(), ownExit), kept: true},
		{name: "the close of a worker's issue", end: ofClaim(queuedClaim(), func(h *harness) { h.must(RequestIssueClose{Claim: h.token}) }), kept: true},
		{name: "the close of a worker's tree", end: ofClaim(queuedClaim(), closeTree), kept: true},
		{name: "the spawn's retire of a claim it did not launch", end: func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, queuedClaim())
			h.must(RequestDeliver{Claim: h.token, Task: endTaskText, Phase: phase.Implementing})
			p := h.claim().Pending
			if p == nil {
				t.Fatal("control: the queued claim holds no task of its phase")
			}
			h.must(RequestSpawnRetire{Claim: h.token})
			return h, p.ID
		}, kept: true},
		{name: "the root's stop", end: ofClaim(rootClaim(), askStop)},
		{name: "the root's exit", end: ofClaim(rootClaim(), ownExit)},
		{name: "the close of the root's tree", end: ofClaim(rootClaim(), closeTree), kept: true},
		{name: "the operator's close of the root", end: ofClaim(rootClaim(), func(h *harness) { h.must(RequestOperatorClose{Claim: h.token}) }), kept: true},
		{name: "the daemon's end of a worker", end: ofClaim(queuedClaim(), daemonEnds)},
		{name: "the daemon's end of the root", end: ofClaim(rootClaim(), daemonEnds)},
		{name: "the daemon's end over a process a report found gone", end: func(t *testing.T) (*harness, string) {
			h := newHarnessOf(t, queuedClaim())
			held := readyWithAPhaseTask(t, h)
			h.must(StreamTurnStart{Claim: h.token})
			h.store.fail("PutDelivery", errBoom)
			gone := RuntimeObservation{Observation: runtime.Observation{Locator: h.locator(), Kind: runtime.Gone, At: h.clock.Now()}}
			if err := h.handle(gone); err == nil {
				t.Fatal("control: the death was judged whole, want the take-back the store would not write")
			}
			h.store.fail("PutDelivery", nil)
			if c := h.claim(); c.State != StateWorking || !c.ProcessGone {
				t.Fatalf("control: the claim is %s with ProcessGone %t, want working over a process reported gone", c.State, c.ProcessGone)
			}
			daemonEnds(h)
			return h, held
		}, kept: true},
		{name: "a relaunch the tree's lifecycle refuses", end: func(t *testing.T) (*harness, string) {
			store := &epochStore{epoch: 1}
			h := lifecycleHarness(t, store, queuedClaim())
			held := readyWithAPhaseTask(t, h)
			for range testLimits().PromptFailures - 1 {
				h.advance(testRPC)
				h.observe(runtime.Alive)
			}
			h.m.deps.Runtime = &reservingSuspend{Runtime: h.rt, store: store}
			h.advance(testRPC)
			if lines := h.logs.lines("ending the claim's session for the tree's close"); len(lines) != 1 {
				t.Fatalf("control: the refused relaunch logged %v, want it to end the claim's session once", lines)
			}
			return h, held
		}},
		{name: "a start whose work the issue left", end: func(t *testing.T) (*harness, string) {
			holds := true
			h := newBareHarness(t)
			stepStandsAnswering(&holds, nil)(&h.deps)
			c := queuedClaim()
			c.Generation, c.Session, c.SessionFile = 1, session, sessionFile
			if _, err := h.store.PutClaim(h.ctx, c); err != nil {
				t.Fatal(err)
			}
			h.start(c)
			storeDown := fmt.Errorf("resume %s: %w: dial tcp: connection refused", testToken, runtime.ErrSessionStore)
			h.rt.OnResume = func(context.Context) error { return storeDown }
			if err := h.handle(RequestSpawn{Claim: testToken, Start: startOfPhase}); !errors.Is(err, runtime.ErrSessionStore) {
				t.Fatalf("control: the start's resume answered %v, want the store's refusal", err)
			}
			h.must(RequestDeliver{Claim: testToken, Task: endTaskText, Phase: startOfPhase.Phase, Generation: startOfPhase.Generation})
			p := h.claim().Pending
			if p == nil {
				t.Fatal("control: the launching claim holds no task of its phase")
			}
			h.rt.OnResume = nil
			holds = false
			h.advance(sessionStoreRetry)
			if lines := h.logs.lines("ending the claim's session with no process started"); len(lines) != 1 {
				t.Fatalf("control: the retried start logged %v, want it to end the claim's session once", lines)
			}
			return h, p.ID
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h, held := row.end(t)

			want := func(when string) {
				t.Helper()
				p := h.claim().Pending
				stored, ok := h.store.delivery(h.token)
				holds := p != nil && p.ID == held
				storedHolds := ok && stored.ID == held
				switch {
				case row.kept && (!holds || !storedHolds):
					t.Errorf("%s the claim holds %+v and its row %+v (stored %t), want both to keep the task %s", when, p, stored, ok, held)
				case !row.kept && (holds || storedHolds):
					t.Errorf("%s the claim holds %+v and its row %+v (stored %t), want the task %s retired", when, p, stored, ok, held)
				}
			}
			h.wantState(StateQueued)
			want("after the end")
			h.restart()
			_ = h.handle(RequestAskedRetry{Claim: h.token, By: AskedByOperator})
			want("after a restart and the retry that follows it")
		})
	}
}
