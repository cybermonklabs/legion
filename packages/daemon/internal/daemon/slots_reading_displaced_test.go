// The booted-daemon proof that the slots reading dates a holder whose role's process the daemon
// itself displaced in a turn by the relaunch that displacement raised, as it dates a death or an end
// from outside the pod in a turn (dispatch://INFRA-3199/spec R6: "`working`: a role of the issue is
// in a turn, or a start or a task of one of its roles is on its way. Its time is the start of the
// oldest open turn, or the time the start was queued"). The Sandbox runtime reports a process
// displaced when the daemon replaced its pod while it ran (runtime.Observation.Displaced), and the
// relaunch that raises can wait on the wake pacing, which leaves the claim as the replacement found
// it (supervise's waitOnMachine). The turn the displacement cut off is no turn on its way, so its
// start dates nothing: the holder is working since the relaunch was raised.
//
// It boots the whole daemon through the pause rig (newPauseDaemonRig), as pause_checks_test.go's
// proofs do, and carries no build tag.
package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAHolderWhoseProcessTheDaemonDisplacedInATurnIsWorkingSinceTheRelaunch seeds a root whose
// architect has been in a turn for an hour, uses the wake pacing's burst on another root's boot
// launch (parkRelaunch), and reports the architect's process displaced, as the Sandbox runtime
// reports a process whose pod the daemon replaced. Its relaunch waits in the pacing; the root's
// slot must read working since the displacement, not since the start of the turn it cut off.
func TestAHolderWhoseProcessTheDaemonDisplacedInATurnIsWorkingSinceTheRelaunch(t *testing.T) {
	t.Parallel()
	r := newPauseDaemonRig(t, nil)
	A, V := r.issue(1), r.issue(2)
	architect := r.token(A, claim.RoleArchitect)
	turnStart := r.clock.Now().Add(-time.Hour)
	a := r.running(A, claim.RoleArchitect, supervise.StateWorking)
	a.LastTurnStart, a.LastTurnEnd = turnStart, turnStart.Add(-time.Hour)
	r.seed(r.root(A, phase.Implementing), a)
	r.seed(r.root(V, phase.Implementing), r.unfinished(V, claim.RoleImplementer))
	r.boot()
	r.controllerUp()
	r.parkRelaunch(r.token(V, claim.RoleImplementer))

	c := r.claim(architect)
	displaced := r.clock.Now()
	r.handle(architect, supervise.RuntimeObservation{Observation: runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone,
		At: displaced, Displaced: true}})
	testwait.Eventually(t, "the architect's relaunch to wait in the pacing", func() bool {
		return slices.ContainsFunc(r.state().WakesWaiting, func(w api.WakeWaiting) bool { return w.Claim == architect })
	})
	state := r.state()
	slot := state.Issues[A].Slot
	if slot == nil || slot.State != "working" {
		t.Fatalf("%s's slot = %+v while its architect's relaunch waits in the pacing, want working", A, slot)
	}
	if slot.Since == nil || slot.Since.Sub(displaced).Abs() > time.Millisecond {
		t.Fatalf("%s's slot is working since %v, want %s, when the displacement ended the architect's turn and raised its "+
			"relaunch: the turn it cut off, begun %s, is no turn on its way; line %q",
			A, slot.Since, displaced.UTC().Format(time.RFC3339Nano), turnStart.UTC().Format(time.RFC3339Nano), state.Admission.Slots.Line)
	}
}
