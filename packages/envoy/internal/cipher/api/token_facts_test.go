package api_test

import (
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/ciphertest"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proof"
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
	for _, c := range []struct {
		name    string
		end     func(t *testing.T, rig *ciphertest.Rig, m *deviceMachine, tok *oauth2.Token, credentialID string) int
		planted int
		deletes bool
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
		}, http.StatusOK, false},
		{"a revoke of the login", func(t *testing.T, rig *ciphertest.Rig, _ *deviceMachine, _ *oauth2.Token, credentialID string) int {
			status, _ := rig.Req(t, http.MethodPost, "/v1/launcher-credentials/"+credentialID+"/revoke-by-approver",
				map[string]string{"Authorization": "Bearer " + rig.UIToken}, map[string]string{"approver": rig.Operator})
			return status
		}, http.StatusOK, false},
		{"a logout of the machine", asMachine("revoke"), http.StatusOK, false},
		{"a login that replaces it", asMachine("retire"), http.StatusInternalServerError, true},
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
			state := func() (rows, active, facts int) {
				t.Helper()
				if err := rig.Store.Pool.QueryRow(t.Context(), `select count(*), count(*) filter (where active),
						(select count(*) from oauth_token_facts where session = 'one-session' and kind = 'use')
					from oauth_access_tokens where credential_id = $1 and request #>> '{session,extra,session}' = 'one-session'`, credentialID).Scan(&rows, &active, &facts); err != nil {
					t.Fatal(err)
				}
				return rows, active, facts
			}
			exec(`alter table oauth_access_tokens disable trigger user`)
			exec(`update oauth_access_tokens set request = jsonb_set(request, '{session,extra,session}', '"one-session"') where credential_id = $1`, credentialID)
			exec(`alter table oauth_access_tokens enable trigger user`)
			exec(`alter table oauth_token_facts add constraint planted check (false) not valid`)
			if status := c.end(t, rig, m, tok, credentialID); status != c.planted {
				t.Errorf("while no facts can be kept, it answered %d, want %d", status, c.planted)
			}
			rows, active, facts := state()
			if rows != 1 || facts != 0 || (active == 1) != c.deletes {
				t.Fatalf("while no facts can be kept, %d rows of the token are left, %d of them active, beside %d facts; want 1 row, active %t, and none", rows, active, facts, c.deletes)
			}
			exec(`alter table oauth_token_facts drop constraint planted`)
			if !c.deletes {
				return
			}
			if status := c.end(t, rig, m, tok, credentialID); status != http.StatusNoContent {
				t.Fatalf("once facts can be kept, it answered %d, want %d", status, http.StatusNoContent)
			}
			if rows, _, facts := state(); rows != 0 || facts != 1 {
				t.Errorf("once facts can be kept, %d rows of the token and %d of its facts are left, want 0 and 1", rows, facts)
			}
		})
	}
}
