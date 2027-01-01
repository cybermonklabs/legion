package supervise

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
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
		// The launcher runs the agent and opens its conversation, so the agent names no file.
		launcherRuns bool
		want         claim.Refusal
	}{
		{name: "a file under the pane's own home", dirs: ompDirs, file: paneHome + "/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"},
		{name: "a Claude Code claim's file under its own Claude Code directory", dirs: claudeDirs, file: claimsClaude + "/projects/-w/5f0c2a.jsonl"},
		{name: "a file under none of them", dirs: ompDirs, file: "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl",
			want: claim.SessionFileOutsideThePanesData("/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl", ompDirs)},
		{name: "a home whose name begins with the pane's", dirs: ompDirs, file: paneHome + "-2/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl",
			want: claim.SessionFileOutsideThePanesData(paneHome+"-2/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl", ompDirs)},
		{name: "no session file at all", dirs: ompDirs, file: "", want: claim.SessionFileUnnamed(ompDirs)},
		{name: "no session file at all, of an agent that a launcher runs", dirs: claudeDirs, launcherRuns: true},
		{name: "a file under none of them, of an agent that a launcher runs", dirs: ompDirs, file: "/home/legion/x.jsonl", launcherRuns: true,
			want: claim.SessionFileOutsideThePanesData("/home/legion/x.jsonl", ompDirs)},
		{name: "a file under none of them, with no pane user", file: "/home/legion/.omp/agent/sessions/--w--/2026-11-16T10-00-00-000Z_ses_implementer.jsonl"},
		{name: "no session file at all, with no pane user"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newHarness(t)
			broker := h.withSecrets()
			h.m.deps.PaneDataDirs = func(Claim) []string { return tc.dirs }
			h.launch()
			h.helloWithIdentity()
			h.m.deps.AgentRun = func(claim.Token, uint64) bool { return tc.launcherRuns }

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
