package api_test

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ciphertest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/oauthwire"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/proof"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/store/storetest"
)

func TestNoEndOfALoginLosesWhatItsTokenWasIssuedFor(t *testing.T) {
	t.Parallel()
	asMachine := func(end string) func(*testing.T, *ciphertest.Rig, *deviceMachine, *oauth2.Token, string) int {
		return func(t *testing.T, rig *ciphertest.Rig, m *deviceMachine, _ *oauth2.Token, credentialID string) int {
			path := "/v1/operator/machines/" + credentialID + "/" + end
			signed, err := proof.SignLauncher(m.key, credentialID, http.MethodPost, rig.URL+path, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			status, _ := rig.Req(t, http.MethodPost, path, map[string]string{"Proof": signed}, nil)
			return status
		}
	}
	byApprover := func(spelled func(credentialID string) string) func(*testing.T, *ciphertest.Rig, *deviceMachine, *oauth2.Token, string) int {
		return func(t *testing.T, rig *ciphertest.Rig, _ *deviceMachine, _ *oauth2.Token, credentialID string) int {
			status, _ := rig.Req(t, http.MethodPost, "/v1/launcher-credentials/"+spelled(credentialID)+"/revoke-by-approver",
				map[string]string{"Authorization": "Bearer " + rig.UIToken}, map[string]string{"approver": rig.Operator})
			return status
		}
	}
	for _, c := range []struct {
		name     string
		end      func(t *testing.T, rig *ciphertest.Rig, m *deviceMachine, tok *oauth2.Token, credentialID string) int
		answered int
		leaves   string
	}{
		{"a revoke of the token", func(t *testing.T, rig *ciphertest.Rig, _ *deviceMachine, tok *oauth2.Token, _ string) int {
			form := url.Values{"token": {tok.AccessToken}, "client_id": {oauthwire.ClientID}}
			request, err := http.NewRequestWithContext(t.Context(), http.MethodPost, rig.URL+"/v1/oauth/revoke", strings.NewReader(form.Encode()))
			if err != nil {
				t.Fatal(err)
			}
			request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			request.Header.Set("Authorization", "Bearer "+rig.UIToken)
			response, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatal(err)
			}
			response.Body.Close()
			return response.StatusCode
		}, http.StatusOK, "token TOKEN token_revoked"},
		{"a revoke of the login", byApprover(strings.ToLower), http.StatusOK, "credential LOGIN credential_revoked"},
		{"a revoke of the login by its id in capitals", byApprover(strings.ToUpper), http.StatusOK, "credential LOGIN credential_revoked"},
		{"a logout of the machine", asMachine("revoke"), http.StatusOK, "credential LOGIN credential_revoked"},
		{"a login that replaces it", asMachine("retire"), http.StatusNoContent, "credential LOGIN credential_retired"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			rig := ciphertest.NewRig(t)
			m, tok, credentialID := approvedLogin(t, rig)
			exec := func(statement string, args ...any) {
				t.Helper()
				if _, err := rig.Store.Pool.Exec(t.Context(), statement, args...); err != nil {
					t.Fatalf("%s: %v", statement, err)
				}
			}
			exec(`update oauth_access_tokens set request = jsonb_set(request, '{session,extra,session}', '"one-session"') where credential_id = $1`, credentialID)
			exec(`alter table oauth_token_facts add constraint planted check (false) not valid`)
			if status := c.end(t, rig, m, tok, credentialID); status != c.answered {
				t.Errorf("while no facts can be kept, it answered %d, want %d", status, c.answered)
			}
			var rows, active int
			var token string
			if err := rig.Store.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where active), coalesce(max(request_id), '')
				from oauth_access_tokens where credential_id = $1 and request #>> '{session,extra,session}' = 'one-session'`, credentialID).Scan(&rows, &active, &token); err != nil {
				t.Fatal(err)
			}
			if rows != 1 || active != 0 {
				t.Errorf("%d rows of the token are left, %d of them active; want 1 that has ended, which holds what the token was issued for", rows, active)
			}
			want := []string{strings.NewReplacer("TOKEN", token, "LOGIN", credentialID).Replace(c.leaves)}
			if left := storetest.EndedRights(t, rig.Store.Pool); !slices.Equal(left, want) {
				t.Errorf("the ended rights are %q, want %q", left, want)
			}
		})
	}
}
