package daemon

import (
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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
