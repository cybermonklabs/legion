package api_test

import (
	"crypto/ecdsa"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/record"
)

var targetProfiles = policytest.KindsFile(
	policytest.AppProfile("APP_KEY"),
	`{"name": "PROOFS_READ", "source": "APP_KEY", "github": {"accounts": ["acme", "ada"], "repositories": ["acme/site", "ada/lean", "ada/proofs"], "permissions": {"contents": "read", "metadata": "read"}}}`,
	`{"name": "HUMAN_APP_KEY", "github": {"accounts": ["acme", "ada", "example-org"], "permissions": {"metadata": "read"}}}`,
	`{"name": "GITHUB_READ", "source": "HUMAN_APP_KEY", "github": {"accounts": ["acme", "ada", "example-org"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`,
	`{"name": "ADA_TOKEN", "source": "HUMAN_APP_KEY", "github": {"accounts": ["ada"], "permissions": {"contents": "read", "metadata": "read"}, "value": "token"}}`,
	`{"name": "DEEL_PROXIED", "source": "DEEL_API_KEY", "proxy": "example"}`,
)

func newTargetServer(t *testing.T) *profileServer {
	t.Helper()
	sources := appSources()
	sources[1].Tags[policy.TagGitHubOwners] = "acme ada example-org"
	return newProfileServerOf(t, targetProfiles, minting, sources, "APP_KEY", "PROOFS_READ", "HUMAN_APP_KEY", "GITHUB_READ", "ADA_TOKEN", "DEEL_PROXIED")
}

func signTargetRequest(t *testing.T, key *ecdsa.PrivateKey, audience, name string, locations ...string) string {
	t.Helper()
	compact, err := record.Sign(key, audience, []record.AuthorizationDetail{
		{Type: record.KindAgentSecret, Identifier: name, Actions: []string{"inject"}, Locations: locations},
	}, "read the repository", "", nil, time.Now())
	if err != nil {
		t.Fatalf("record.Sign: %v", err)
	}
	return compact
}

func (s *profileServer) askTargeted(t *testing.T, name string, locations ...string) (int, wireError, []byte) {
	t.Helper()
	status, body := s.request(t, name, map[string]any{"request": signTargetRequest(t, s.key, s.URL, name, locations...)})
	return status, decode[wireError](t, body), body
}

func (s *profileServer) requireTargetRefused(t *testing.T, status int, reply wireError, body []byte, words ...string) {
	t.Helper()
	if status != http.StatusBadRequest || reply.Code != "TARGET_REFUSED" {
		t.Fatalf("POST /v1/requests = %d %s, want 400 TARGET_REFUSED", status, body)
	}
	for _, word := range words {
		if !strings.Contains(reply.Error, word) {
			t.Errorf("the refusal says %q; want it to name %q", reply.Error, word)
		}
	}
	if rows, records := s.pendingRows(t); rows != 0 || records != 0 {
		t.Fatalf("the refused request left %d request rows and %d records; want none", rows, records)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the minter was asked %d times for a refused target; want never", len(minted))
	}
}

// If this test fails because it is brittle, delete it.
func TestTargetOutsideTheProfileIsRefused(t *testing.T) {
	t.Parallel()
	s := newTargetServer(t)
	for _, row := range []struct {
		name, profile string
		locations     []string
		words         []string
	}{
		{"an account the profile does not name", "PROOFS_READ", []string{"https://github.com/example-org"}, []string{"PROOFS_READ", "example-org", "acme, ada", "acme/site, ada/lean, ada/proofs"}},
		{"a repository the profile does not name", "PROOFS_READ", []string{"https://github.com/ada/proofs", "https://github.com/ada/site"}, []string{"PROOFS_READ", "ada/proofs, ada/site", "acme, ada", "acme/site, ada/lean, ada/proofs"}},
		{"an account a profile of every repository does not name", "APP_KEY", []string{"https://github.com/example-org/site"}, []string{"APP_KEY", "example-org/site", "acme, ada", "every repository"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, reply, body := s.askTargeted(t, row.profile, row.locations...)
			s.requireTargetRefused(t, status, reply, body, row.words...)
		})
	}
	for _, row := range []struct {
		name, profile string
		locations     []string
	}{
		{"an account the profile names", "PROOFS_READ", []string{"https://github.com/ada"}},
		{"a repository the profile names", "PROOFS_READ", []string{"https://github.com/ada/lean"}},
		{"any repository of a profile of every repository", "APP_KEY", []string{"https://github.com/ada/site"}},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := s.request(t, row.profile, map[string]any{"request": signTargetRequest(t, s.key, s.URL, row.profile, row.locations...)})
			if created := decode[wireCreateRequestResponse](t, body); status != http.StatusOK || created.GrantID == nil {
				t.Fatalf("POST /v1/requests for %s %v = %d %s, want an automatic grant", row.profile, row.locations, status, body)
			}
		})
	}
}

