// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_routes_test.go
//
// The GitHub stand-in's two routes that leave the API, git's smart HTTP and a job log's redirect,
// each served only to a token the stand minted. The stand's API routes are in github_test.go.
package proxyrulestest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// standToken mints one token of the stand's installation 7 for the repositories named, as the
// broker's minter asks for a narrowed scope, and answers it.
func standToken(t *testing.T, service *Service, repositories ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"repositories": repositories, "permissions": map[string]string{"contents": "read"}})
	if err != nil {
		t.Fatal(err)
	}
	answer, err := http.Post(service.URL()+"/app/installations/7/access_tokens", "application/json", strings.NewReader(string(body)))
	if err != nil {
		t.Fatalf("mint a token: %v", err)
	}
	defer answer.Body.Close()
	var minted struct {
		Token string `json:"token"`
	}
	if err := json.NewDecoder(answer.Body).Decode(&minted); err != nil || answer.StatusCode != http.StatusCreated || minted.Token == "" {
		t.Fatalf("the token request answered %d, %q, %v; want 201 and a token", answer.StatusCode, minted.Token, err)
	}
	return minted.Token
}

// TestGitHubStandServesGitOnlyToAMintedToken: git's smart HTTP under /{owner}/{repo}.git/ serves
// a bare repository of GitRoot through git's own http-backend to Basic x-access-token:<token> of a
// token the stand minted whose scope reaches the repository, and refuses every other credential,
// none among them, so git's ls-remote of that repository fails. Each call is recorded with the
// credential's SHA-256, whether the stand minted it, and the status it was answered.
func TestGitHubStandServesGitOnlyToAMintedToken(t *testing.T) {
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	runGit := func(dir string, args ...string) (string, error) {
		t.Helper()
		cmd := exec.CommandContext(t.Context(), git, args...)
		cmd.Dir = dir
		cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
			"GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_AUTHOR_NAME=stand", "GIT_AUTHOR_EMAIL=stand@example.test",
			"GIT_COMMITTER_NAME=stand", "GIT_COMMITTER_EMAIL=stand@example.test")
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	seed, root := t.TempDir(), t.TempDir()
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := runGit(seed, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if out, err := runGit(root, "clone", "-q", "--bare", seed, filepath.Join(root, "acme", "widget.git")); err != nil {
		t.Fatalf("make the bare repository: %v\n%s", err, out)
	}
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, GitRoot: root, Git: git, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	widget, other := standToken(t, service, "widget"), standToken(t, service, "other")
	address := strings.TrimPrefix(service.URL(), "http://")

	for _, c := range []struct {
		name, userinfo string
		served         bool
	}{
		{"a token the stand minted for the repository", "x-access-token:" + widget + "@", true},
		{"no credential", "", false},
		{"a token the stand never minted", "x-access-token:ghs_minted_by_nobody@", false},
		{"a minted token of another repository", "x-access-token:" + other + "@", false},
		{"a minted token under another user name", "someone:" + widget + "@", false},
	} {
		out, err := runGit(root, "-c", "credential.helper=", "ls-remote", "http://"+c.userinfo+address+"/acme/widget.git")
		if served := err == nil && strings.Contains(out, "refs/heads/main"); served != c.served {
			t.Errorf("%s: ls-remote served %v (%v)\n%s; want %v", c.name, served, err, out, c.served)
		}
	}
	sum := sha256.Sum256([]byte(widget))
	var recorded bool
	for _, call := range stand.Calls() {
		if call.TokenSHA256 == hex.EncodeToString(sum[:]) && call.Minted && call.Status == http.StatusOK && strings.HasPrefix(call.Path, "/acme/widget.git/") {
			recorded = true
		}
	}
	if !recorded {
		t.Errorf("the stand recorded %+v; want a 200 under the minted token's SHA-256, marked minted", stand.Calls())
	}
}

// TestGitHubStandRedirectsALogToTheSStand: GET /repos/{owner}/{repo}/actions/jobs/{id}/logs
// answers a token that reaches the repository 302 to the log under LogsURL, an address by IP
// literal, as GitHub sends a log to storage on another host; it refuses a credential the stand
// never minted 401 and a token of another repository 404, and is recorded with the status it was
// answered.
func TestGitHubStandRedirectsALogToTheSStand(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, LogsURL: "https://127.0.0.2:443", DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	widget, other := standToken(t, service, "widget"), standToken(t, service, "other")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		name, token, location string
		status                int
	}{
		{"a token that reaches the repository", widget, "https://127.0.0.2:443/logs/acme/widget/42", http.StatusFound},
		{"a credential the stand never minted", "ghs_minted_by_nobody", "", http.StatusUnauthorized},
		{"a token of another repository", other, "", http.StatusNotFound},
	} {
		request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, service.URL()+"/repos/acme/widget/actions/jobs/42/logs", nil)
		if err != nil {
			t.Fatal(err)
		}
		request.Header.Set("Authorization", "Bearer "+c.token)
		answer, err := client.Do(request)
		if err != nil {
			t.Fatalf("%s: %v", c.name, err)
		}
		answer.Body.Close()
		if answer.StatusCode != c.status || answer.Header.Get("Location") != c.location {
			t.Errorf("%s: answered %d to %q; want %d to %q", c.name, answer.StatusCode, answer.Header.Get("Location"), c.status, c.location)
		}
	}
	calls := stand.Calls()
	if len(calls) < 3 || calls[len(calls)-3].Status != http.StatusFound || calls[len(calls)-3].Path != "/repos/acme/widget/actions/jobs/42/logs" {
		t.Errorf("the stand recorded %+v; want the redirect recorded as 302", calls)
	}
}
