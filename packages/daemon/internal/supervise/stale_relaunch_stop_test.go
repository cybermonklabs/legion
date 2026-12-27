package supervise

import (
	"context"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

// stopRefusingStore answers as the daemon's PostgreSQL store does once a call's context has
// ended: the call is refused and writes nothing. cutAtGeneration, when set, ends the daemon's
// root context the moment a claim write carries that generation, so that write is refused too.
type stopRefusingStore struct {
	*memStore
	cutAtGeneration uint64
	stop            func()
}

func (s *stopRefusingStore) cutAt(ctx context.Context, generation uint64) error {
	if s.cutAtGeneration != 0 && generation >= s.cutAtGeneration {
		s.cutAtGeneration = 0
		s.stop()
	}
	return ctx.Err()
}

func (s *stopRefusingStore) AdmitClaim(ctx context.Context, c Claim) (Claim, error) {
	if err := ctx.Err(); err != nil {
		return Claim{}, err
	}
	return s.memStore.AdmitClaim(ctx, c)
}

func (s *stopRefusingStore) CheckLaunch(ctx context.Context, c Claim) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.memStore.CheckLaunch(ctx, c)
}

func (s *stopRefusingStore) PutClaim(ctx context.Context, c Claim) (bool, error) {
	if err := s.cutAt(ctx, c.Generation); err != nil {
		return false, err
	}
	return s.memStore.PutClaim(ctx, c)
}

func (s *stopRefusingStore) PutDelivery(ctx context.Context, token claim.Token, d Delivery) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.memStore.PutDelivery(ctx, token, d)
}

func (s *stopRefusingStore) PutClaimAndDelivery(ctx context.Context, c Claim, d Delivery) (bool, error) {
	if err := s.cutAt(ctx, c.Generation); err != nil {
		return false, err
	}
	return s.memStore.PutClaimAndDelivery(ctx, c, d)
}

func (s *stopRefusingStore) RetireDelivery(ctx context.Context, c Claim, deliveryID string) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return s.memStore.RetireDelivery(ctx, c, deliveryID)
}

func (s *stopRefusingStore) MarkDeliveryRan(ctx context.Context, token claim.Token, deliveryID string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.memStore.MarkDeliveryRan(ctx, token, deliveryID)
}

func (s *stopRefusingStore) PutClaimStep(ctx context.Context, token claim.Token, step StepRecord) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return s.memStore.PutClaimStep(ctx, token, step)
}

func (s *stopRefusingStore) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold PodReplacementHold) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return s.memStore.HoldPodReplacement(ctx, token, round, opened, hold)
}

func (s *stopRefusingStore) ReleasePodReplacement(ctx context.Context, token claim.Token, hold PodReplacementHold) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return s.memStore.ReleasePodReplacement(ctx, token, hold)
}

func (s *stopRefusingStore) HoldSessions(ctx context.Context, project string, token claim.Token, holds []Hold) ([]claim.Token, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.memStore.HoldSessions(ctx, project, token, holds)
}

func (s *stopRefusingStore) ClaimHolds(ctx context.Context, project string, token claim.Token) ([]Hold, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return s.memStore.ClaimHolds(ctx, project, token)
}

func (s *stopRefusingStore) ReleaseHolds(ctx context.Context, c Claim, holds []Hold) ([]Hold, bool, error) {
	if err := ctx.Err(); err != nil {
		return nil, false, err
	}
	return s.memStore.ReleaseHolds(ctx, c, holds)
}

func (s *stopRefusingStore) ReadClaim(ctx context.Context, token claim.Token) (Claim, bool, error) {
	if err := ctx.Err(); err != nil {
		return Claim{}, false, err
	}
	return s.memStore.ReadClaim(ctx, token)
}

func (s *stopRefusingStore) TellAnsweredFailures(ctx context.Context, token claim.Token, d Delivery, tell func(context.Context) error) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	return s.memStore.TellAnsweredFailures(ctx, token, d, tell)
}

// stopRefusingRuntime answers as a real runtime does once a call's context has ended: a stop,
// release or start is refused and touches no process.
type stopRefusingRuntime struct{ *fake.Runtime }

func (r stopRefusingRuntime) Stop(ctx context.Context, loc runtime.Locator) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.Runtime.Stop(ctx, loc)
}

func (r stopRefusingRuntime) Release(ctx context.Context, k runtime.Known) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	return r.Runtime.Release(ctx, k)
}

func (r stopRefusingRuntime) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := ctx.Err(); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Spawn(ctx, spec)
}

func (r stopRefusingRuntime) Resume(ctx context.Context, prev *runtime.Locator, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if err := ctx.Err(); err != nil {
		return runtime.Locator{}, err
	}
	return r.Runtime.Resume(ctx, prev, spec)
}

