package requests

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// TestATypeSecretIsNeverReleasedToAnotherOperator: an agent-tier type secret its owner's sessions
// get at once is, for another operator's session, a request its owner must approve, which that
// operator cannot approve; and that session cannot read the owner's live grant. The check mint the
// pending request gets before its owner is asked (profile_check.go) releases nothing, so it is no
// release this counts.
// If this test fails because it is brittle, delete it.
func TestATypeSecretIsNeverReleasedToAnotherOperator(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "OWNERS_APP_KEY")
	retag(t, machine, requestTypeSecret("OWNERS_APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	var calls atomic.Int32
	machine.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			if !req.Check {
				calls.Add(1)
			}
			return secrets.Minted{Value: "minted-token"}, nil
		}},
	}
	const other = "bob@example.com"
	otherEnr, otherKey := newEnrollment(t, machine.Store, "session", "box-other-"+t.Name(), new(other), nil)

	theirs, err := machine.Create(t.Context(), fixturePrincipal(t, machine, otherEnr), signRequest(t, machine, otherKey, "read the App key", "OWNERS_APP_KEY"), "")
	if err != nil || theirs.State != "pending" || theirs.GrantID != nil || theirs.RecordID == nil {
		t.Fatalf("Create by %s = %+v, %v; want pending on its owner's approval", other, theirs, err)
	}
	if decision, err := machine.ApplyDecision(t.Context(), *theirs.RecordID, true, other); !errors.Is(err, record.ErrNotApprover) || decision.GrantID != "" {
		t.Fatalf("ApplyDecision by %s = %+v, %v; want ErrNotApprover", other, decision, err)
	}
	owners, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read the App key", "OWNERS_APP_KEY"), "")
	if err != nil || owners.GrantID == nil {
		t.Fatalf("Create by the owner = %+v, %v; want a grant", owners, err)
	}
	if release, err := machine.Values(t.Context(), *owners.GrantID, otherEnr, ReleaseCall{}); !errors.Is(err, ErrNotYours) || release.Values != nil {
		t.Fatalf("Values of the owner's grant from %s's session = %v, %v; want ErrNotYours", other, release.Values, err)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("minter calls = %d; want none for %s", n, other)
	}
}

// TestAHumanTierGitHubAppSecretWaitsForItsOwnerThenMints: a human-tier github-app secret's
// request waits on its owner, releases nothing meanwhile, and once approved mints for the
// accounts of the profile it is served as.
// If this test fails because it is brittle, delete it.
func TestAHumanTierGitHubAppSecretWaitsForItsOwnerThenMints(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, approver := newAppFixture(t, "HUMAN_APP_KEY")
	retag(t, machine, requestTypeSecret("HUMAN_APP_KEY", policy.TypeGitHubApp, policy.TierHuman, ""))
	var owners []string
	machine.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(_ context.Context, req secrets.MintRequest) (secrets.Minted, error) {
			if req.GitHub != nil && !req.Check {
				owners = req.GitHub.Accounts
			}
			return secrets.Minted{Value: "minted-token"}, nil
		}},
	}
	request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read the App key", "HUMAN_APP_KEY"), "")
	if err != nil || request.State != "pending" || request.GrantID != nil || request.RecordID == nil {
		t.Fatalf("Create = %+v, %v; want pending", request, err)
	}
	decision, err := machine.ApplyDecision(t.Context(), *request.RecordID, true, approver)
	if err != nil || decision.GrantID == "" {
		t.Fatalf("ApplyDecision = %+v, %v; want a grant", decision, err)
	}
	release, err := machine.Values(t.Context(), decision.GrantID, enrollmentID, ReleaseCall{})
	if err != nil || release.Values["HUMAN_APP_KEY"] != "minted-token" {
		t.Fatalf("Values = %v, %v; want the minted token", release.Values, err)
	}
	if fmt.Sprint(owners) != "[acme ada]" {
		t.Fatalf("minter's GitHubOwners = %v; want [acme ada]", owners)
	}
}

// TestConcurrentReleasesOfOneTypeSecretAllMint: many releases of one grant at once each mint and
// each succeeds, and none sees another's token.
// If this test fails because it is brittle, delete it.
func TestConcurrentReleasesOfOneTypeSecretAllMint(t *testing.T) {
	t.Parallel()
	machine, enrollmentID, key, _ := newAppFixture(t, "BUSY_APP_KEY")
	retag(t, machine, requestTypeSecret("BUSY_APP_KEY", policy.TypeGitHubApp, policy.TierAgent, ""))
	var calls atomic.Int32
	machine.Minters = map[string]TypeMinter{
		policy.TypeGitHubApp: {Mint: func(context.Context, secrets.MintRequest) (secrets.Minted, error) {
			return secrets.Minted{Value: fmt.Sprintf("minted-token-%d", calls.Add(1))}, nil
		}},
	}
	request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), signRequest(t, machine, key, "read the App key", "BUSY_APP_KEY"), "")
	if err != nil || request.GrantID == nil {
		t.Fatalf("Create = %+v, %v", request, err)
	}
	const releases = 16
	tokens := make([]string, releases)
	errs := make([]error, releases)
	var wg sync.WaitGroup
	for i := range releases {
		wg.Go(func() {
			release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			tokens[i], errs[i] = release.Values["BUSY_APP_KEY"], err
		})
	}
	wg.Wait()
	seen := map[string]bool{}
	for i := range releases {
		if errs[i] != nil || tokens[i] == "" || seen[tokens[i]] {
			t.Fatalf("release %d = %q, %v; want its own minted token (seen %v)", i, tokens[i], errs[i], seen)
		}
		seen[tokens[i]] = true
	}
	if n := calls.Load(); n != releases {
		t.Fatalf("minter calls = %d; want %d", n, releases)
	}
}
