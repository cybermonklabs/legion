package daemon

import (
	"context"
	"sync"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

// A previous daemon brought a tester's claim back for a workflow start of testing on run 1 and
// stopped while that start's launch waited, the claim written launching with no process and the
// start's work with it (supervise.Claim.Start). The restarted daemon's boot restores the launch as
// unfinished and launches it again (launchUnfinished). The restart was a wait of that launch, so
// the machine judges the start's work the claim's row kept where the wait ends: where the issue
// left testing while the daemon was down, no process starts and the claim is suspended for the
// daemon, the judge asked of the start's own phase and run. The control is the same restart while
// the work holds, which launches the claim once.
//
// The negative control is the boot's relaunch as a spawn that is not Unfinished
// (launchUnfinished posting RequestSpawn{Claim, Place} alone): the spawn then takes the claim back
// for no start, judged by nothing, and starts a process for work the issue has left.
func TestABootStartsNoProcessForAParkedStartOfWorkItsIssueLeft(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		holds    bool
		launches int
		state    supervise.ClaimState
	}{
		{"the issue left the start's work while the daemon was down", false, 0, supervise.StateSuspended},
		{"the control: the start's work still holds", true, 1, supervise.StateLaunching},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			project, _ := claim.ProjectToken("legion")
			token, err := claim.NewToken(project, "LEGION-1", claim.RoleTester)
			if err != nil {
				t.Fatal(err)
			}
			sup, rt := newOutboxSupervisor(t, "legion", t.TempDir())
			var mu sync.Mutex
			var judged []supervise.Delivery
			sup.deps.PhaseHolds = func(_ context.Context, _ supervise.Claim, d supervise.Delivery) (bool, error) {
				mu.Lock()
				defer mu.Unlock()
				judged = append(judged, d)
				return tc.holds, nil
			}
			parked := supervise.Claim{Token: token, Project: project, Tree: "LEGION-1", Issue: "LEGION-1", Role: claim.RoleTester,
				Generation: 1, State: supervise.StateLaunching, PluginContract: sup.deps.PluginContract,
				Start: supervise.StartWork{Phase: phase.Testing, Generation: 1}}
			if err := sup.deps.Store.PutClaim(ctx, parked); err != nil {
				t.Fatalf("store the parked launch: %v", err)
			}
			unfinished, err := sup.restore(ctx, []supervise.Claim{parked})
			if err != nil || len(unfinished) != 1 {
				t.Fatalf("restore = %v, %v; want the parked launch restored as unfinished", unfinished, err)
			}
			s := &supervision{log: quietLogger(), supervisor: sup, refreshGate: supervise.NewRefreshGate(0)}

			refused := startLeftWithin(t, "the boot's relaunch of the parked launch", func() map[claim.Token]bool {
				out := map[claim.Token]bool{}
				for token := range s.launchUnfinished(ctx, waitingLaunches(unfinished)) {
					out[token] = true
				}
				return out
			})
			if len(refused) != 0 {
				t.Fatalf("the relaunch refused %v", refused)
			}
			machine, found := sup.Machine(token)
			if !found {
				t.Fatal("the boot holds no machine of the parked claim")
			}
			got := startLeftWithin(t, "the tester's claim after the boot's relaunch", machine.Claim)

			mu.Lock()
			asked := append([]supervise.Delivery(nil), judged...)
			mu.Unlock()
			launched := len(rt.CallsOf("Spawn")) + len(rt.CallsOf("Resume"))
			if launched != tc.launches || got.State != tc.state || len(asked) == 0 || asked[0].Phase != phase.Testing || asked[0].Generation != 1 {
				t.Fatalf("the boot's relaunch started %d processes and left the claim %s by %q, the judge asked %+v; want %d processes, the claim %s and the judge asked first of testing on run 1",
					launched, got.State, got.SuspendedBy, asked, tc.launches, tc.state)
			}
			if tc.state == supervise.StateSuspended && got.SuspendedBy != supervise.SuspendedByDaemon {
				t.Fatalf("the claim is suspended by %q, want the daemon", got.SuspendedBy)
			}
		})
	}
}
