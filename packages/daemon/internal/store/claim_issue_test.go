package store

import (
	"context"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

func TestClaimIssueIsTheIssueTheClaimIsOn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	if _, err := s.PutClaim(ctx, supervise.Claim{Token: "legion-legion-legion-209-implementer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleImplementer, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimIssue(ctx, "legion-legion-legion-209-implementer"); err != nil || got != "LEGION-209" {
		t.Errorf("ClaimIssue = %q, %v; want LEGION-209", got, err)
	}
	if got, err := s.ClaimIssue(ctx, "legion-legion-legion-999-implementer"); err == nil {
		t.Errorf("ClaimIssue of a token no claim holds = %q, want a refusal", got)
	}
}

func TestClaimRoleIsTheClaimsStoredRole(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	s := migratedStore(t)
	if _, err := s.PutClaim(ctx, supervise.Claim{Token: "legion-legion-legion-209-implementer", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-209",
		Role: claim.RoleTester, State: supervise.StateIdle}); err != nil {
		t.Fatal(err)
	}
	if got, err := s.ClaimRole(ctx, "legion-legion-legion-209-implementer"); err != nil || got != claim.RoleTester {
		t.Errorf("ClaimRole = %q, %v; want tester", got, err)
	}
	if got, err := s.ClaimRole(ctx, "legion-legion-legion-999-implementer"); err == nil {
		t.Errorf("ClaimRole of a token no claim holds = %q, want a refusal", got)
	}
}
