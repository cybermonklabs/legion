package appops_test

import (
	"encoding/json"
	"testing"

	"github.com/sjawhar/envoy/internal/cipher/appops"
	"github.com/sjawhar/envoy/internal/cipher/cedarpolicy"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policyrev"
)

// bindingRows is a policy store of one App credential with the binding profile of each
// App-operations caller and one profile that serves grants, which carries no App id.
func bindingRows(t *testing.T) policyrev.Rows {
	t.Helper()
	github, err := json.Marshal(policy.GitHubBlock{Accounts: []string{"acme"}, Permissions: map[string]string{"metadata": "read"}, Value: "token"})
	if err != nil {
		t.Fatal(err)
	}
	return policyrev.Rows{
		Credentials: []policyrev.CredentialRow{{
			Name: "APP", StoreID: "memory://APP",
			Attributes: policyrev.CredentialAttributes{
				Kind: policy.TypeGitHubApp, Owner: "ada@example.com", Tier: policy.TierAgent,
				Accounts: []string{"acme"}, AppID: "123", Legacy: map[string]string{policy.TagType: policy.TypeGitHubApp},
			},
		}},
		Profiles: []policyrev.ProfileRow{
			{Name: "APP.app-operations.dispatch", Credential: "APP", GitHub: github, BindingAppID: "123"},
			{Name: "APP.app-operations.legion-daemond", Credential: "APP", GitHub: github, BindingAppID: "456"},
			{Name: "APP_READ", Credential: "APP", GitHub: github},
		},
	}
}

func TestBindingProfileIsTheCallersOwnRow(t *testing.T) {
	t.Parallel()
	snapshot, err := cedarpolicy.NewSnapshot(1, bindingRows(t))
	if err != nil {
		t.Fatal(err)
	}
	for _, row := range []struct{ caller, profile, appID string }{
		{"dispatch", "APP.app-operations.dispatch", "123"},
		{"legion-daemond", "APP.app-operations.legion-daemond", "456"},
	} {
		got, found := appops.BindingProfile(snapshot, row.caller)
		if !found || got.Name != row.profile || got.Credential != "APP" || got.BindingAppID != row.appID {
			t.Fatalf("BindingProfile(%q) = %+v, %t; want %s of APP carrying App %s", row.caller, got, found, row.profile, row.appID)
		}
	}
	for _, caller := range []string{"", "listener", "APP_READ", "app-operations.dispatch"} {
		if got, found := appops.BindingProfile(snapshot, caller); found {
			t.Fatalf("BindingProfile(%q) = %+v, true; want no row, since no binding profile is named for it", caller, got)
		}
	}
	if got, found := appops.BindingProfile(nil, "dispatch"); found {
		t.Fatalf("BindingProfile of no snapshot = %+v, true; want no row", got)
	}
}
