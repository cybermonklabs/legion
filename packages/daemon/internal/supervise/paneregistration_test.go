package supervise

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
)

const (
	paneHome     = "/home/legion-pane"
	paneData     = "/home/legion-pane-data/.local/share"
	claimsClaude = "/legion/state/claude/legion-legion-legion-209-implementer"
)

func TestARegistrationUnderAPaneUserNamesOnlyThePanesOwnData(t *testing.T) {
	t.Parallel()
	ompDirs := []string{paneHome, paneData}
	claudeDirs := []string{paneHome, paneData, claimsClaude}
	for _, tc := range []struct {
		name string
		dirs []string
		file string
		want claim.Refusal
	}{
		{name: "a file under the pane's own home", dirs: ompDirs, file: paneHome + "/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"},
		{name: "a Claude Code claim's file under its own Claude Code directory", dirs: claudeDirs, file: claimsClaude + "/projects/-w/5f0c2a.jsonl"},
		{name: "a file under none of them", dirs: ompDirs, file: "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl",
			want: claim.SessionFileOutsideThePanesData("/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl", ompDirs)},
		{name: "a home whose name begins with the pane's", dirs: ompDirs, file: paneHome + "-2/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl",
			want: claim.SessionFileOutsideThePanesData(paneHome+"-2/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl", ompDirs)},
		{name: "no session file at all", dirs: ompDirs, file: "", want: claim.SessionFileUnnamed(ompDirs)},
		{name: "a file under none of them, with no pane user", file: "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"},
		{name: "no session file at all, with no pane user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			broker := h.withSecrets()
			h.m.deps.PaneDataDirs = func(Claim) []string { return tc.dirs }
			h.launch()
			h.helloWithIdentity()

			err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: tc.file,
				CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})

			if tc.want == (claim.Refusal{}) {
				if err != nil {
					t.Fatalf("registering %s = %v, want it recorded", tc.file, err)
				}
				if c := h.claim(); c.Session != session || c.SessionFile != tc.file {
					t.Fatalf("the claim records %q and %q, want %q and %q", c.Session, c.SessionFile, session, tc.file)
				}
				return
			}
			var refusal claim.Refusal
			if !errors.As(err, &refusal) || refusal != tc.want || refusal.Status != http.StatusBadRequest {
				t.Fatalf("registering %q = %v, want %v", tc.file, err, tc.want)
			}
			if c := h.claim(); c.Session != "" || c.SessionFile != "" || c.CapabilityHash != nil {
				t.Fatalf("the refused registration left the claim recording %q, %q and capability %x", c.Session, c.SessionFile, c.CapabilityHash)
			}
			if enrolled := broker.enrolled(); len(enrolled) != 0 {
				t.Fatalf("the refused registration enrolled %+v", enrolled)
			}
		})
	}

	t.Run("a re-registration naming a file under none of them", func(t *testing.T) {
		recorded := paneHome + "/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"
		outside := "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"
		h := newHarness(t)
		h.m.deps.PaneDataDirs = func(Claim) []string { return ompDirs }
		h.launch()
		h.connect()
		h.must(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: recorded,
			CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract})

		err := h.handle(RequestRegister{Claim: h.token, Generation: h.generation(), Session: session, SessionFile: outside,
			CapabilityHash: []byte("again"), PluginContract: h.deps.PluginContract})

		var refusal claim.Refusal
		if want := claim.SessionFileOutsideThePanesData(outside, ompDirs); !errors.As(err, &refusal) || refusal != want {
			t.Fatalf("re-registering %q = %v, want %v", outside, err, want)
		}
		if c := h.claim(); c.SessionFile != recorded {
			t.Fatalf("the refused re-registration left the claim recording %q, want the file it recorded, %q", c.SessionFile, recorded)
		}
	})
}

type registrationRuntime struct {
	runtime.Runtime
	prepare func(runtime.SessionAdoption) (func(context.Context) error, error)
}

func (r registrationRuntime) PrepareSessionAdoption(_ context.Context, adoption runtime.SessionAdoption) (func(context.Context) error, error) {
	return r.prepare(adoption)
}

