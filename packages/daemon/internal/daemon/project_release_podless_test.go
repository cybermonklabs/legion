package daemon

import (
	"context"
	"encoding/json"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// "The claims that the release stops are those whose role process runs or
// starts at the release." A claim whose start the wake pacing parked is launching with no process,
// and its issue has no pod of the project yet. The release stops it as it stops the others
// (podlessStops): the claim is stored queued with the release's mark (supervise.Claim.ProjectReleased),
// and its line says that the next boot starts it. A release that stopped only the claims of the
// pods it found would leave the claim launching, and its pod would start once the pacing let the
// launch go.
func TestProjectReleaseStopsAClaimWhoseStartHasNoPodYet(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	// The implementer's claim on LEGION-208 is launching with no process under a start the wake
	// pacing parked an hour ahead (parkedFor; the clock fires no timer, heldClock), with no pod of
	// the project standing.
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	clock := &heldClock{}
	sup.deps.Clock, sup.deps.WakePace = clock, parkedFor(clock, time.Hour)
	token := mustClaimToken(t, "LEGION-208", claim.RoleImplementer)
	machine, _, err := createPinnedForTest(t, sup, ctx, supervise.Claim{Token: token, Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208",
		Role: claim.RoleImplementer, Generation: 1, ServingGeneration: 1, State: supervise.StateQueued,
		Session: "ses-" + string(claim.RoleImplementer), SessionFile: t.TempDir() + "/session.jsonl"}, "")
	if err != nil {
		t.Fatalf("create the implementer's claim: %v", err)
	}
	if err := machine.Handle(ctx, supervise.RequestSpawn{Claim: token}); err != nil && !wait.OnlyRoutine(err) {
		t.Fatalf("start the implementer: %v", err)
	}
	if held := machine.View(); held.State != supervise.StateLaunching || held.Locator != nil || held.WakeWaiting == nil {
		t.Fatalf("the premise: the implementer is %s recording %+v with wake %+v, want it launching with no process under a parked start",
			held.State, held.Locator, held.WakeWaiting)
	}
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		// The stop set as the release's own transaction reads it: the claim is live, launching.
		stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
			Session: "ses-" + string(claim.RoleImplementer), State: supervise.StateLaunching}}}
	result := runRelease(t, records, sup, &releasePods{})
	if len(result.Claims) != 1 || result.Claims[0].Token != token ||
		result.Claims[0].Ended != api.ReleasedClaimStopped || !result.Claims[0].BootStarts || result.Claims[0].Detail != "" {
		t.Fatalf("the claim lines are %+v, want the implementer's ended project_release, which the next boot starts, with no detail", result.Claims)
	}
	if c := machine.Claim(); !c.ProjectReleased() {
		t.Fatalf("after the release the implementer is %s (release mark %t), want it stored queued with the project release's mark",
			c.State, c.ProjectReleaseStopped)
	}
}
