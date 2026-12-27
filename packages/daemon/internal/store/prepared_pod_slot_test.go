package store

import (
	"bytes"
	"context"
	"errors"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// Capture only the PodStarts clock. No supervisor timer is accelerated.
type slotBoundClock struct {
	supervise.RealClock
	bound chan func()
}

func (c slotBoundClock) AfterFunc(_ time.Duration, f func()) supervise.Cancel {
	c.bound <- f
	return time.AfterFunc(time.Hour, func() {})
}

type slotPreparedRuntime struct {
	preparedActivityRuntime
	prepared, released atomic.Int32
	finished           chan struct{}
}

func (r *slotPreparedRuntime) PrepareHarnessStart(_ context.Context, prev runtime.Locator, gen uint64, _ func(context.Context) (runtime.Backend, error)) (func(context.Context) context.Context, func(), error) {
	if prev.Sandbox == nil || prev.Sandbox.Generation != 4 || gen != 5 {
		return nil, nil, errors.New("wrong generation to prepare")
	}
	r.prepared.Add(1)
	return func(c context.Context) context.Context { return c }, func() {
		if r.released.Add(1) == 1 {
			close(r.finished)
		}
	}, nil
}
func TestPreparedPodSlotKeepsIncumbent(t *testing.T) {
	for _, cancelled := range []bool{false, true} {
		name := "grant"
		if cancelled {
			name = "cancel-before-grant"
		}
		t.Run(name, func(t *testing.T) {
			st := migratedStore(t)
			openRunningTree(t, st)
			root, finish := context.WithTimeout(t.Context(), 12*time.Second)
			defer finish()
			ctx, cancel := context.WithCancel(root)
			defer cancel()
			const token claim.Token = "legion-legion-legion-208-implementer"
			const architect claim.Token = "legion-legion-legion-208-architect"
			loc := func(id claim.Token, g uint64) runtime.Locator {
				return runtime.Locator{Claim: id, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("pod", g), Sandbox: &runtime.SandboxLocator{Namespace: "fixture", Name: "fixture", Container: runtime.IssuePodContainer, PodUID: "pod", Generation: g}}
			}
			prior := loc(token, 4)
			c := supervise.Claim{Token: token, Project: "legion", Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1, Role: claim.RoleImplementer, State: supervise.StateIdle, Generation: 4, ServingGeneration: 4, Locator: &prior, Session: "recorded", SessionFile: "/fixture/recorded.jsonl", PluginContract: supervise.PodUpdateContract - 1, BootTokenHash: supervise.HashBootToken("fixture-incumbent"), CapabilityHash: []byte("fixture-capability")}
			if _, e := st.PutClaim(root, c); e != nil {
				t.Fatal(e)
			}
			r := &slotPreparedRuntime{preparedActivityRuntime: preparedActivityRuntime{fake.NewRuntime()}, finished: make(chan struct{})}
			r.ScriptResume(fake.SpawnResult{Locator: loc(token, 5)})
			clock := slotBoundClock{bound: make(chan func(), 4)}
			deps := supervise.Deps{PodStarts: supervise.NewPodStarts(clock), Runtime: r, Specs: r, Store: st, ClaimActivity: st.ClaimActivity, Conns: fake.NewConns(), Clock: supervise.RealClock{}, PluginContract: supervise.PodUpdateContract, PluginRelaunchable: true, RefreshGate: supervise.NewRefreshGate(0), Limits: supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2}, Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Minute, Stop: time.Second, LaunchBackoff: time.Millisecond}}
			other := loc(architect, 1)
			holder, err := supervise.NewMachine(root, deps, supervise.Claim{Token: architect, Project: c.Project, Tree: rootIssue, Issue: rootIssue, TreeEpoch: 1, Role: claim.RoleArchitect, State: supervise.StateLaunching, Generation: 1, Locator: &other})
			if err != nil {
				t.Fatal(err)
			}
			defer func() { finish(); holder.Wait() }()
			var grant func()
			select {
			case grant = <-clock.bound:
			default:
				t.Fatal("first role did not adopt this pod's load slot")
			}
			m, err := supervise.NewMachine(ctx, deps, c)
			if err != nil {
				t.Fatal(err)
			}
			defer func() { cancel(); m.Wait() }()
			stamp := time.Now().UTC().Truncate(time.Microsecond).Add(-time.Minute)
			latest := stamp
			report := func() {
				t.Helper()
				due := latest.Add(10 * time.Minute)
				known, e := st.PutClaimActivity(root, token, 4, claim.SessionActivity{At: latest, BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"async-job"}}, Phase: claim.PhaseActivity{NextReminderAt: &due}})
				if e != nil || !known {
					t.Fatalf("incumbent activity rejected: %t %v", known, e)
				}
			}
			read := func() supervise.Claim {
				t.Helper()
				row, ok, e := st.ReadClaim(root, token)
				if e != nil || !ok {
					t.Fatalf("missing SQL claim: %t %v", ok, e)
				}
				return row
			}
			owner := func(v supervise.Claim) bool {
				return v.Token == token && v.Generation == 4 && v.ServingGeneration == 4 && v.State == supervise.StateIdle && reflect.DeepEqual(v.Locator, &prior) && bytes.Equal(v.BootTokenHash, c.BootTokenHash) && bytes.Equal(v.CapabilityHash, c.CapabilityHash) && v.Session == c.Session && v.SessionFile == c.SessionFile
			}
			check := func(stage string) {
				t.Helper()
				mem, pub, row := m.Claim(), m.View().Claim, read()
				act, held, e := st.ClaimActivity(root, token, 4)
				at, bg, kinds, due := storedActivity(t, st, token)
				t.Logf("%s owner memory=%t published=%t sql=%t generation=%d/%d/%d activity=%t prepares=%d releases=%d", stage, owner(mem), owner(pub), owner(row), mem.Generation, pub.Generation, row.Generation, held, r.prepared.Load(), r.released.Load())
				if !owner(mem) || !owner(pub) || !owner(row) {
					t.Errorf("%s: serving locator, generation, state, session or credential changed", stage)
				}
				if e != nil || !held || !act.Background || !act.At.Equal(latest) || !act.BackgroundSince.Equal(stamp) || !at.Equal(latest) || !bg || kinds != "async-job" || !due.Equal(latest.Add(10*time.Minute)) {
					t.Errorf("%s: incumbent activity lost: %+v, %v", stage, act, e)
				}
				if len(r.CallsOf("Stop"))+len(r.CallsOf("Spawn"))+len(r.CallsOf("Resume")) != 0 {
					t.Errorf("%s: unexpected process operation", stage)
				}
			}
			report()
			check("baseline")
			r.OnResume = func(run context.Context) error {
				if cancelled {
					return runtime.ErrHarnessUnconfirmed
				}
				row, ok, e := st.ReadClaim(root, token)
				if e != nil || !ok || !owner(row) {
					return errors.New("the incumbent was retired before the receipt")
				}
				publish := runtime.HarnessCredentialFrom(run)
				if publish == nil {
					return errors.New("credential callback absent")
				}
				return publish(run)
			}
			written, done := m.HandleStart(ctx, supervise.StalePlugin{Claim: token, Trigger: "sweep"})
			select {
			case err = <-done:
				if err != nil {
					t.Fatal(err)
				}
			case <-root.Done():
				t.Fatal("queue admission blocked behind holder")
			}
			select {
			case <-written:
				t.Error("credential was published before the pod grant")
			default:
			}
			check("queued")
			latest = stamp.Add(5 * time.Second)
			report()
			check("queued after fresh activity")
			if cancelled {
				cancel()
				check("cancelled while waiting")
			}
			grant()
			select {
			case <-r.finished:
			case <-root.Done():
				t.Fatal("no release of the prepared client after grant or cancellation")
			}
			m.Wait()
			if r.prepared.Load() != 1 || r.released.Load() != 1 {
				t.Fatalf("prepare/release %d/%d", r.prepared.Load(), r.released.Load())
			}
			if cancelled {
				check("cancelled after grant")
				return
			}
			starts := r.CallsOf("Resume")
			if len(starts) != 1 || len(r.CallsOf("Stop"))+len(r.CallsOf("Spawn")) != 0 {
				t.Fatal("grant did not resume exactly once")
			}
			for _, v := range []supervise.Claim{m.Claim(), m.View().Claim, read()} {
				if v.Generation != 5 || v.Locator == nil || v.Locator.Incarnation != loc(token, 5).Incarnation || !bytes.Equal(v.BootTokenHash, supervise.HashBootToken(starts[0].Spec.BootToken)) || bytes.Equal(v.BootTokenHash, c.BootTokenHash) || v.Session != c.Session || v.SessionFile != c.SessionFile || !v.EndedWork.Reported || !v.EndedWork.Background || v.EndedWork.Generation != 4 {
					t.Fatalf("bad grant generation=%d state=%s work=%+v", v.Generation, v.State, v.EndedWork)
				}
			}
			if _, held, e := st.ClaimActivity(root, token, 5); e != nil || held {
				t.Fatalf("replacement inherited old activity: %v %t", e, held)
			}
			t.Log("grant advanced once, g5 recorded fresh boot, retained g4 interrupted activity and same journal")
		})
	}
}
