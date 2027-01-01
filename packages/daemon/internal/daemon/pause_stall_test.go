package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestPodUpdateTellsNobodyOfARoundWhoseRoleThePauseStopped(t *testing.T) {
	t.Parallel()
	flag := &orderPause{}
	rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused}, readyWorker(claim.RoleImplementer))
	rig.drifts(podUpdateDrift)
	rig.tick()
	rig.awaitRound(claim.RoleImplementer, podUpdateRound)

	pause := openLegionPause(t, rig.pool, podUpdateStart.Add(time.Minute))
	flag.id.Store(pause)
	rig.handle(claim.RoleImplementer, supervise.RequestEnd{
		Claim: rig.tokens[claim.RoleImplementer], Pause: pause, Reason: "the project is paused",
	})
	rig.awaitClaim(claim.RoleImplementer, "the pause's stop to let its process go", func(c supervise.Claim) bool {
		return c.State == supervise.StateQueued && c.Locator == nil
	})

	rig.clockAt(podUpdateBound.Add(time.Hour))
	rig.tick()
	rig.tick()

	if notices := rig.stallNotices(); len(notices) != 0 {
		t.Fatalf("the issue's architect was told %+v of a round whose role the pause stopped", notices)
	}
	if rows := rig.rows(record.OutboxKindNotice); len(rows) != 0 {
		t.Fatalf("an architect was told %d notices of a round whose role the pause stopped, want none", len(rows))
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times over a pod the pause holds", len(calls))
	}
}

func TestTheLastWordRefusesAReplacementWhenTheProjectPauses(t *testing.T) {
	t.Parallel()
	t.Run("through a process", func(t *testing.T) {
		flag := &orderPause{}
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused}, readyWorker(claim.RoleImplementer))
		rig.drifts(podUpdateDrift)
		rig.tick()
		rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
		rig.signal(claim.RoleImplementer, "a1b2c3d")
		rig.settleAll()
		entered := false
		rig.rt.HoldReplacePod(func() {
			rig.rt.HoldReplacePod(nil)
			entered = true
			flag.id.Store(1)
		})
		testwait.Eventually(t, "the replacement to reach its last word", func() bool {
			rig.tick()
			return entered
		})
		if refused, made := len(rig.rt.CallsOf("ReplacePodNotDue")), len(rig.replacements()); refused != 1 || made != 0 {
			t.Fatalf("the last word refused %d replacements and made %d, want one refusal and no replacement", refused, made)
		}
		rig.wantRefusedUnderTurn(backgroundNotDueLine, "a project's pause holds the pod")
	})

	t.Run("by issue", func(t *testing.T) {
		flag := &orderPause{}
		rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused},
			releasedUnasked(claim.RoleImplementer), answeredThenSuspended(claim.RoleTester))
		rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
		entered := false
		rig.rt.HoldReplaceIssuePod(func() {
			rig.rt.HoldReplaceIssuePod(nil)
			rig.awaitPosted(claim.RoleImplementer)
			rig.awaitPosted(claim.RoleTester)
			entered = true
			flag.id.Store(1)
		})
		testwait.Eventually(t, "the replacement by issue to reach its last word", func() bool {
			rig.tick()
			return entered
		})
		if refused, made := len(rig.rt.CallsOf("ReplaceIssuePodNotDue")), len(rig.issueReplacements()); refused != 1 || made != 0 {
			t.Fatalf("the last word refused %d issue replacements and made %d, want one refusal and no replacement", refused, made)
		}
		rig.wantRefusedUnderTurn("supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
			"a project's pause holds the pod")
	})
}

// lastWordGate holds the first call that passes it until the test releases it.
type lastWordGate struct {
	once             sync.Once
	entered, release chan struct{}
}

func newLastWordGate() *lastWordGate {
	return &lastWordGate{entered: make(chan struct{}), release: make(chan struct{})}
}

