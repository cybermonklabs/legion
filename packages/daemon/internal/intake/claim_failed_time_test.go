package intake

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// TestAClaimsFailureFactCarriesItsFailureTime holds that the daemon's ClaimFailed names when the claim failed, which
// the workflow weighs against the time its agent's retro opened.
func TestAClaimsFailureFactCarriesItsFailureTime(t *testing.T) {
	t.Parallel()
	failedAt := time.Date(2027, 1, 1, 9, 0, 0, 0, time.UTC)
	c := supervise.Claim{Token: "legion-legion-legion-209-implementer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleImplementer, State: supervise.StateFailed, FailedAt: failedAt}
	if got := ClaimFailedOf(c, supervise.Limits{}).FailedAt; !got.Equal(failedAt) {
		t.Fatalf("the failure fact of a claim that failed at %s names the failure time %s, want %s", failedAt, got, failedAt)
	}
	if got := ClaimFailedOf(supervise.Claim{Token: c.Token, Issue: c.Issue, Role: c.Role, State: supervise.StateFailed}, supervise.Limits{}).FailedAt; !got.IsZero() {
		t.Fatalf("the failure fact of a claim with no failure time names %s, want none", got)
	}
}
