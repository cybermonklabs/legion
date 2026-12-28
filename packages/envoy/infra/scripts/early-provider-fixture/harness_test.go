package main

import (
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	driverGitHubEnv = "EARLY_PROVIDER_TEST_GITHUB"
	driverBinaryEnv = "EARLY_PROVIDER_TEST_DRIVER"
)

// TestMain also makes this test binary the driver that the release check builds: with
// driverGitHubEnv set it runs the driver's own main, whose calls to GitHub go to the host named there.
func TestMain(m *testing.M) {
	if host := os.Getenv(driverGitHubEnv); host != "" {
		http.DefaultTransport = &githubFixture{host: host, base: http.DefaultTransport}
		main()
	}
	os.Exit(testwait.Run(m))
}

type githubFixture struct {
	host string
	base http.RoundTripper
}

func (g *githubFixture) RoundTrip(r *http.Request) (*http.Response, error) {
	if r.URL.Host != "github.com" && r.URL.Host != "api.github.com" {
		return nil, fmt.Errorf("the driver called %s", r.URL.Host)
	}
	sent := r.Clone(r.Context())
	sent.URL.Scheme, sent.URL.Host = "http", g.host
	return g.base.RoundTrip(sent)
}

func TestReleaseHarnessReportsARateLimitAsPending(t *testing.T) {
	driver, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	commit := strings.Repeat("a", 40)
	tools := t.TempDir()
	for name, body := range map[string]string{
		"go":     `[ "$1" = version ] || ln -s "$` + driverBinaryEnv + `" "$5"`,
		"git":    `case "$*" in *rev-parse*) echo ` + commit + ` ;; esac`,
		"pulumi": "", "docker": "", "gh": "", "curl": "", "cmp": "", "tar": "",
	} {
		if err := os.WriteFile(filepath.Join(tools, name), []byte("#!/bin/sh\n"+body+"\n"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	const archive = "archive bytes"
	var sums strings.Builder
	for _, name := range []string{"pulumi-resource-envoy-infra-v1.2.3-linux-" + runtime.GOARCH, "envoy-infra-linux-" + runtime.GOARCH} {
		fmt.Fprintf(&sums, "%x  %s.tar.gz\n", sha256.Sum256([]byte(archive)), name)
	}
	for _, row := range []struct {
		name, remaining string
		exit            int
		verdict, reason string
	}{
		{"used-up rate limit", "0", 3, "pending", "rate limit, which ends at 2026-01-01T00:00:00Z"},
		{"plain refusal", "59", 1, "fail", "could not fetch the attestations of plugin"},
	} {
		t.Run(row.name, func(t *testing.T) {
			github := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/releases/download/envoy-infra-v1.2.3/SHA256SUMS"):
					_, _ = w.Write([]byte(sums.String()))
				case strings.HasSuffix(r.URL.Path, ".tar.gz"):
					_, _ = w.Write([]byte(archive))
				default:
					w.Header().Set("X-RateLimit-Remaining", row.remaining)
					w.Header().Set("X-RateLimit-Reset", "1767225600")
					w.WriteHeader(http.StatusForbidden)
				}
			}))
			defer github.Close()
			evidence := filepath.Join(t.TempDir(), "evidence")
			command := exec.Command("bash", filepath.Join("..", "..", "scripts", "early-provider-release-check.sh"), "--out", evidence)
			command.Env = []string{
				"PATH=" + tools + ":" + os.Getenv("PATH"),
				"TMPDIR=" + t.TempDir(),
				driverBinaryEnv + "=" + driver,
				driverGitHubEnv + "=" + strings.TrimPrefix(github.URL, "http://"),
				"EARLY_PROVIDER_RELEASE=envoy-infra-v1.2.3",
				"EARLY_PROVIDER_MERGE_COMMIT=" + commit,
				"EARLY_PROVIDER_ENVOY_IMAGE=ghcr.io/cybermonklabs/legion/envoy@sha256:" + strings.Repeat("b", 64),
			}
			output, _ := command.CombinedOutput()
			if exit := command.ProcessState.ExitCode(); exit != row.exit {
				t.Fatalf("exit %d, want %d: %s", exit, row.exit, output)
			}
			recorded, err := os.ReadFile(filepath.Join(evidence, "evidence.json"))
			if err != nil {
				t.Fatal(err)
			}
			var got struct{ Verdict, Reason string }
			if err := json.Unmarshal(recorded, &got); err != nil {
				t.Fatal(err)
			}
			if got.Verdict != row.verdict || !strings.Contains(got.Reason, row.reason) {
				t.Fatalf("evidence %+v, want verdict %q and a reason naming %q", got, row.verdict, row.reason)
			}
		})
	}
}
