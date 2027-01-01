package daemon

import (
	"context"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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

// heldPreparationStore holds the first write of a round member's hold for the replacement. The last
// word writes that hold after it has read the pause, so while the write is held the sweep stands
// between that read and the runtime's replacement.
type heldPreparationStore struct {
	supervise.Store
	once             sync.Once
	entered, release chan struct{}
}

func (s *heldPreparationStore) HoldPodReplacement(ctx context.Context, token claim.Token, round string, opened time.Time, hold supervise.PodReplacementHold) (bool, error) {
	first := false
	s.once.Do(func() { first = true })
	if first {
		close(s.entered)
		select {
		case <-s.release:
		case <-ctx.Done():
			return false, ctx.Err()
		}
	}
	return s.Store.HoldPodReplacement(ctx, token, round, opened, hold)
}

func TestAPauseThatLandsAfterTheLastWordReadItKeepsThePod(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		pause    bool
		replaced int
	}{
		{name: "paused while the sweep is held", pause: true, replaced: 0},
		{name: "control: no pause", pause: false, replaced: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			flag := &orderPause{}
			held := &heldPreparationStore{entered: make(chan struct{}), release: make(chan struct{})}
			rig := newPodUpdateRigWith(t, podUpdateRigOptions{paused: flag.Paused, claimStore: func(st supervise.Store) supervise.Store {
				held.Store = st
				return held
			}}, readyWorker(claim.RoleImplementer))
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitInRound(claim.RoleImplementer, podUpdateRound)
			rig.signal(claim.RoleImplementer, "a1b2c3d")
			rig.settleAll()

			swept := rig.sweepHeldAt(held.entered)
			if tc.pause {
				flag.id.Store(1)
			}
			close(held.release)
			testwait.Receive(t, "the held sweep to end", swept)

			refused, made := len(rig.rt.CallsOf("ReplacePodNotDue")), len(rig.replacements())
			if made != tc.replaced || refused != 1-tc.replaced {
				t.Fatalf("the sweep held after its last word read the pause made %d replacements and %d refusals, want %d and %d",
					made, refused, tc.replaced, 1-tc.replaced)
			}
			if !tc.pause {
				return
			}
			rig.wantRefusedUnderTurn(backgroundNotDueLine, "a project's pause holds the pod")
			rig.settleAll()
			if c := rig.claimOf(claim.RoleImplementer); c.PodReplacement != (supervise.PodReplacementHold{}) || c.UpdateRound != podUpdateRound {
				t.Fatalf("the refused replacement left the implementer holding %+v in round %q, want no hold and the round open",
					c.PodReplacement, c.UpdateRound)
			}
			stored, found, err := rig.st.ReadClaim(rig.ctx, rig.tokens[claim.RoleImplementer])
			if err != nil || !found || stored.PodReplacement != (supervise.PodReplacementHold{}) {
				t.Fatalf("the refused replacement left the stored hold %+v (found=%v, %v), want none", stored.PodReplacement, found, err)
			}
		})
	}
}

// sweepHeldAt sweeps until a sweep closes entered, and returns the channel that closes when that
// sweep ends. Each sweep runs in a goroutine of its own, so the one that is held does not hold the test.
func (r *podUpdateRig) sweepHeldAt(entered <-chan struct{}) <-chan struct{} {
	r.t.Helper()
	var held <-chan struct{}
	testwait.Eventually(r.t, "a sweep to reach the holds its last word writes", func() bool {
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