// cutSpecs ends the daemon's root context while the launch is built, after the launch wrote its
// generation: the point where the daemon's stop cut the relaunch short in the failed run.
type cutSpecs struct {
	Specs
	stop func()
}

func (s cutSpecs) SpawnSpec(ctx context.Context, c Claim) (runtime.SpawnSpec, error) {
	s.stop()
	if err := ctx.Err(); err != nil {
		return runtime.SpawnSpec{}, err
	}
	return s.Specs.SpawnSpec(ctx, c)
}

// staleClaimInATurn readies a claim registered on the previous plugin contract, starts a turn,
// and moves the daemon to the current contract with the relaunch held for the turn's end, as a
// boot of a newer daemon finds a released worker mid-turn.
func staleClaimInATurn(t *testing.T) (*harness, *stopRefusingStore, Claim) {
	t.Helper()
	h := updateHarness(t, PodUpdateContract-1)
	store := &stopRefusingStore{memStore: h.store, stop: h.shutdown}
	h.deps.Store, h.m.deps.Store = store, store
	h.deps.Runtime, h.m.deps.Runtime = stopRefusingRuntime{h.rt}, stopRefusingRuntime{h.rt}
	h.reach(StateReady)
	h.must(RequestDeliver{Claim: h.token, Task: "implement the plan"})
	h.must(StreamTurnStart{Claim: h.token})
	h.deps.PluginContract, h.m.deps.PluginContract = PodUpdateContract, PodUpdateContract
	h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
	if h.m.staleRelaunch == nil {
		t.Fatal("no relaunch is held for the turn")
	}
	before := h.store.load(h.token)
	if before.State != StateWorking || before.Locator == nil || before.Session == "" || before.PluginContract != PodUpdateContract-1 {
		t.Fatalf("the stored claim before the turn's end = %+v, want a working claim with a process and a session on contract %d", before, PodUpdateContract-1)
	}
	return h, store, before
}

// launches counts the starts of a process the runtime made since the call at index from.
func launches(h *harness, from int) []fake.Call {
	var made []fake.Call
	for _, c := range h.rt.Calls()[from:] {
		if c.Method == "Spawn" || c.Method == "Resume" {
			made = append(made, c)
		}
	}
	return made
}

// nextBoot builds the claim's machine again from its stored row under a new root context, with
// the daemon on the current contract, and takes the claim up as a boot does.
func (h *harness) nextBoot(t *testing.T) {
	t.Helper()
	h.settle(h.m)
	h.ctx, h.cancel = context.WithCancel(context.Background())
	t.Cleanup(h.cancel)
	h.restart()
	if h.claim().UnfinishedLaunch() {
		if released, err := h.m.ReleaseUnfinishedLaunch(h.ctx); err != nil || !released {
			t.Fatalf("the boot's release of the unfinished launch = %t, %v; want it released", released, err)
		}
		h.must(RequestSpawn{Claim: h.token, Unfinished: true})
		return
	}
	h.must(StalePlugin{Claim: h.token, Trigger: "boot"})
	if h.state() == StateWorking {
		h.conn.SetStreaming(false)
		if err := h.handle(StreamHello{Claim: h.token, Generation: h.generation()}); err != nil {
			t.Fatalf("the reconnected shim's hello = %v, want nil: it says the turn is over", err)
		}
	}
	if p := h.claim().Pending; p != nil && !p.ConfirmedAt.IsZero() {
		h.must(StreamPromptResult{Claim: h.token, DeliveryID: p.ID, AgentInvoked: true})
	}
}

// wantOneRelaunchOntoTheCurrentPlugin checks that one process was started since the call at index
// from, resuming the claim's kept session, and that it registers on the current contract with no
// further start.
func wantOneRelaunchOntoTheCurrentPlugin(t *testing.T, h *harness, from int, kept Claim) {
	t.Helper()
	made := launches(h, from)
	if len(made) != 1 {
		t.Fatalf("starts since the turn's end = %+v, want exactly one", made)
	}
	if made[0].Spec.ResumeSessionFile != kept.SessionFile {
		t.Errorf("the start resumed session file %q, want the claim's kept %q", made[0].Spec.ResumeSessionFile, kept.SessionFile)
	}
	if c := h.claim(); c.Session != kept.Session || c.SessionFile != kept.SessionFile {
		t.Errorf("the relaunched claim holds session %q (%q), want the kept %q (%q)", c.Session, c.SessionFile, kept.Session, kept.SessionFile)
	}
	h.reach(StateReady)
	if c := h.claim(); c.PluginContract != PodUpdateContract {
		t.Errorf("the relaunched process registered contract %d, want the current %d", c.PluginContract, PodUpdateContract)
	}
	if made := launches(h, from); len(made) != 1 {
		t.Fatalf("starts once the relaunched process registered = %d, want still one: %+v", len(made), made)
	}
}