func (g *lastWordGate) pass(ctx context.Context) error {
	if g == nil {
		return nil
	}
	first := false
	g.once.Do(func() { first = true })
	if !first {
		return nil
	}
	close(g.entered)
	select {
	case <-g.release:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

// heldPreparationStore passes each write of a round member's hold for the replacement through its
// gate. The last word writes those holds after its first read of the pause.
type heldPreparationStore struct {
	supervise.Store
	gate *lastWordGate
}

func (s *heldPreparationStore) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	if err := s.gate.pass(ctx); err != nil {
		return false, err
	}
	return s.Store.HoldPodReplacement(ctx, token, round, opened, hold)
}

// TestAPauseThatLandsAfterTheLastWordReadItKeepsThePod holds the last word of a replacement at each of
// its writes after its first read of the pause: a member's hold, and the end of an outside task's
// scope in the pod. A pause that lands while the sweep is held there keeps the pod.
func TestAPauseThatLandsAfterTheLastWordReadItKeepsThePod(t *testing.T) {
	t.Parallel()
	const atHold, atScope = "hold", "scope"
	for _, tc := range []struct {
		name  string
		at    string
		pause bool
	}{
		{name: "paused while the sweep writes a member's hold", at: atHold, pause: true},
		{name: "paused while the sweep ends an outside task's scope", at: atScope, pause: true},
		{name: "control: no pause while the sweep writes a member's hold", at: atHold, pause: false},
		{name: "control: no pause while the sweep ends an outside task's scope", at: atScope, pause: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flag := &orderPause{}
			gate := newLastWordGate()
			var holdGate, scopeGate *lastWordGate
			if tc.at == atHold {
				holdGate = gate
			} else {
				scopeGate = gate
			}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused, claimStore: func(st supervise.Store) supervise.Store {
				return &heldPreparationStore{Store: st, gate: holdGate}
			}}, readyWorker(claim.RoleImplementer))
			scopeEnded := rig.bindOutsideTask(rig.claimOf(claim.RoleImplementer))
			var mu sync.Mutex
			stops := 0
			rig.s.runtime = &outsideScopeFixture{Runtime: rig.s.runtime, prove: func(ctx context.Context, _ runtime.Locator, _ uint64) error {
				if err := scopeGate.pass(ctx); err != nil {
					return err
				}
				mu.Lock()
				defer mu.Unlock()
				stops++
				return nil
			}}
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
			rig.signal(claim.RoleImplementer, "a1b2c3d")
			rig.settleAll()

			swept := rig.sweepHeldAt(gate.entered)
			if tc.pause {
				flag.id.Store(1)
			}
			close(gate.release)
			testwait.Receive(t, "the held sweep to end", swept)

			refused, made := len(rig.rt.CallsOf("ReplacePodNotDue")), len(rig.replacements())
			mu.Lock()
			stopped := stops
			mu.Unlock()
			if !tc.pause {
				if made != 1 || refused != 0 || stopped != 1 || !scopeEnded() {
					t.Fatalf("the held sweep with no pause made %d replacements and %d refusals and ended %d outside scopes (recorded: %v), want 1, 0 and 1 (true)",
						made, refused, stopped, scopeEnded())
				}
				return
			}
			if made != 0 || refused != 1 {
				t.Fatalf("the sweep held after its last word read the pause made %d replacements and %d refusals, want 0 and 1", made, refused)
			}
			rig.wantRefusedUnderTurn(backgroundNotDueLine, "a project's pause holds the pod")
			if tc.at == atScope {
				if stopped != 1 || !scopeEnded() {
					t.Fatalf("the sweep held in the end of the outside scope ended %d scopes (recorded: %v), want the 1 it had begun before the pause, recorded",
						stopped, scopeEnded())
				}
			} else if stopped != 0 || scopeEnded() {
				t.Fatalf("a pause that landed while the sweep wrote a hold let it end %d outside scopes (recorded: %v), want none: the task runs on in the kept pod",
					stopped, scopeEnded())
			}
			rig.settleAll()
			c := rig.claimOf(claim.RoleImplementer)
			if c.PodReplacement != (supervise.PodReplacementHold{}) {
				t.Fatalf("the refused replacement left the implementer holding %+v, want no hold", c.PodReplacement)
			}
			// The scope end displaces the worker's process, so the test asks for the open round only in the hold case.
			if tc.at == atHold && c.UpdateRound != podUpdateRound {
				t.Fatalf("the refused replacement left the implementer in round %q, want the round open", c.UpdateRound)
			}
			stored, found, err := rig.st.ReadClaim(rig.ctx, rig.tokens[claim.RoleImplementer])
			if err != nil || !found || stored.PodReplacement != (supervise.PodReplacementHold{}) {
				t.Fatalf("the refused replacement left the stored hold %+v (found=%v, %v), want none", stored.PodReplacement, found, err)
			}
		})
	}
}

// scopeStoppingRuntime is the rig's fake runtime that can also end an outside task's scope. It
// embeds the fake itself, not the runtime interface, so the sweep still finds each optional
// interface of the fake and still replaces by issue.
type scopeStoppingRuntime struct {
	*fake.Runtime
	stop func(context.Context, runtime.Locator, uint64) error
}

func (r *scopeStoppingRuntime) StopTaskScope(ctx context.Context, loc runtime.Locator, generation uint64) error {
	return r.stop(ctx, loc, generation)
}

