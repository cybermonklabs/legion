package appauth

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/envoy/githubrate"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
)

// A call made with the App's JSON Web Token that GitHub refuses for rate is a transient failure,
// and the daemon's quota observer counts it under the App (githubrate.AppKey), whether the daemon
// signed the call itself with the App's key or the secrets broker made it as an App operation.
func TestAnAppCallGitHubRefusesForRateIsCountedUnderTheApp(t *testing.T) {
	_, key := testAppKey(t)
	const secondary = `{"message":"You have exceeded a secondary rate limit. Please wait a few minutes before you try again."}`
	for _, tc := range []struct {
		name  string
		class string
		app   func(t *testing.T, url string) config.GitHubApp
		serve http.HandlerFunc
	}{{
		name:  "a call the daemon signs with the App's key",
		class: "primary",
		app: func(*testing.T, string) config.GitHubApp {
			return config.GitHubApp{AppID: "12345", PrivateKey: key}
		},
		serve: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("X-RateLimit-Resource", "core")
			w.Header().Set("X-RateLimit-Remaining", "0")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, `{"message":"API rate limit exceeded for app ID 12345."}`)
		},
	}, {
		name:  "an App operation the secrets broker makes",
		class: "secondary",
		app: func(t *testing.T, url string) config.GitHubApp {
			tokenFile := filepath.Join(t.TempDir(), "account-token")
			if err := os.WriteFile(tokenFile, []byte("daemon-account-token\n"), 0o600); err != nil {
				t.Fatal(err)
			}
			return config.GitHubApp{AppID: "12345", TokenCommand: "false", AppOperationsURL: url, AppOperationsTokenFile: tokenFile}
		},
		serve: func(w http.ResponseWriter, _ *http.Request) {
			w.Header().Set("Cipher-Upstream", "github")
			w.Header().Set("X-RateLimit-Resource", "core")
			w.Header().Set("X-RateLimit-Remaining", "4000")
			w.WriteHeader(http.StatusForbidden)
			fmt.Fprint(w, secondary)
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			server := githubtest.Serve(t, githubtest.Spec{Handle: tc.serve})
			counter := githubrate.NewCounter()
			quota := counter.EnableQuotaObservation()
			tokens := New(config.GitHubApps{Implement: tc.app(t, server.URL)}, Options{
				BaseURL: server.URL, HTTPClient: &http.Client{Transport: counter.Transport(server.URL, server.Client().Transport)}, Counter: counter,
			})
			defer tokens.Close()

			_, err := tokens.ListInstallations(context.Background(), Implement)
			if transient := (*TransientError)(nil); !errors.As(err, &transient) {
				t.Fatalf("ListInstallations = %v, want a TransientError for GitHub's rate limit", err)
			}
			refusals := quota.Snapshot().Refusals
			if len(refusals) != 1 || refusals[0].QuotaSource != (githubrate.QuotaSource{Installation: githubrate.AppKey("12345"), Resource: githubrate.Core}) ||
				refusals[0].Class != tc.class || refusals[0].Count != 1 {
				t.Fatalf("the quota observer holds %+v, want one %s refusal of the App's core budget", refusals, tc.class)
			}
		})
	}
}