func TestSessionAdoptionIsRuntimeAgnosticAndPrecedesRegistrationNotice(t *testing.T) {
	t.Parallel()
	const native = "01991617-91b2-7000-8000-000000000007"
	const transcript = "/state/codex/legion-LEGION-209-implementer/7/sessions/rollout-" + native + ".jsonl"
	h := newBareHarness(t)
	c := queuedClaim()
	c.State, c.Generation, c.SessionRun.Backend = StateShimConnected, 7, runtime.BackendOmp
	c.Locator = &runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: c.Token, Incarnation: "adoption-pod/7",
		Sandbox: &runtime.SandboxLocator{Namespace: "legion", Name: "claim-pod", PodUID: "adoption-pod",
			Container: runtime.IssuePodContainer, Generation: 7}}
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	brokerError := errors.New("broker refused the native thread registration")
	var prepared, issued, notified int
	h.deps.Registered = func(_ context.Context, got Claim) {
		notified++
		if issued != 2 || got.Session != native || got.SessionFile != transcript || got.Generation != 7 {
			t.Fatalf("registration notice before successful activation: %+v, activation attempts %d", got, issued)
		}
	}
	h.deps.Runtime = registrationRuntime{Runtime: h.rt, prepare: func(adoption runtime.SessionAdoption) (func(context.Context) error, error) {
		prepared++
		loc := adoption.Locator
		if loc.Claim != c.Token || loc.Incarnation != "adoption-pod/7" || loc.Runtime != runtime.RuntimeSandbox ||
			adoption.Generation != 7 || adoption.Backend != runtime.BackendOmp {
			t.Fatalf("prepared %+v, want the current launch of %s", adoption, c.Token)
		}
		if adoption.PreviousSessionFile != h.store.load(c.Token).SessionFile {
			t.Fatalf("prepared with previous transcript %q, want the claim's durable transcript", adoption.PreviousSessionFile)
		}
		if adoption.Session != native || adoption.SessionFile != transcript {
			return nil, claim.SameAgentRefusal
		}
		return func(context.Context) error {
			adopted := h.store.load(c.Token)
			if adopted.State != StateRegistered || adopted.Session != native || adopted.SessionFile != transcript ||
				adopted.Generation != 7 || string(adopted.CapabilityHash) != "capability" {
				t.Fatalf("issued the registration before durable adoption: %+v", adopted)
			}
			issued++
			if issued == 1 {
				return brokerError
			}
			return nil
		}, nil
	}}
	h.start(c)
	req := RequestRegister{Claim: c.Token, Generation: 7, Session: native, SessionFile: transcript,
		CapabilityHash: []byte("capability"), PluginContract: h.deps.PluginContract}
	stale := req
	stale.Generation = 6
	if err := h.handle(stale); !errors.Is(err, claim.StaleGeneration) {
		t.Fatalf("stale generation: %v", err)
	}
	foreign := req
	foreign.Claim = testerToken
	if err := h.handle(foreign); err == nil {
		t.Fatal("another claim registered in this machine")
	}
	if prepared != 0 {
		t.Fatalf("the stale generation or foreign claim reached the runtime %d times", prepared)
	}
	wrong := req
	wrong.Session = "01991617-91b2-7000-8000-000000000008"
	if err := h.handle(wrong); !errors.Is(err, claim.SameAgentRefusal) {
		t.Fatalf("foreign thread: %v", err)
	}
	if got := h.store.load(c.Token); got.State != StateShimConnected || got.Session != "" || got.SessionFile != "" ||
		len(got.CapabilityHash) != 0 || issued != 0 || notified != 0 {
		t.Fatalf("a foreign thread changed the claim or obtained a registration: %+v, issued=%d", got, issued)
	}
	if err := h.handle(req); !errors.Is(err, brokerError) {
		t.Fatalf("registration without a broker credential = %v, want the broker failure", err)
	}
	h.must(req)
	if issued != 2 || notified != 1 {
		t.Fatalf("the session made %d issuance attempts and %d notices, want one failure and one announced retry", issued, notified)
	}
	wrongFile := req
	wrongFile.SessionFile += ".different"
	if err := h.handle(wrongFile); !errors.Is(err, claim.SameAgentRefusal) {
		t.Fatalf("changing the adopted transcript at registration: %v", err)
	}
	if got := h.store.load(c.Token).SessionFile; got != transcript {
		t.Fatalf("the claim adopted the wrong transcript %s", got)
	}
}

type codexFreshLaunchSpecs struct{}

func (codexFreshLaunchSpecs) SpawnSpec(context.Context, Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Backend: runtime.BackendCodex}, nil
}