// TestAPauseThatLandsWhileAReplacementByIssueEndsAnOutsideScopeKeepsThePod holds a replacement by
// issue in the end of an outside task's scope in the pod, which comes after its last word's first
// pause read. A pause that lands while it is held there keeps the pod.
func TestAPauseThatLandsWhileAReplacementByIssueEndsAnOutsideScopeKeepsThePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		pause bool
	}{
		{name: "paused while the replacement by issue ends an outside task's scope", pause: true},
		{name: "control: no pause while the replacement by issue ends an outside task's scope", pause: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flag := &orderPause{}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused},
				releasedUnasked(claim.RoleImplementer), answeredThenSuspended(claim.RoleTester))
			rig.rt.ScriptIssuePod(podUpdateIssue, podUpdatePod)
			// The implementer has no process now, but an outside task it launched in the pod still runs.
			worker := rig.claimOf(claim.RoleImplementer)
			worker.Locator = podUpdateLocator(worker.Token, podUpdateIssue, podUpdatePod)
			scopeEnded := rig.bindOutsideTask(worker)
			gate := newLastWordGate()
			var mu sync.Mutex
			stops := 0
			rig.s.runtime = &scopeStoppingRuntime{Runtime: rig.rt, stop: func(ctx context.Context, _ runtime.Locator, _ uint64) error {
				if err := gate.pass(ctx); err != nil {
					return err
				}
				mu.Lock()
				defer mu.Unlock()
				stops++
				return nil
			}}

			swept := rig.sweepHeldAt(gate.entered)
			rig.awaitPosted(claim.RoleImplementer)
			rig.awaitPosted(claim.RoleTester)
			if tc.pause {
				flag.id.Store(1)
			}
			close(gate.release)
			testwait.Receive(t, "the held replacement by issue to end", swept)

			refused, made := len(rig.rt.CallsOf("ReplaceIssuePodNotDue")), len(rig.issueReplacements())
			mu.Lock()
			stopped := stops
			mu.Unlock()
			if !tc.pause {
				if made != 1 || refused != 0 || stopped != 1 || !scopeEnded() {
					t.Fatalf("the held replacement by issue with no pause made %d replacements and %d refusals and ended %d outside scopes (recorded: %v), want 1, 0 and 1 (true)",
						made, refused, stopped, scopeEnded())
				}
				return
			}
			if made != 0 || refused != 1 {
				t.Fatalf("the replacement by issue held in an outside scope's end while the project paused made %d replacements and %d refusals, want 0 and 1", made, refused)
			}
			rig.wantRefusedUnderTurn("supervise: this update round's replacement by issue was no longer due when its pod's launch turn came; nothing was replaced and the round stays open",
				"a project's pause holds the pod")
			if stopped != 1 || !scopeEnded() {
				t.Fatalf("the replacement by issue held in an outside scope's end ended %d scopes (recorded: %v), want the 1 it had begun before the pause, recorded",
					stopped, scopeEnded())
			}
		})
	}
}

// bindOutsideTask binds an outside task's launch to the worker's process in the round's pod, and
// returns a read of whether that launch's scope end is recorded.
func (r *podUpdateRig) bindOutsideTask(worker supervise.Claim) (scopeEnded func() bool) {
	r.t.Helper()
	if _, err := r.st.Pool().Exec(r.ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`, podUpdateIssue); err != nil {
		r.t.Fatal(err)
	}
	team, err := r.st.ReserveTaskTake(r.ctx, podUpdateIssue, "@plan", 1)
	if err != nil {
		r.t.Fatal(err)
	}
	outside, err := r.st.ReserveTaskLaunch(r.ctx, claim.TaskLaunch{Issue: "LEGION-210", Task: "build", Attempt: "5a78e32f-ff9c-40b2-a9df-3ab4b0dc6dda", Launch: 1},
		team.TeamRun, worker.Token)
	if err != nil {
		r.t.Fatal(err)
	}
	if err := r.st.BindTaskProcessAt(r.ctx, outside, *worker.Locator); err != nil {
		r.t.Fatal(err)
	}
	return func() bool {
		r.t.Helper()
		saved, err := r.st.ReadTaskLaunch(r.ctx, outside.TaskLaunch, team.TeamRun)
		if err != nil {
			r.t.Fatal(err)
		}
		return saved.ScopeEnd != nil
	}
}

// sweepHeldAt sweeps until a sweep closes entered, and returns the channel that closes when that
// sweep ends. Each sweep runs in a goroutine of its own, so the one that is held does not hold the test.
func (r *podUpdateRig) sweepHeldAt(entered <-chan struct{}) <-chan struct{} {
	r.t.Helper()
	var held <-chan struct{}
	testwait.Eventually(r.t, "a sweep to reach the step of its last word that the test holds", func() bool {
		claims := r.sweptClaims()
		done := make(chan struct{})
		go func() {
			defer close(done)
			r.s.reconcilePodUpdates(r.ctx, claims)
		}()
		select {
		case <-entered:
			held = done
			return true
		case <-done:
			return false
		}
	})
	return held
}
