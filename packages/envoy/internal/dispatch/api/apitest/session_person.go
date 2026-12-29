//go:build testhooks

package apitest

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const (
	SessionPersonOther = "bob"
)

// requireSessionOfAnotherPersonRefused holds response to the person rule's refusal: 403
// ACTOR_SESSION_MISMATCH, pointing at whoami, which names the person the caller's credential acts
// for, and naming neither the session nor the person it acts for.
func RequireSessionOfAnotherPersonRefused(t *testing.T, what string, response *httptest.ResponseRecorder) {
	t.Helper()
	words := response.Body.String()
	if response.Code != http.StatusForbidden || ResponseCode(t, response) != "ACTOR_SESSION_MISMATCH" {
		t.Fatalf("%s: status=%d body=%s, want 403 ACTOR_SESSION_MISMATCH", what, response.Code, words)
	}
	if !strings.Contains(words, "/api/v1/whoami") || strings.Contains(words, BrokerTestSession) || strings.Contains(words, BrokerTestPerson) {
		t.Fatalf("%s: refusal %s, want a pointer to /api/v1/whoami that names neither %s nor %s", what, words, BrokerTestSession, BrokerTestPerson)
	}
}
