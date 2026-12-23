package appops_test

import (
	"errors"
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/memory"
	"github.com/sjawhar/envoy/internal/cipher/secretstore/secretstoretest"
)

// TestAppOperationsNameEachCallerTheyWouldRefuseAtBoot: the boot's check names, in caller order,
// each caller whose every operation the route would refuse: a caller BROKER_API_ACCOUNTS lists
// with no binding, and a binding whose secret the policy does not hold, holds of another type,
// refuses every profile of, holds naming another App than the binding, or whose value the store
// does not answer. A binding of an App served through a profile of another name, the deployment's
// own shape, and one of an App served through its own name's profile, are not named. Named
// revert: answer every binding as served (servedApp), skip the App id comparison, or skip the
// store read, and the rows that rest on it are missing.
// If this test fails because it is brittle, delete it.
func TestAppOperationsNameEachCallerTheyWouldRefuseAtBoot(t *testing.T) {
	t.Parallel()
	store := memory.New(
		policytest.TypeSecret("LEGION_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubAppKMS, policytest.TypeValue(policy.TypeGitHubAppKMS)),
		policytest.TypeSecret("OWN_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.TypeSecret("REFUSED_APP", policy.OwnerShared, policy.TierAgent, policy.TypeGitHubApp, policytest.TypeValue(policy.TypeGitHubApp)),
		policytest.Secret("PLAIN_TOKEN", policy.OwnerShared, policy.TierAgent, "plain-v1"),
	)
	current := policytest.ProfiledCurrent(t, store, policytest.ProfilesFile(
		`{"name": "GITHUB_READ", "source": "LEGION_APP", "github": {"accounts": ["acme", "ada"], "permissions": {"metadata": "read"}}}`,
		policytest.AppProfile("OWN_APP"),
		// A profile its source cannot serve: an account the source's github-owners tag does not name.
		`{"name": "REFUSED_READ", "source": "REFUSED_APP", "github": {"accounts": ["stranger"], "permissions": {"metadata": "read"}}}`,
	))
	executor := &appops.Executor{Store: store, Bindings: map[string]appops.Binding{
		"dispatch":       {Source: "LEGION_APP", AppID: "123456"},
		"legion-daemond": {Source: "OWN_APP", AppID: "123456"},
		"missing":        {Source: "MISSING_APP", AppID: "123456"},
		"other-app":      {Source: "LEGION_APP", AppID: "654321"},
		"plain":          {Source: "PLAIN_TOKEN", AppID: "123456"},
		"refused":        {Source: "REFUSED_APP", AppID: "123456"},
	}}
	want := []string{
		"missing=MISSING_APP:123456: the policy serves MISSING_APP as no github-app or github-app-kms secret",
		"other-app=LEGION_APP:654321: LEGION_APP names App 123456, not the binding's",
		"plain=PLAIN_TOKEN:123456: the policy serves PLAIN_TOKEN as no github-app or github-app-kms secret",
		"refused=REFUSED_APP:123456: the policy serves REFUSED_APP as no github-app or github-app-kms secret",
		"unbound: BROKER_API_ACCOUNTS lists it, and BROKER_GITHUB_APP_OPERATIONS binds it to no App",
	}
	if got := executor.Unresolved(t.Context(), current.Get(), []string{"dispatch", "unbound", "dispatch"}); !slices.Equal(got, want) {
		t.Fatalf("Unresolved = %q, want %q", got, want)
	}

	// A store that answers no value names the binding, whose operations it would refuse.
	unanswered := &appops.Executor{
		Store:    secretstoretest.Failing{Store: store, ReadErr: errors.New("the store is unavailable")},
		Bindings: map[string]appops.Binding{"dispatch": {Source: "LEGION_APP", AppID: "123456"}},
	}
	want = []string{"dispatch=LEGION_APP:123456: the store did not answer LEGION_APP's value: the store is unavailable"}
	if got := unanswered.Unresolved(t.Context(), current.Get(), nil); !slices.Equal(got, want) {
		t.Fatalf("Unresolved with a store that answers nothing = %q, want %q", got, want)
	}
}
