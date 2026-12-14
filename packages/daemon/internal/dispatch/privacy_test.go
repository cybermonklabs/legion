package dispatch

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// privacyMalformedAnswers is TestTheDaemonReadsEveryPrivacyFixture's rows beside the captured
// files: deliberately malformed answers, never captures of Dispatch. An unknown state, a closing
// state with no closing_since, a missing transition member, an unparsable time, another
// project's answer are each a failed read, never public.
func privacyMalformedAnswers(t *testing.T) {
	for _, body := range []string{
		`null`, `{}`, `{"project":"ACME","state":"unknown"}`,
		`{"project":"ACME","state":"closing","closing_since":null,"confirmations":[],"public_since":null,"return_confirmations":[]}`,
		`{"project":"ACME","state":"public","closing_since":null,"confirmations":[],"return_confirmations":[]}`,
		`{"project":"ACME","state":"public","closing_since":null,"confirmations":[],"public_since":"not a time","return_confirmations":[]}`,
		`{"project":"OTHER","state":"public","closing_since":null,"confirmations":[],"public_since":null,"return_confirmations":[]}`,
	} {
		t.Run(body, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				w.Header().Set("Content-Type", "application/json")
				_, _ = w.Write([]byte(body))
			}))
			defer server.Close()
			if state, err := New(server.URL, server.Client().Transport).ProjectPrivacy(context.Background(), "ACME"); err == nil {
				t.Fatalf("malformed privacy answer decoded as %+v", state)
			}
		})
	}
}

// privacyRefusalsBesideTheFiles is the fixture test's other rows beside the captured files: only
// the v2 router's 404 NO_ROUTE reads as public; the generic 404 NOT_FOUND, a codeless 404 and a
// NO_ROUTE code on any other status are failed reads.
func privacyRefusalsBesideTheFiles(t *testing.T) {
	for _, tc := range []struct {
		status int
		code   string
		public bool
	}{
		{404, "NO_ROUTE", true}, {404, "NOT_FOUND", false}, {404, "PROJECT_NOT_FOUND", false},
		{500, "NO_ROUTE", false}, {503, "DATABASE_UNAVAILABLE", false}, {404, "", false},
	} {
		t.Run(tc.code+http.StatusText(tc.status), func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if r.Method != http.MethodGet || r.URL.Path != "/api/v2/projects/ACME/privacy" {
					t.Errorf("privacy request = %s %s", r.Method, r.URL)
				}
				w.WriteHeader(tc.status)
				_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "error": "no route for GET /api/v2/projects/ACME/privacy"})
			}))
			defer server.Close()
			state, err := New(server.URL, server.Client().Transport).ProjectPrivacy(context.Background(), "ACME")
			if tc.public {
				if err != nil || state.State != PrivacyPublic || !state.RouteNotServed {
					t.Fatalf("old-server read = %+v, %v", state, err)
				}
			} else if err == nil {
				t.Fatalf("refusal decoded as %+v", state)
			}
		})
	}
}

func TestConfirmClosingSendsTheStateItReadWithTheClientsCredential(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 2, 3, 4, 123456000, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPut || r.URL.Path != "/api/v2/projects/ACME/privacy/confirmations/daemon" {
			t.Errorf("confirmation request = %s %s", r.Method, r.URL)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer own-daemon-token" {
			t.Errorf("credential = %q", got)
		}
		var body struct {
			ClosingSince time.Time `json:"closing_since"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil || !body.ClosingSince.Equal(since) {
			t.Errorf("confirmation = %+v, %v", body, err)
		}
		w.WriteHeader(http.StatusOK)
	}))
	defer server.Close()
	client := New(server.URL, BearerTransport("own-daemon-token", server.Client().Transport))
	if err := client.ConfirmClosing(context.Background(), "ACME", since); err != nil {
		t.Fatal(err)
	}
}

func TestPublicReadyRequiresBothCurrentReturnConfirmations(t *testing.T) {
	t.Parallel()
	since := time.Date(2026, 12, 1, 2, 3, 4, 0, time.UTC)
	daemon := PrivacyReturnConfirmation{Stopper: "daemon", PublicSince: since}
	fence := PrivacyReturnConfirmation{Stopper: "store-fence", PublicSince: since}
	oldDaemon, oldFence := daemon, fence
	oldDaemon.PublicSince = since.Add(-time.Second)
	oldFence.PublicSince = since.Add(-time.Second)
	for _, row := range []struct {
		name   string
		state  PrivacyState
		since  *time.Time
		proofs []PrivacyReturnConfirmation
		want   bool
	}{
		{name: "initialPublic", state: PrivacyPublic, want: true},
		{name: "neither", state: PrivacyPublic, since: &since},
		{name: "daemonOnly", state: PrivacyPublic, since: &since, proofs: []PrivacyReturnConfirmation{daemon}},
		{name: "storeFenceOnly", state: PrivacyPublic, since: &since, proofs: []PrivacyReturnConfirmation{fence}},
		{name: "oldDaemon", state: PrivacyPublic, since: &since, proofs: []PrivacyReturnConfirmation{oldDaemon, fence}},
		{name: "oldStoreFence", state: PrivacyPublic, since: &since, proofs: []PrivacyReturnConfirmation{daemon, oldFence}},
		{name: "duplicateFence", state: PrivacyPublic, since: &since, proofs: []PrivacyReturnConfirmation{fence, fence}},
		{name: "bothCurrent", state: PrivacyPublic, since: &since, proofs: []PrivacyReturnConfirmation{daemon, fence}, want: true},
		{name: "reverseOrder", state: PrivacyPublic, since: &since, proofs: []PrivacyReturnConfirmation{fence, daemon}, want: true},
		{name: "newClosing", state: PrivacyClosing, proofs: []PrivacyReturnConfirmation{daemon, fence}},
		{name: "private", state: PrivacyPrivate, proofs: []PrivacyReturnConfirmation{daemon, fence}},
	} {
		t.Run(row.name, func(t *testing.T) {
			p := Privacy{State: row.state, PublicSince: row.since, ReturnConfirmations: row.proofs}
			if got := p.PublicReady(); got != row.want {
				t.Fatalf("PublicReady = %t, want %t", got, row.want)
			}
		})
	}
}