func TestAStopAsAStaleClaimsTurnEndsKeepsItsLaunchAndTheNextBootRelaunchesItOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		cut  func(h *harness, store *stopRefusingStore, before Claim)
		// relaunchBegun is true where the stop came after the relaunch began, so its line is logged.
		relaunchBegun bool
	}{
		{name: "the stop came before the turn's end was decided",
			cut: func(h *harness, _ *stopRefusingStore, _ Claim) { h.shutdown() }},
		{name: "the stop came at the turn end's first claim write",
			cut: func(h *harness, _ *stopRefusingStore, _ Claim) { h.stopIn("PutClaim") }},
		{name: "the stop came as the relaunch wrote its new generation", relaunchBegun: true,
			cut: func(_ *harness, store *stopRefusingStore, before Claim) {
				store.cutAtGeneration = before.Generation + 1
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h, store, before := staleClaimInATurn(t)
			from := len(h.rt.Calls())
			tc.cut(h, store, before)

			_ = h.handle(StreamTurnEnd{Claim: h.token})

			if h.ctx.Err() == nil {
				t.Fatal("the daemon's root context did not end: this case never reached its stop")
			}
			stored := h.store.load(h.token)
			if stored.Generation != before.Generation {
				t.Errorf("stored generation after the stop = %d, want the original %d: no generation change is written once the stop has begun", stored.Generation, before.Generation)
			}
			if stored.Session != before.Session || stored.SessionFile != before.SessionFile {
				t.Errorf("stored session after the stop = %q (%q), want the original %q (%q)", stored.Session, stored.SessionFile, before.Session, before.SessionFile)
			}
			if stored.Locator == nil || stored.Locator.Incarnation != before.Locator.Incarnation {
				t.Errorf("stored process after the stop = %+v, want the original %+v", stored.Locator, before.Locator)
			}
			if stored.PluginRelaunchFor != before.PluginRelaunchFor {
				t.Errorf("stored PluginRelaunchFor after the stop = %d, want the original %d", stored.PluginRelaunchFor, before.PluginRelaunchFor)
			}
			for _, c := range h.rt.Calls()[from:] {
				switch c.Method {
				case "Stop", "Release", "Spawn", "Resume":
					t.Errorf("the runtime was called to %s after the stop: %+v", c.Method, c)
				}
			}
			if lines := h.logs.lines("relaunching it onto the current plugin"); !tc.relaunchBegun && len(lines) != 0 {
				t.Errorf("logged %v, want no relaunch begun once the stop had begun", lines)
			}

			h.nextBoot(t)

			wantOneRelaunchOntoTheCurrentPlugin(t, h, from, before)
		})
	}

	t.Run("the stop cut the relaunch short after it wrote its generation", func(t *testing.T) {
		h, _, before := staleClaimInATurn(t)
		h.m.deps.Specs = cutSpecs{Specs: h.m.deps.Specs, stop: h.shutdown}
		from := len(h.rt.Calls())

		_ = h.handle(StreamTurnEnd{Claim: h.token})

		if h.ctx.Err() == nil {
			t.Fatal("the daemon's root context did not end: the launch never reached its build")
		}
		stored := h.store.load(h.token)
		if stored.Generation != before.Generation+1 || !stored.UnfinishedLaunch() {
			t.Fatalf("stored claim after the cut = generation %d, state %s, process %+v; want the write-first generation %d left as an unfinished launch for the next boot to release",
				stored.Generation, stored.State, stored.Locator, before.Generation+1)
		}
		if stored.Session != before.Session || stored.SessionFile != before.SessionFile {
			t.Errorf("stored session after the cut = %q (%q), want the original %q (%q)", stored.Session, stored.SessionFile, before.Session, before.SessionFile)
		}
		if made := launches(h, from); len(made) != 0 {
			t.Errorf("starts after the cut = %+v, want none", made)
		}

		h.nextBoot(t)

		wantOneRelaunchOntoTheCurrentPlugin(t, h, from, before)
	})

	t.Run("control: with no stop the turn's end relaunches the claim once, in its kept session", func(t *testing.T) {
		h, _, before := staleClaimInATurn(t)
		from := len(h.rt.Calls())

		h.must(StreamTurnEnd{Claim: h.token})

		if h.ctx.Err() != nil {
			t.Fatal("the daemon's root context ended in the control")
		}
		if stored := h.store.load(h.token); stored.Generation != before.Generation+1 || stored.PluginRelaunchFor != PodUpdateContract {
			t.Errorf("stored claim after the live refresh = generation %d, PluginRelaunchFor %d; want generation %d relaunched for contract %d",
				stored.Generation, stored.PluginRelaunchFor, before.Generation+1, PodUpdateContract)
		}
		if lines := h.logs.lines("relaunching it onto the current plugin"); len(lines) != 1 {
			t.Errorf("relaunch lines = %v, want one", lines)
		}
		wantOneRelaunchOntoTheCurrentPlugin(t, h, from, before)
	})
}
