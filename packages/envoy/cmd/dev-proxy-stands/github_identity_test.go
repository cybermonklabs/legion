package main

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/proxyrules/proxyrulestest"
	"github.com/sjawhar/envoy/internal/githubappjwt"
	"github.com/sjawhar/envoy/internal/testwait"
)

// TestTheAppIDFlagIsTheIDGitHubAnswers: --app-id takes the unsigned decimal ids it took before,
// narrowed to the positive int64 range GET /app answers. An id with leading zeros and the
// largest id are each served as their own JSON number; zero, a sign, a non-number and an id
// past the int64 range are usage errors before any stand is served, so no id the flag admits
// is answered as 0 or as another number.
func TestTheAppIDFlagIsTheIDGitHubAnswers(t *testing.T) {
	t.Parallel()
	binary := buildStands(t)
	for _, value := range []string{"0", "-1", "+1", "abc", "", "9223372036854775808", "18446744073709551615"} {
		t.Run("refuses "+value, func(t *testing.T) {
			t.Parallel()
			cmd := exec.CommandContext(testwait.Context(t), binary, "--dir", t.TempDir(), "--app-id", value)
			output, err := cmd.CombinedOutput()
			var exit *exec.ExitError
			if !errors.As(err, &exit) || exit.ExitCode() != exitUsageError || !strings.Contains(string(output), "is no GitHub App id") {
				t.Fatalf("--app-id %q exited %v, %s; want exit %d naming the id", value, err, output, exitUsageError)
			}
		})
	}
	for _, c := range []struct {
		value string
		id    int64
	}{
		{"0042", 42},
		{"9223372036854775807", math.MaxInt64},
	} {
		t.Run("serves "+c.value, func(t *testing.T) {
			t.Parallel()
			out := startStands(t, "--app-id", c.value, "--app-slug", "bounded-app")
			keyBytes, err := os.ReadFile(out.GitHubAppKeyFile)
			if err != nil {
				t.Fatal(err)
			}
			key, err := githubappjwt.ParseKey(string(keyBytes))
			if err != nil {
				t.Fatal(err)
			}
			signed, err := githubappjwt.Sign(c.value, key, time.Now())
			if err != nil {
				t.Fatal(err)
			}
			status, body := callGitHub(t, http.DefaultClient, out.Stands[standGitHub].URL, http.MethodGet, "/app", signed)
			var app struct {
				ID   int64  `json:"id"`
				Slug string `json:"slug"`
			}
			if status != http.StatusOK || json.Unmarshal([]byte(body), &app) != nil || app.ID != c.id || app.Slug != "bounded-app" || out.GitHubAppID != c.value {
				t.Fatalf("GET /app = %d %s with report id %s; want id %d and slug bounded-app", status, body, out.GitHubAppID, c.id)
			}
		})
	}
}

func TestTheGitHubFlagsSelectOneAppAndItsCapturedResponses(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "routes.json"), []byte(`[{"method":"GET","path":"/app/hook/deliveries","file":"deliveries.json"}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "deliveries.json"), []byte(`[{"id":12345678,"status":"Invalid HTTP Response: 503","status_code":503}]`), 0o600); err != nil {
		t.Fatal(err)
	}
	out := startStands(t, "--app-id", "654321", "--app-slug", "proof-two", "--github-fixtures-dir", dir, "--installation", "acme=41")
	if out.GitHubAppID != "654321" || out.GitHubAppSlug != "proof-two" || out.GitHubCallsURL == "" {
		t.Fatal("report did not name the configured App and call route")
	}
	keyBytes, err := os.ReadFile(out.GitHubAppKeyFile)
	if err != nil {
		t.Fatal(err)
	}
	key, err := githubappjwt.ParseKey(string(keyBytes))
	if err != nil {
		t.Fatal(err)
	}
	signed, err := githubappjwt.Sign("654321", key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	other, err := githubappjwt.Sign("123456", key, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	base := out.Stands[standGitHub].URL
	for _, row := range []struct {
		token string
		want  int
	}{{signed, 200}, {other, 401}} {
		status, _ := callGitHub(t, http.DefaultClient, base, http.MethodGet, "/app/hook/deliveries", row.token)
		if status != row.want {
			t.Fatalf("App fixture status %d; want %d", status, row.want)
		}
	}
	status, body := callGitHub(t, http.DefaultClient, base, http.MethodGet, "/app", signed)
	if status != 200 || !strings.Contains(body, `"slug":"proof-two"`) {
		t.Fatalf("App answer = %d %s", status, body)
	}
	// Mint at the existing token route, then spend it on the TLS twin of this same App.
	status, body = mintAt(t, base, 41, `{"permissions":{"metadata":"read"}}`)
	var minted struct {
		Token string `json:"token"`
	}
	if status != 201 || json.Unmarshal([]byte(body), &minted) != nil || minted.Token == "" {
		t.Fatal("stand minted no installation token")
	}
	if status, _ := callGitHub(t, trustingTheStands(t, out.CACertFile), out.Stands[standGitHubTLS].URL, http.MethodGet, "/repos/acme/proofs", minted.Token); status != 200 {
		t.Fatalf("installation read = %d", status)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, out.GitHubCallsURL, nil)
	if err != nil {
		t.Fatal(err)
	}
	response, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer response.Body.Close()
	data, err := io.ReadAll(response.Body)
	if err != nil {
		t.Fatal(err)
	}
	var calls []proxyrulestest.GitHubCall
	if err := json.Unmarshal(data, &calls); err != nil {
		t.Fatal(err)
	}
	if len(calls) != 5 || calls[0].AppID != "654321" || calls[0].JWTIssuer != "654321" || calls[1].JWTIssuer != "123456" || calls[1].AppID != "" || calls[4].AppID != "654321" || calls[4].InstallationID != 41 {
		t.Fatalf("App call identities = %+v", calls)
	}
	for _, credential := range []string{signed, other, minted.Token} {
		if strings.Contains(string(data), credential) {
			t.Fatal("calls route exposed a credential")
		}
	}
}
