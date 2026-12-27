package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Only process creation is simulated. Use the real supervisor, store and PostgreSQL.
type preparedActivityRuntime struct{ *fake.Runtime }

func (r preparedActivityRuntime) PrepareHarnessStart(context.Context, runtime.Locator, uint64, func(context.Context) (runtime.Backend, error)) (func(context.Context) context.Context, func(), error) {
	return func(ctx context.Context) context.Context { return ctx }, func() {}, nil
}

func (r preparedActivityRuntime) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{PhaseCommits: runtime.PhaseCommits{Known: true}}, nil
}

func TestPreparedIncumbentActivity(t *testing.T) {
	for _, mode := range []string{"replacement", "preserved", "disconnected"} {
		t.Run(mode, func(t *testing.T) {
			st := migratedStore(t)
			openRunningTree(t, st)
			ctx, cancel := context.WithCancel(t.Context())
			const token claim.Token = "legion-legion-legion-208-implementer"
			loc := func(g uint64) runtime.Locator {
				return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "test", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
			}
			prior := loc(4)
			c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1,
				Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior,
				BootTokenHash: supervise.HashBootToken("fixture-only"), CapabilityHash: []byte("fixture-capability"),
				Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: supervise.PodUpdateContract - 1}
			if _, err := st.PutClaim(ctx, c); err != nil {
				t.Fatal(err)
			}
			r := preparedActivityRuntime{fake.NewRuntime()}
			r.ScriptResume(fake.SpawnResult{Locator: loc(5)})
			denied := errors.New("prepared, refused before incumbent stop")
			if mode == "preserved" {
				r.OnResume = func(context.Context) error { return &runtime.HarnessStartPreserved{Previous: prior, Cause: denied} }
			}
			if mode == "disconnected" {
				denied = runtime.ErrHarnessUnconfirmed
				r.OnResume = func(context.Context) error { return denied }
			}
			m, err := supervise.NewMachine(ctx, supervise.Deps{Runtime: r, Specs: r, Store: st, ClaimActivity: st.ClaimActivity,
				Conns: fake.NewConns(), Clock: supervise.RealClock{}, PluginContract: supervise.PodUpdateContract,
				PluginRelaunchable: true, RefreshGate: supervise.NewRefreshGate(0),
				Limits:   supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
				Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Minute, Stop: time.Second, LaunchBackoff: time.Millisecond}}, c)
			if err != nil {
				cancel()
				t.Fatal(err)
			}
			defer func() { cancel(); m.Wait() }()
			// Report after NewMachine so copying its earlier claim cannot pass.
			at := time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond)
			due := at.Add(10 * time.Minute)
			known, err := st.PutClaimActivity(ctx, token, 4, claim.SessionActivity{At: at, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}, Phase: claim.PhaseActivity{NextReminderAt: &due}})
			if err != nil || !known {
				t.Fatalf("seed: known=%t err=%v", known, err)
			}
			check := func(stage string, generation uint64, active bool) {
				t.Helper()
				got, held, err := st.ClaimActivity(ctx, token, generation)
				stamp, background, kinds, reminder := storedActivity(t, st, token)
				t.Logf("%s generation=%d held=%t background=%t kinds=%q since=%v reminder=%v", stage, generation, held, background, kinds, got.BackgroundSince, reminder)
				if err != nil || held != active || background != active || active && (!stamp.Equal(at) || !got.At.Equal(at) || !got.BackgroundSince.Equal(at) || !got.Background || kinds != "async-job" || !reminder.Equal(due)) || !active && (!stamp.IsZero() || kinds != "" || !reminder.IsZero()) {
					t.Fatalf("%s expected active=%t, read %+v err=%v", stage, active, got, err)
				}
			}
			check("before", 4, true)
			if mode == "replacement" {
				r.OnResume = func(launch context.Context) error {
					check("at stop", 4, true)
					publish := runtime.HarnessCredentialFrom(launch)
					if publish == nil {
						t.Fatal("the launcher has no way to publish the replacement credential")
					}
					if err := publish(launch); err != nil {
						t.Fatal(err)
					}
					check("before child start", 5, false)
					return nil
				}
			}
			err = m.Handle(ctx, supervise.StalePlugin{Claim: token, Trigger: "sweep"})
			if mode != "replacement" && !errors.Is(err, denied) || mode == "replacement" && err != nil {
				t.Fatalf("wrong launch result: %v", err)
			}
			if len(r.CallsOf("Resume")) != 1 || len(r.CallsOf("Spawn")) != 0 || len(r.CallsOf("Stop")) != 0 {
				t.Fatal("expected exactly one prepared resume and no stop or spawn")
			}
			generation := uint64(5)
			if mode != "replacement" {
				generation = 4
			}
			stored, present, err := st.ReadClaim(ctx, token)
			if err != nil || !present {
				t.Fatalf("read claim: present=%t err=%v", present, err)
			}
			for _, got := range []supervise.Claim{m.Claim(), stored} {
				if mode != "replacement" && (string(got.BootTokenHash) != string(c.BootTokenHash) || string(got.CapabilityHash) != string(c.CapabilityHash)) {
					t.Fatal("unconfirmed retirement revoked the prior credential")
				}
				if mode == "disconnected" && (got.Generation != 4 || got.LastStartFailure == "" || got.Session != c.Session || got.SessionFile != c.SessionFile) {
					t.Fatal("ambiguous disconnection reported an unproven outcome")
				}
				if got.Generation != generation || got.Locator == nil || got.Locator.Incarnation != loc(generation).Incarnation || got.Session != c.Session || got.SessionFile != c.SessionFile {
					t.Fatalf("unexpected claim generation=%d locator=%+v", got.Generation, got.Locator)
				}
				if work := got.EndedWork; mode == "replacement" && (!work.Reported || !work.Background || work.Generation != 4 || len(work.Kinds) != 1 || work.Kinds[0] != "async-job") {
					t.Fatalf("the replacement lost its predecessor's interrupted work: %+v", work)
				}
			}
			check("after", generation, mode != "replacement")
		})
	}
}
