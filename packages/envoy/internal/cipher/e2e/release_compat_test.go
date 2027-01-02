package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/policy/policytest"
)

type r1GrantValues struct {
	Values        map[string]string              `json:"values"`
	ExpiresAt     *time.Time                     `json:"expires_at"`
	Locations     []string                       `json:"locations"`
	GitHubLeftOut map[string]map[string][]string `json:"github_left_out"`
	Airlock       *struct {
		ProxyURL      string `json:"proxy_url"`
		CACertificate string `json:"ca_certificate"`
		ProxyPassword string `json:"proxy_password"`
		Names         map[string]struct {
			Value string            `json:"value"`
			Slots map[string]string `json:"slots"`
			Hosts []string          `json:"hosts"`
		} `json:"names"`
	} `json:"airlock"`
}

func requireKeys(t *testing.T, raw json.RawMessage, where string, keys ...string) map[string]json.RawMessage {
	t.Helper()
	var object map[string]json.RawMessage
	if err := json.Unmarshal(raw, &object); err != nil {
		t.Fatalf("%s is no JSON object: %v (%s)", where, err, raw)
	}
	for _, key := range keys {
		if _, held := object[key]; !held {
			t.Errorf("%s writes no %q, which the client of release R1 reads: %s", where, key, raw)
		}
	}
	return object
}

// If this test fails because it is brittle, delete it.
func TestTheReleaseOfANameBehindAKindDecodesWithTheR1Client(t *testing.T) {
	for _, row := range []struct {
		kind  string
		hosts []string
	}{
		{"example", []string{"api.example.com"}},
		{"github", []string{"api.github.com", "github.com", "uploads.github.com"}},
	} {
		t.Run(row.kind, func(t *testing.T) {
			stored := append(slices.Clone(e2eSecrets), policytest.Proxied(policytest.Secret("PROXIED_TOKEN", testApprover, policy.TierAgent, "proxied-v1"), row.kind))
			ts := newE2EServerWith(t, e2eOptions{secrets: stored, profiles: policytest.KindsFile()})
			enrollmentID, key := ts.loginAndEnroll(t, testApprover, "e2e-r1-client")

			status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
				map[string]any{"request": signAgentSecretRequest(t, key, ts.URL, "read it through the proxy", "PROXIED_TOKEN", "AUTO_READ_TOKEN"), "session_id": nil})
			created := decode[wireCreateRequestResponse](t, body)
			if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
				t.Fatalf("POST /v1/requests = %d %s; want granted at once", status, body)
			}
			status, body = ts.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
			if status != http.StatusOK {
				t.Fatalf("POST /v1/grants/{id}/values = %d: %s", status, body)
			}

			answer := requireKeys(t, body, "the answer", "expires_at", "values", "airlock")
			airlock := requireKeys(t, answer["airlock"], "the answer's airlock", "proxy_url", "ca_certificate", "proxy_password", "names")
			names := requireKeys(t, airlock["names"], "the airlock's names", "PROXIED_TOKEN")
			requireKeys(t, names["PROXIED_TOKEN"], "PROXIED_TOKEN's entry", "value", "slots", "hosts")

			var r1 r1GrantValues
			if err := json.Unmarshal(body, &r1); err != nil {
				t.Fatalf("the client of release R1 cannot decode the answer: %v (%s)", err, body)
			}
			if r1.Values["AUTO_READ_TOKEN"] != "read-v1" || len(r1.Values) != 1 {
				t.Errorf("values = %v; want AUTO_READ_TOKEN's alone, PROXIED_TOKEN held back", r1.Values)
			}
			if r1.Airlock == nil || r1.Airlock.ProxyURL != e2eProxyURL || r1.Airlock.CACertificate != e2eCACertificate {
				t.Fatalf("airlock = %+v; want the proxy %s and its certificate", r1.Airlock, e2eProxyURL)
			}
			held, named := r1.Airlock.Names["PROXIED_TOKEN"]
			if !named || len(r1.Airlock.Names) != 1 {
				t.Fatalf("airlock names = %+v; want PROXIED_TOKEN alone", r1.Airlock.Names)
			}
			if held.Value == "" || held.Slots["value"] != held.Value || len(held.Slots) != 1 {
				t.Error("want one slot holding PROXIED_TOKEN's placeholder")
			}
			if password := r1.Airlock.ProxyPassword; password == held.Value || len("agent-secrets:"+password) > 57 || password == "" {
				t.Error("want the older decoder to read the separate compact proxy password")
			}
			if !slices.Equal(held.Hosts, row.hosts) {
				t.Errorf("PROXIED_TOKEN's hosts = %v; want the %s kind's %v, which the client keeps off NO_PROXY", held.Hosts, row.kind, row.hosts)
			}
			if strings.Contains(string(body), "proxied-v1") {
				t.Errorf("the answer holds PROXIED_TOKEN's value: %s", body)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
func TestTheReleaseOfANameBehindAProxyBlockOfAFileOfNoKinds(t *testing.T) {
	stored := append(slices.Clone(e2eSecrets), policytest.Secret("PROXIED_TOKEN", testApprover, policy.TierAgent, "proxied-v1"))
	file := policytest.ProfilesFile(`{"name": "PROXIED_TOKEN", "proxy": {"hosts": ["api.example.com", "uploads.example.com"], "headers": ["Authorization"]}}`)
	ts := newE2EServerWith(t, e2eOptions{secrets: stored, profiles: file})
	enrollmentID, key := ts.loginAndEnroll(t, testApprover, "e2e-proxy-block")

	status, body := ts.session(t, key, enrollmentID, http.MethodPost, "/v1/requests",
		map[string]any{"request": signAgentSecretRequest(t, key, ts.URL, "read it through the proxy", "PROXIED_TOKEN", "AUTO_READ_TOKEN"), "session_id": nil})
	created := decode[wireCreateRequestResponse](t, body)
	if status != http.StatusOK || created.State != "granted" || created.GrantID == nil {
		t.Fatalf("POST /v1/requests = %d %s; want granted at once", status, body)
	}
	status, body = ts.session(t, key, enrollmentID, http.MethodPost, "/v1/grants/"+*created.GrantID+"/values", nil)
	if status != http.StatusOK {
		t.Fatalf("POST /v1/grants/{id}/values = %d: %s", status, body)
	}
	var r1 r1GrantValues
	if err := json.Unmarshal(body, &r1); err != nil {
		t.Fatalf("the client of release R1 cannot decode the answer: %v (%s)", err, body)
	}
	if r1.Values["AUTO_READ_TOKEN"] != "read-v1" || len(r1.Values) != 1 {
		t.Errorf("values = %v; want AUTO_READ_TOKEN's alone, PROXIED_TOKEN held back", r1.Values)
	}
	if r1.Airlock == nil || r1.Airlock.ProxyURL != e2eProxyURL {
		t.Fatalf("airlock = %+v; want the proxy %s", r1.Airlock, e2eProxyURL)
	}
	held, named := r1.Airlock.Names["PROXIED_TOKEN"]
	if !named || len(r1.Airlock.Names) != 1 || held.Value == "" || held.Slots["value"] != held.Value {
		t.Fatalf("airlock names = %+v; want PROXIED_TOKEN alone, one value slot holding its placeholder", r1.Airlock.Names)
	}
	if !slices.Equal(held.Hosts, []string{"api.example.com", "uploads.example.com"}) {
		t.Errorf("PROXIED_TOKEN's hosts = %v; want its block's", held.Hosts)
	}
	if strings.Contains(string(body), "proxied-v1") {
		t.Errorf("the answer holds PROXIED_TOKEN's value: %s", body)
	}
}
