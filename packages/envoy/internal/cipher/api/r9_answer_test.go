package api_test

import (
	"encoding/json"
	"net/http"
	"testing"
	"time"
)

// TestARegistrationNamingNoKeyAndNoGenerationIsAnsweredAsBefore exercises registration without
// the optional key binding and generation and checks what the broker actually stored.
// If this test fails because it is brittle, delete it.
func TestARegistrationNamingNoKeyAndNoGenerationIsAnsweredAsBefore(t *testing.T) {
	t.Parallel()
	ts := newTestServerWith(t, withExchangeAccounts(t, daemonAccount, workerAccount))
	const pod, session = "pod-uid-watched", "watched-session"
	registrar := ts.accountToken(t, daemonAccount, "", time.Hour)
	podToken := ts.accountToken(t, workerAccount, pod, time.Hour)
	status, body := ts.req(t, http.MethodPost, "/v1/oauth/exchange/pod-sessions",
		map[string]string{"Authorization": "Bearer " + registrar},
		map[string]any{"pod_token": podToken, "session": session})
	if status != http.StatusOK {
		t.Fatalf("a registration naming no key and no generation = %d %s, want 200", status, body)
	}
	got := decode[struct {
		PodUID    string    `json:"pod_uid"`
		Session   string    `json:"session"`
		ExpiresAt time.Time `json:"expires_at"`
	}](t, body)
	var expiry time.Time
	if err := ts.Store.Pool.QueryRow(t.Context(), `select expires_at from oauth_pod_sessions where pod_uid = $1 and session = $2`, pod, session).Scan(&expiry); err != nil {
		t.Fatalf("read the registration: %v", err)
	}
	if got.PodUID != pod || got.Session != session || got.ExpiresAt.IsZero() || !got.ExpiresAt.Equal(expiry) {
		t.Fatalf("registration = %+v, want pod %s, session %s and stored expiry %s", got, pod, session, expiry)
	}
	fields := decode[map[string]json.RawMessage](t, body)
	for _, field := range []string{"thumbprint", "generation"} {
		if _, present := fields[field]; present {
			t.Fatalf("registration without a key or generation returned %s: %s", field, body)
		}
	}
}