func TestAPolicyDenialComesBeforeTheTargetCheck(t *testing.T) {
	t.Parallel()
	const profile = "LISTED_READ"
	const outside = "https://github.com/example-org"
	s := newProfileServerOf(t, policytest.ProfilesFile(
		`{"name": "`+profile+`", "source": "APP_KEY", "requesters": ["`+listedRequester+`"], "github": {"accounts": ["ada"], "repositories": ["ada/lean"], "permissions": {"contents": "read", "metadata": "read"}}}`,
	), minting, appSources(), "APP_KEY", profile)

	listedID, listedKey := s.newSessionEnrollment(t, "session-listed-"+t.Name(), listedRequester)
	status, body := s.session(t, listedKey, listedID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signTargetRequest(t, listedKey, s.URL, profile, outside)})
	s.requireTargetRefused(t, status, decode[wireError](t, body), body, profile, "example-org", "ada/lean")

	status, body = s.request(t, profile, map[string]any{"request": signTargetRequest(t, s.key, s.URL, profile, outside)})
	denied := decode[detailAnswer](t, body)
	if want := profile + ": " + policy.ReasonRequesterNotListed; status != http.StatusOK || denied.State != "denied" || detailText(t, denied.Detail) != want {
		t.Fatalf("POST /v1/requests for %s --target example-org from a session its requesters do not name = %d %s; want 200, state denied and detail %q", profile, status, body, want)
	}
	if strings.Contains(string(body), "ada/lean") {
		t.Fatalf("the denial %s names the profile's repository ada/lean; want a requester the profile does not list told nothing of what it names", body)
	}
	if rows, records := s.pendingRows(t); rows != 1 || records != 0 {
		t.Fatalf("the denied request left %d request rows and %d records; want its one denied row and no record for a person to decide", rows, records)
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the minter was asked %d times for a denied request; want never", len(minted))
	}
}

// If this test fails because it is brittle, delete it.
func TestTargetOnAProfileWithNoGitHubBlockIsRefused(t *testing.T) {
	t.Parallel()
	s := newTargetServer(t)
	for _, name := range []string{"WORKER_TOKEN", "DEEL_PROXIED"} {
		t.Run(name, func(t *testing.T) {
			status, reply, body := s.askTargeted(t, name, "https://github.com/ada")
			s.requireTargetRefused(t, status, reply, body, name, "no github block")
		})
	}
	status, body := s.request(t, "WORKER_TOKEN", map[string]any{})
	if created := decode[wireCreateRequestResponse](t, body); status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests for WORKER_TOKEN with no target = %d %s, want its automatic grant", status, body)
	}
}