func TestCodexOperatorFreshLaunchScopeSurvivesUnregisteredRetry(t *testing.T) {
	h := newBareHarness(t)
	h.deps.Specs = codexFreshLaunchSpecs{}
	c := queuedClaim()
	c.State, c.Generation = StateFailed, 7
	if _, err := h.store.PutClaim(h.ctx, c); err != nil {
		t.Fatal(err)
	}
	h.start(c)
	if _, err := h.m.PrepareAskedRetry(h.ctx, AskedByOperator, true); err != nil {
		t.Fatal(err)
	}
	h.restart()

	h.must(RequestRetry{Claim: c.Token, FreshSession: true})
	first := h.wantCalls("Spawn", 1)[0].Spec
	h.observe(runtime.Gone)
	next := h.wantCalls("Spawn", 2)[1].Spec
	for _, spec := range []runtime.SpawnSpec{first, next} {
		home, err := runtime.CodexHome("/claim", spec)
		if err != nil || home != "/claim/8" {
			t.Fatalf("Codex launch generation %d selected home %q (%v), want /claim/8", spec.Generation, home, err)
		}
		env := (runtime.CodexInstall{}).Environment("/claim/home", "/prompt", spec)
		if !slices.Contains(env, "LEGION_CODEX_FRESH_GENERATION=8") {
			t.Fatalf("Codex launch generation %d did not carry the authorized fresh generation 8", spec.Generation)
		}
	}
	if next.Generation != 9 {
		t.Fatalf("implicit retry generation = %d, want 9", next.Generation)
	}
}

