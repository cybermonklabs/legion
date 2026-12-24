package daemon

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

func TestProjectReleaseStopsAClaimWhoseStartHasNoPodYet(t *testing.T) {
	t.Parallel()
	p := parkTheWake(t, firedHook, claim.RoleImplementer)
	sup, machine := p.runner.supervisor, p.machine
	token := machine.Claim().Token
	records := &releaseRecord{claims: sup.deps.Store.(*outboxClaimStore), finished: make(chan json.RawMessage, 1),
		stop: []store.ProjectReleaseClaim{{Token: token, Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleImplementer,
			Session: "ses-" + string(claim.RoleImplementer), State: supervise.StateLaunching}}}
	result := runRelease(t, records, sup, &releasePods{})
	if len(result.Claims) != 1 || result.Claims[0].Token != token ||
		result.Claims[0].Ended != api.ReleasedClaimEnd(supervise.SuspendedByProjectRelease) || !result.Claims[0].BootStarts || result.Claims[0].Detail != "" {
		t.Fatalf("the claim lines are %+v, want the implementer's ended project_release, which the next boot starts, with no detail", result.Claims)
	}
	if c := machine.Claim(); c.State != supervise.StateSuspended || c.SuspendedBy != supervise.SuspendedByProjectRelease {
		t.Fatalf("after the release the implementer is %s by %q, want it stored suspended by the project release", c.State, c.SuspendedBy)
	}
}
