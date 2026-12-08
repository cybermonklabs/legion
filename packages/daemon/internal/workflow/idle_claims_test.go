package workflow

import (
	"slices"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestAReleaseSuspendsEachLiveClaimByItsToken(t *testing.T) {
	t.Parallel()
	view := idleChild()
	second := view.Claims[0]
	second.Token = "legion-legion-legion-209-implementer-2"
	view.Claims = append(view.Claims, second)
	decision := IdleRelease(view, idleNow, idlePeriod, runtime.PodImageConfigured, false)
	if !decision.Release {
		t.Fatalf("the pod of two live idle claims = %+v, want it released", decision)
	}
	want := []store.ReleasedClaim{{Token: view.Claims[0].Token, Role: claim.RoleImplementer}, {Token: second.Token, Role: claim.RoleImplementer}}
	if !slices.Equal(decision.Claims, want) {
		t.Fatalf("claims the release suspends = %v, want %v in view order", decision.Claims, want)
	}
}
