package requests

import (
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secrets"
)

// TestAPersonsLoginReleasesOnlyATokenOfItsDeclaredScopesAndOwner: a release of a person's
// google-login secret that declares its scopes hands the google-login minter the secret's owner
// and its declared scopes from the policy snapshot, so a token Google mints with a scope beyond
// them (cloud-platform planted on a read login) is released to nobody, and the same release of a
// token of exactly those scopes and that owner's account is.
func TestAPersonsLoginReleasesOnlyATokenOfItsDeclaredScopesAndOwner(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		scope   string
		account string
		refused bool
	}{
		{"the declared scopes and the owner's account", "email https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/cloud-platform.read-only", fixtureOperator, false},
		{"cloud-platform planted beside them", "email https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/cloud-platform.read-only https://www.googleapis.com/auth/cloud-platform", fixtureOperator, true},
		{"another person's account", "email https://www.googleapis.com/auth/userinfo.email https://www.googleapis.com/auth/cloud-platform.read-only", otherPerson, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			machine, enrollmentID, key, _ := newFixture(t)
			login := policytest.TypeSecret("GCLOUD_READ", fixtureOperator, policy.TierAgent, policy.TypeGoogleLogin, policytest.TypeValue(policy.TypeGoogleLogin))
			login.Tags[policy.TagScopes] = "cloud-platform.read-only userinfo.email"
			retag(t, machine, login)
			mux := http.NewServeMux()
			mux.HandleFunc("/token", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]any{"acc" + "ess_token": "ya29.minted", "expires_in": 3599})
			})
			mux.HandleFunc("/tokeninfo", func(w http.ResponseWriter, _ *http.Request) {
				_ = json.NewEncoder(w).Encode(map[string]string{"scope": tc.scope, "email": tc.account, "email_verified": "true"})
			})
			google := httptest.NewServer(mux)
			t.Cleanup(google.Close)
			minter := secrets.GoogleLogin{TokenURL: google.URL + "/token", TokenInfoURL: google.URL + "/tokeninfo", HTTP: google.Client()}
			machine.Minters = map[string]TypeMinter{policy.TypeGoogleLogin: {Mint: minter.Mint, Metadata: minter.Metadata}}

			hour := 3600
			compact, err := record.Sign(key, machine.Audience, []record.AuthorizationDetail{{Type: record.KindAgentSecret, Identifier: "GCLOUD_READ", Actions: []string{"inject"}}}, "read logs", "", &hour, time.Now())
			if err != nil {
				t.Fatalf("record.Sign: %v", err)
			}
			request, err := machine.Create(t.Context(), fixturePrincipal(t, machine, enrollmentID), compact, "")
			if err != nil || request.GrantID == nil {
				t.Fatalf("Create(GCLOUD_READ) = %+v, %v; want a grant at once, the owner's own agent-tier login", request, err)
			}
			release, err := machine.Values(t.Context(), *request.GrantID, enrollmentID, ReleaseCall{})
			if !tc.refused {
				if err != nil || release.Values["GCLOUD_READ"] != "ya29.minted" {
					t.Fatalf("Values = %v, %v; want the minted token", release.Values, err)
				}
				return
			}
			if !errors.Is(err, secrets.ErrMintRefused) || release.Values != nil || strings.Contains(err.Error(), "ya29.minted") {
				t.Fatalf("Values = %v, %v; want ErrMintRefused, no value and no token in the error", release.Values, err)
			}
		})
	}
}
