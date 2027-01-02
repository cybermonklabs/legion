package record

import (
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

func TestAControllerNoticeOfARunOfProviderErrorsIsRefused(t *testing.T) {
	t.Parallel()
	notice := ControllerNotice{Kind: ProviderErrorsNotice, Role: claim.RoleImplementer,
		Reason: "6 turns in a row ended in a provider error"}
	if _, err := NewOutboxRow("LEGION-208", notice, time.Now()); err == nil {
		t.Fatalf("a claimless controller notice of a run of provider errors was written, want it refused: provider errors go to the issue's architect alone")
	}
	if _, err := NewOutboxRow("LEGION-208", Notice{Kind: ProviderErrorsNotice, Role: claim.RoleImplementer,
		Reason: "6 turns in a row ended in a provider error"}, time.Now()); err != nil {
		t.Fatalf("the architect's notice of a run of provider errors was refused, want it written: %v", err)
	}
}
