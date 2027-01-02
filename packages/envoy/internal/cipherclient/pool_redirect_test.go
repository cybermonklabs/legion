package cipherclient

import (
	"context"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestPoolIdentityFollowsNoRedirect(t *testing.T) {
	t.Parallel()
	for _, step := range []string{"security token service", "generateIdToken"} {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			var elsewhere atomic.Int64
			away := newRawServer(t, func(w http.ResponseWriter, _ *http.Request) {
				elsewhere.Add(1)
				_, _ = w.Write([]byte(`{"access_token":"away","token":"away"}`))
			})
			google := newRawServer(t, func(w http.ResponseWriter, r *http.Request) {
				sts := r.URL.Path == "/v1/token"
				if sts == (step == "security token service") {
					http.Redirect(w, r, away+r.URL.Path, http.StatusTemporaryRedirect)
					return
				}
				_, _ = w.Write([]byte(`{"access_token":"federated","token":"minted"}`))
			})
			external := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(external, []byte("external\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			pool := &PoolIdentity{
				Subject: NewProjectedToken(external), Audience: "//iam.googleapis.com/example",
				ServiceAccount: "example-fleet@example-project.iam.gserviceaccount.com", TokenAudience: "example-client",
				SecurityTokenServiceURL: google + "/v1/token", IAMCredentialsURL: google,
				HTTP: &http.Client{Transport: ownTransport(t)},
			}
			token, _, err := pool.Token(context.Background())
			if err == nil || token != "" {
				t.Fatalf("Token after a redirect at the %s = %q, %v; want a failure", step, token, err)
			}
			if !strings.Contains(err.Error(), "307") {
				t.Errorf("the failure %q does not name the redirect's status", err)
			}
			if n := elsewhere.Load(); n != 0 {
				t.Errorf("the redirect's target got %d requests, want none: the request body or bearer would have gone there", n)
			}
		})
	}
}
