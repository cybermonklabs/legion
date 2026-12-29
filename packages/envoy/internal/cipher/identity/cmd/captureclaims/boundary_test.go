package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/oidc/oidctest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

func TestCaptureRedactsAcquisitionAndDiscoveryFailures(t *testing.T) {
	// Not parallel: standIn calls cipherclient.SetTransport for the pool's real clients.
	const (
		external  = "capture-failure-external-credential"
		federated = "capture-failure-federated-credential"
		account   = "capture-failure-account@capture-failure-project.iam.gserviceaccount.com"
		provider  = "//iam.googleapis.com/projects/000000000001/locations/global/workloadIdentityPools/capture-failure-pool/providers/capture-failure-provider"
	)

	t.Run("discovery response includes private text", func(t *testing.T) {
		var answered atomic.Bool
		issuer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			answered.Store(true)
			http.Error(w, external+" "+account, http.StatusServiceUnavailable)
		}))
		t.Cleanup(issuer.Close)
		out := filepath.Join(t.TempDir(), "claims.json")
		var stderr bytes.Buffer
		code := run(testwait.Context(t), []string{
			"google-iam", "--stdin-token", "--issuer", issuer.URL, "--audience", captureAudience, "--out", out,
		}, strings.NewReader(external), &stderr)
		requireFailureWithoutOutput(t, code, out, stderr.String())
		if !answered.Load() {
			t.Error("the issuer was never asked, so no private answer of it reached the command")
		}
		requireNone(t, "discovery error", stderr.String(), issuer.URL, external, account, captureAudience)
	})

	for _, stage := range []string{"STS", "IAM"} {
		t.Run(stage+" response echoes credentials and source identifiers", func(t *testing.T) {
			issuer := oidctest.New(t)
			var echoed atomic.Bool
			upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if stage == "IAM" && r.URL.Path == "/v1/token" {
					w.Header().Set("Content-Type", "application/json")
					_ = json.NewEncoder(w).Encode(map[string]string{"access_token": federated})
					return
				}
				echoed.Store(true)
				w.Header().Set("Content-Type", "application/json")
				w.WriteHeader(http.StatusForbidden)
				_, _ = io.WriteString(w, `{"error":{"status":"PERMISSION_DENIED","message":"`+
					external+" "+federated+" "+account+" "+provider+`"}}`)
			}))
			t.Cleanup(upstream.Close)
			standIn(t, map[string]string{
				hostOf(t, cipherclient.DefaultSecurityTokenServiceURL): upstream.URL,
				hostOf(t, cipherclient.DefaultIAMCredentialsURL):       upstream.URL,
			})
			out := filepath.Join(t.TempDir(), "claims.json")
			var stderr bytes.Buffer
			code := run(testwait.Context(t), []string{
				"google-pool", "--external-token-file", writeFile(t, "external", external),
				"--pool-audience", provider, "--service-account", account,
				"--issuer", issuer.URL(), "--audience", captureAudience, "--out", out,
			}, strings.NewReader(""), &stderr)
			requireFailureWithoutOutput(t, code, out, stderr.String())
			if !echoed.Load() {
				t.Errorf("%s was never asked, so its echo of the credentials never reached the command", stage)
			}
			requireNone(t, stage+" error", stderr.String(),
				external, federated, account, provider, issuer.URL(), captureAudience, out)
		})
	}
}

func TestCaptureRefusesCredentialArguments(t *testing.T) {
	t.Parallel()
	const credential = "capture-pasted-credential-8t2"
	for _, args := range [][]string{
		{credential},
		{"google-iam", "--stdin-token=" + credential},
		{"google-iam", "--" + credential},
		{"google-iam", credential},
		{"google-iam", "--stdin-token", "--issuer", "https://user:" + credential + "@issuer.example",
			"--audience", captureAudience},
	} {
		t.Run(args[0], func(t *testing.T) {
			t.Parallel()
			out := filepath.Join(t.TempDir(), "claims.json")
			var stderr bytes.Buffer
			code := run(testwait.Context(t), slices.Concat(args, []string{"--out", out}), strings.NewReader(""), &stderr)
			if code != exitUsage {
				t.Errorf("exit %d, want %d for invalid arguments", code, exitUsage)
			}
			if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("--out after invalid arguments: %v, want no file", err)
			}
			requireNone(t, "argument error", stderr.String(), credential, out, captureAudience)
		})
	}
}

func requireFailureWithoutOutput(t *testing.T, code int, out, stderr string) {
	t.Helper()
	if code != exitRefused {
		t.Errorf("exit %d; stderr %q; want %d, a refusal", code, stderr, exitRefused)
	}
	if _, err := os.Lstat(out); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("--out after refusal: %v, want no file", err)
	}
}