// If this test fails because it is brittle, delete it.
func TestAValueTokenProfileWithNoTargetIsRefusedBeforeAnyoneIsAsked(t *testing.T) {
	t.Parallel()
	s := newTargetServer(t)
	status, reply, body := s.askTargeted(t, "GITHUB_READ")
	s.requireTargetRefused(t, status, reply, body, "GITHUB_READ", "acme, ada, example-org", "--target")

	for _, row := range []struct {
		name, profile string
		locations     []string
		account       string
	}{
		{"a target naming one account", "GITHUB_READ", []string{"https://github.com/example-org"}, "example-org"},
		{"a profile of one account", "ADA_TOKEN", nil, "ada"},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := s.request(t, row.profile, map[string]any{"request": signTargetRequest(t, s.key, s.URL, row.profile, row.locations...)})
			if created := decode[wireCreateRequestResponse](t, body); status != http.StatusOK || created.State != "pending" {
				t.Fatalf("POST /v1/requests for %s = %d %s, want it pending on its approver", row.profile, status, body)
			}
			minted := s.take()
			if len(minted) != 1 || !minted[0].Check || minted[0].GitHub == nil || strings.Join(minted[0].GitHub.Accounts, " ") != row.account {
				t.Fatalf("the minter was asked %+v; want the one check mint of %s for %s", minted, row.profile, row.account)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestAReleaseOfATargetOutsideItsProfileIs400TargetRefused(t *testing.T) {
	t.Parallel()
	s := newTargetServer(t)
	status, body := s.request(t, "PROOFS_READ", map[string]any{"request": signTargetRequest(t, s.key, s.URL, "PROOFS_READ", "https://github.com/ada/lean")})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.GrantID == nil {
		t.Fatalf("POST /v1/requests for PROOFS_READ --target ada/lean = %d %s, want an automatic grant", status, body)
	}
	if _, err := s.Store.Pool.Exec(t.Context(), `update request_secrets set target_repositories = '{site}' where name = 'PROOFS_READ'`); err != nil {
		t.Fatalf("move the recorded target: %v", err)
	}
	s.take()

	status, body = s.values(t, *created.GrantID, nil)
	reply := decode[wireError](t, body)
	if status != http.StatusBadRequest || reply.Code != "TARGET_REFUSED" || strings.Contains(string(body), `"values"`) {
		t.Fatalf("POST values = %d %s, want 400 TARGET_REFUSED and no value", status, body)
	}
	for _, word := range []string{"PROOFS_READ", "ada/site", "ada/lean, ada/proofs"} {
		if !strings.Contains(reply.Error, word) {
			t.Errorf("the refusal says %q; want it to name %q", reply.Error, word)
		}
	}
	if minted := s.take(); len(minted) != 0 {
		t.Fatalf("the minter was asked %d times for a target outside its profile; want never", len(minted))
	}
}

func TestTheValuesAnswerConfirmsTheTargetItReleased(t *testing.T) {
	t.Parallel()
	s := newTargetServer(t)
	for _, row := range []struct {
		name      string
		locations []string
		want      []string
	}{
		{"the account form", []string{"https://github.com/ada"}, []string{"https://github.com/ada"}},
		{"repositories, signed out of order", []string{"https://github.com/ada/proofs", "https://github.com/ada/lean"}, []string{"https://github.com/ada/lean", "https://github.com/ada/proofs"}},
		{"no target", nil, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			status, body := s.request(t, "PROOFS_READ", map[string]any{"request": signTargetRequest(t, s.key, s.URL, "PROOFS_READ", row.locations...)})
			created := decode[wireCreateRequestResponse](t, body)
			if status != http.StatusOK || created.GrantID == nil {
				t.Fatalf("POST /v1/requests for PROOFS_READ %v = %d %s, want an automatic grant", row.locations, status, body)
			}
			status, body = s.values(t, *created.GrantID, nil)
			if status != http.StatusOK {
				t.Fatalf("POST values = %d %s, want 200", status, body)
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(body, &raw); err != nil {
				t.Fatalf("the values answer %s: %v", body, err)
			}
			encoded, set := raw["locations"]
			if row.want == nil {
				if set {
					t.Fatalf("a grant with no target answered locations %s; want no key", encoded)
				}
				return
			}
			var got []string
			if !set || json.Unmarshal(encoded, &got) != nil || !slices.Equal(got, row.want) {
				t.Fatalf("the values answer's locations = %s (set %v); want %q", encoded, set, row.want)
			}
		})
	}
}