func TestAStaleReregistrationWithSessionAdoptionHoldsOverProtectedWorkAndRefreshesOnceSettled(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		setup   func(*holdRig) ActivityReport
		hold    RefreshHold
		readErr error
	}{
		{
			name: "background",
			setup: func(r *holdRig) ActivityReport {
				r.reportActivity("async-job")
				return ActivityReport{At: r.clock.Now(), Kinds: []string{"async-job"}}
			},
			hold: HoldBackground,
		},
		{
			name:  "unreported",
			setup: func(*holdRig) ActivityReport { return ActivityReport{} },
			hold:  HoldUnreported,
		},
		{
			name: "read-failed",
			setup: func(r *holdRig) ActivityReport {
				r.reportActivity()
				r.store.fail("ClaimActivity", errActivityRead)
				return ActivityReport{}
			},
			hold:    HoldReadFailed,
			readErr: errActivityRead,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newHoldRig(t, StateIdle)
			r.queueTask()
			seen := tc.setup(r)
			r.mark()

			generation := r.generation()
			wantGen := generation
			wantLoc := r.kept
			wantContract := staleContract
			wantCap := "re-registered"
			wantState := StateIdle
			var prepared, activated, notified int

			r.m.mu.Lock()
			r.m.deps.Runtime = registrationRuntime{Runtime: r.rt, prepare: func(adoption runtime.SessionAdoption) (func(context.Context) error, error) {
				prepared++
				if adoption.Locator != wantLoc || adoption.Generation != wantGen ||
					adoption.Session != session || adoption.SessionFile != sessionFile ||
					adoption.PreviousSessionFile != sessionFile {
					t.Fatalf("prepared adoption %+v, want launch %+v generation %d session %q file %q",
						adoption, wantLoc, wantGen, session, sessionFile)
				}
				return func(context.Context) error {
					stored := r.store.load(r.token)
					if stored.State != wantState || stored.Generation != wantGen ||
						stored.Session != session || stored.SessionFile != sessionFile ||
						stored.PluginContract != wantContract || string(stored.CapabilityHash) != wantCap {
						t.Fatalf("activation observed claim %+v, want state %s generation %d session %q file %q contract %d capability %q",
							stored, wantState, wantGen, session, sessionFile, wantContract, wantCap)
					}
					if notified != activated {
						t.Fatalf("registration notice ran before activation: activated=%d notified=%d", activated, notified)
					}
					activated++
					return nil
				}, nil
			}}
			r.m.deps.Registered = func(_ context.Context, got Claim) {
				if activated != notified+1 {
					t.Fatalf("registration notice ran without prior activation: activated=%d notified=%d", activated, notified)
				}
				stored := r.store.load(r.token)
				if got.Generation != wantGen || got.Session != session || got.SessionFile != sessionFile ||
					got.PluginContract != wantContract || string(got.CapabilityHash) != wantCap ||
					stored.Generation != wantGen || stored.Session != session || stored.SessionFile != sessionFile {
					t.Fatalf("registration notice observed %+v (stored %+v), want generation %d session %q file %q contract %d capability %q",
						got, stored, wantGen, session, sessionFile, wantContract, wantCap)
				}
				notified++
			}
			r.m.mu.Unlock()

			err := r.handle(RequestRegister{
				Claim: r.token, Generation: generation, Session: session, SessionFile: sessionFile,
				CapabilityHash: []byte(wantCap), PluginContract: staleContract,
			})
			if err != nil {
				t.Fatalf("held stale re-registration with adoption = %v, want nil", err)
			}
			if prepared != 1 || activated != 1 || notified != 1 {
				t.Fatalf("held stale re-registration ran prepare=%d activate=%d notify=%d, want 1 each", prepared, activated, notified)
			}
			r.wantHeld(tc.hold, "registration", seen, tc.readErr)

			if tc.readErr != nil {
				r.store.fail("ClaimActivity", nil)
			}
			r.advance(time.Second)
			if err := r.reportsThroughTheMachine(); err != nil {
				t.Fatalf("recording settled activity = %v, want nil", err)
			}
			r.wantStoredReport(ActivityReport{At: r.clock.Now()})

			holdLinesBefore := len(r.records.of(holdLine))
			r.pass("sweep")
			r.gate.wantAsks(t, "settled sweep after held adoption", refreshAsks{asked: 1, granted: 1})
			waiting := r.wantWaitingWake(WakePluginRefresh)
			r.advance(waiting.At.Sub(r.clock.Now()))

			r.wantStarts(r.token, r.started+1)
			resumes := r.wantCalls("Resume", 1)
			resumed := resumes[0]
			if resumed.Previous == nil || *resumed.Previous != r.kept ||
				resumed.Spec.Generation != generation+1 ||
				resumed.Spec.ResumeSessionFile != sessionFile || resumed.Spec.ResumeSessionID != session {
				t.Fatalf("refresh resumed %+v after %+v, want generation %d session %q file %q after %+v",
					resumed.Spec, resumed.Previous, generation+1, session, sessionFile, r.kept)
			}
			c := r.claim()
			if c.State != StateLaunching || c.Generation != generation+1 ||
				c.Session != session || c.SessionFile != sessionFile ||
				c.PluginRelaunchFor != refreshContract || c.Budgets != (Budgets{}) {
				t.Fatalf("after settled refresh claim is %+v, want launching generation %d session %q file %q marked for %d with zero budgets",
					c, generation+1, session, sessionFile, refreshContract)
			}
			if p := c.Pending; p == nil || p.ID != r.task || !p.DeliveredAt.IsZero() || p.Interrupted {
				t.Fatalf("after settled refresh pending task is %+v, want %s kept unsent and un-interrupted", p, r.task)
			}
			r.gate.wantAsks(t, "credit returned after settled refresh", refreshAsks{asked: 1, granted: 1, released: 1})
			if got := len(r.records.of(holdLine)); got != holdLinesBefore {
				t.Fatalf("settled refresh logged %d extra hold lines, want 0", got-holdLinesBefore)
			}

			r.pass("sweep")
			r.wantStarts(r.token, r.started+1)
			r.wantCalls("Resume", 1)
			r.wantBudgets(Budgets{})

			wantGen = generation + 1
			wantLoc = r.locator()
			wantContract = refreshContract
			wantCap = "refreshed"
			wantState = StateRegistered
			r.connect()
			r.must(RequestRegister{
				Claim: r.token, Generation: generation + 1, Session: session, SessionFile: sessionFile,
				CapabilityHash: []byte(wantCap), PluginContract: refreshContract,
			})
			if prepared != 2 || activated != 2 || notified != 2 {
				t.Fatalf("refreshed launch adoption ran prepare=%d activate=%d notify=%d, want 2 each", prepared, activated, notified)
			}
			r.ready()
			prompts := r.wantPrompts(r.prompted + 1)
			if got := prompts[r.prompted].DeliveryID; got != r.task {
				t.Fatalf("refreshed session received delivery %q, want preserved task %q", got, r.task)
			}
			if after := r.claim(); after.PluginContract != refreshContract || after.PluginRelaunchFor != 0 || after.Budgets != (Budgets{}) {
				t.Fatalf("after refreshed registration claim is %+v, want contract %d with zero mark and budgets", after, refreshContract)
			}
		})
	}
}

