package api_test

import (
	"encoding/json"
	"net/http"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/policy/policytest"
)

const listedRequester = "someone-else@example.com"

const listedLifetime = 3600

type detailAnswer struct {
	RequestID string          `json:"request_id"`
	State     string          `json:"state"`
	Detail    json.RawMessage `json:"detail"`
}

func detailText(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	if len(raw) == 0 {
		t.Fatalf("the answer carries no detail field at all; the route's contract defines one")
	}
	var text *string
	if err := json.Unmarshal(raw, &text); err != nil {
		t.Fatalf("detail %s is neither a string nor null: %v", raw, err)
	}
	if text == nil {
		return ""
	}
	return *text
}

// If this test fails because it is brittle, delete it.
func TestARefusedRequestNamesTheSecretAndTheRuleOnBothRoutes(t *testing.T) {
	t.Parallel()
	ts := newTestServer(t)
	listed := policytest.Secret("GCLOUD_DEMO", testApprover, policy.TierAgent, "listed-v1")
	listed.Tags[policy.TagRequesters] = listedRequester
	listed.Tags[policy.TagMaxGrant] = policytest.FixtureMaxGrant
	ts.Secrets.Put(listed)
	if status, body := ts.sessionReread(t, "GCLOUD_DEMO"); status != http.StatusOK {
		t.Fatalf("reread GCLOUD_DEMO = %d: %s", status, body)
	}
	enrollmentID, sessionKey := ts.newSessionEnrollment(t, "session-"+t.Name(), testApprover)

	for _, c := range []struct {
		name   string
		secret string
		state  string
		detail string
	}{
		{"a secret whose requesters do not name the session", "GCLOUD_DEMO", "denied", "GCLOUD_DEMO: " + policy.ReasonRequesterNotListed},
		{"a secret the policy grants at once", "WORKER_TOKEN", "granted", ""},
		{"a secret a person must approve", "DEEL_API_KEY", "pending", ""},
	} {
		t.Run(c.name, func(t *testing.T) {
			compact := signAgentSecretRequestFor(t, sessionKey, ts.URL, "need it", listedLifetime, c.secret)
			status, body := ts.session(t, sessionKey, enrollmentID, http.MethodPost, "/v1/requests",
				map[string]any{"request": compact, "session_id": nil})
			if status != http.StatusOK {
				t.Fatalf("POST /v1/requests %s = %d: %s", c.secret, status, body)
			}
			created := decode[detailAnswer](t, body)
			if created.State != c.state || detailText(t, created.Detail) != c.detail {
				t.Fatalf("POST /v1/requests %s = %s; want state %q detail %q", c.secret, body, c.state, c.detail)
			}

			status, body = ts.session(t, sessionKey, enrollmentID, http.MethodGet, "/v1/requests/"+created.RequestID, nil)
			if status != http.StatusOK {
				t.Fatalf("GET /v1/requests/%s = %d: %s", created.RequestID, status, body)
			}
			read := decode[detailAnswer](t, body)
			if read.State != c.state || detailText(t, read.Detail) != c.detail {
				t.Fatalf("GET /v1/requests/{id} for %s = %s; want state %q detail %q", c.secret, body, c.state, c.detail)
			}
		})
	}
}