func TestAStaleReregistrationWithSessionAdoptionOverSettledWorkRefusesBeforeActivation(t *testing.T) {
	t.Parallel()
	r := newHoldRig(t, StateIdle)
	r.queueTask()
	r.reportActivity()
	r.mark()

	generation := r.generation()
	var prepared, activated, notified int
	r.m.mu.Lock()
	r.m.deps.Runtime = registrationRuntime{Runtime: r.rt, prepare: func(adoption runtime.SessionAdoption) (func(context.Context) error, error) {
		prepared++
		if adoption.Locator != r.kept || adoption.Generation != generation ||
			adoption.Session != session || adoption.SessionFile != sessionFile ||
			adoption.PreviousSessionFile != sessionFile {
			t.Fatalf("prepared adoption %+v, want launch %+v generation %d session %q file %q",
				adoption, r.kept, generation, session, sessionFile)
		}
		return func(context.Context) error {
			activated++
			return nil
		}, nil
	}}
	r.m.deps.Registered = func(context.Context, Claim) { notified++ }
	r.m.mu.Unlock()

	var refusal claim.Refusal
	err := r.reregister()
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
		t.Fatalf("settled stale re-registration with adoption = %v, want refusal naming %d and %d", err, staleContract, refreshContract)
	}
	if prepared != 1 || activated != 0 || notified != 0 {
		t.Fatalf("settled stale re-registration ran prepare=%d activate=%d notify=%d, want 1, 0, 0", prepared, activated, notified)
	}

	r.wantRelaunchedAtItsWake(WakeLaunch)
	resumed := r.wantCalls("Resume", 1)[0]
	if resumed.Previous == nil || *resumed.Previous != r.kept ||
		resumed.Spec.Generation != generation+1 ||
		resumed.Spec.ResumeSessionFile != sessionFile || resumed.Spec.ResumeSessionID != session {
		t.Fatalf("settled re-registration resumed %+v after %+v, want generation %d session %q file %q after %+v",
			resumed.Spec, resumed.Previous, generation+1, session, sessionFile, r.kept)
	}
	c := r.claim()
	if c.State != StateLaunching || c.Generation != generation+1 ||
		c.Session != session || c.SessionFile != sessionFile ||
		c.PluginRelaunchFor != refreshContract || c.Budgets != (Budgets{}) {
		t.Fatalf("after settled re-registration claim is %+v, want launching generation %d marked for %d with zero budgets",
			c, generation+1, refreshContract)
	}
	if p := c.Pending; p == nil || p.ID != r.task || !p.DeliveredAt.IsZero() || p.Interrupted {
		t.Fatalf("after settled re-registration pending task is %+v, want %s kept unsent and un-interrupted", p, r.task)
	}
}

func TestAStaleFirstRegistrationWithSessionAdoptionRefusesBeforeActivation(t *testing.T) {
	t.Parallel()
	h := pacedHarness(t, wakeRate)
	h.m.deps.PluginContract = refreshContract
	h.m.deps.PluginRelaunchable = true
	h.launch()
	h.connect()

	generation := h.generation()
	kept := h.locator()
	var prepared, activated, notified int
	h.m.mu.Lock()
	h.m.deps.Runtime = registrationRuntime{Runtime: h.rt, prepare: func(adoption runtime.SessionAdoption) (func(context.Context) error, error) {
		prepared++
		if adoption.Locator != kept || adoption.Generation != generation ||
			adoption.Session != session || adoption.SessionFile != sessionFile ||
			adoption.PreviousSessionFile != "" {
			t.Fatalf("prepared initial adoption %+v, want launch %+v generation %d session %q file %q with empty previous file",
				adoption, kept, generation, session, sessionFile)
		}
		return func(context.Context) error {
			activated++
			return nil
		}, nil
	}}
	h.m.deps.Registered = func(context.Context, Claim) { notified++ }
	h.m.mu.Unlock()

	var refusal claim.Refusal
	err := h.handle(RequestRegister{
		Claim: h.token, Generation: generation, Session: session, SessionFile: sessionFile,
		CapabilityHash: []byte("capability"), PluginContract: staleContract,
	})
	if !errors.As(err, &refusal) || refusal != claim.StalePluginContract(staleContract, refreshContract) {
		t.Fatalf("stale initial registration with adoption = %v, want refusal naming %d and %d", err, staleContract, refreshContract)
	}
	if prepared != 1 || activated != 0 || notified != 0 {
		t.Fatalf("stale initial registration ran prepare=%d activate=%d notify=%d, want 1, 0, 0", prepared, activated, notified)
	}

	waiting := h.wantWaitingWake(WakeLaunch)
	h.observe(runtime.Gone)
	h.wantWakeDueAt(waiting)
	h.advance(waiting.At.Sub(h.clock.Now()))
	h.wantState(StateLaunching)
	h.wantStarts(h.token, 2)
	h.wantBudgets(Budgets{})
	if got := h.claim().PluginRelaunchFor; got != refreshContract {
		t.Fatalf("relaunched claim marked for %d, want %d", got, refreshContract)
	}
	if lines := h.records.of(holdLine); len(lines) != 0 {
		t.Fatalf("logged %d hold lines, want 0 for stale initial registration", len(lines))
	}
}
