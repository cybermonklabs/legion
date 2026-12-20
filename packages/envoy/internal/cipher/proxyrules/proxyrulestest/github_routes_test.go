// packages/envoy/internal/cipher/proxyrules/proxyrulestest/github_routes_test.go
//
// The GitHub stand-in's two routes that leave the API, git's smart HTTP and a job log's redirect,
// each served only to a token the stand minted that holds what GitHub asks of it there. The
// stand's API routes are in github_test.go, and a token's expiry on every route in
// github_expiry_test.go.
package proxyrulestest

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// standToken mints one token of the stand's installation 7 holding permissions, for the
// repositories named, or every repository where it names none, as the broker's minter asks for a
// scope, and answers it.
func standToken(t *testing.T, service *Service, permissions map[string]string, repositories ...string) string {
	t.Helper()
	body, err := json.Marshal(map[string]any{"repositories": repositories, "permissions": permissions})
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

// gitFixture is a bare repository acme/widget.git under a git root of its own, cloned from a seed
// repository of one commit on main, and the git on PATH that made them.
type gitFixture struct {
	t          *testing.T
	git        string
	seed, root string
}

func newGitFixture(t *testing.T) gitFixture {
	t.Helper()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	f := gitFixture{t: t, git: git, seed: t.TempDir(), root: t.TempDir()}
	for _, args := range [][]string{{"init", "-q", "-b", "main"}, {"commit", "-q", "--allow-empty", "-m", "first"}} {
		if out, err := f.run(f.seed, args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	if out, err := f.run(f.root, "clone", "-q", "--bare", f.seed, f.bare()); err != nil {
		t.Fatalf("make the bare repository: %v\n%s", err, out)
	}
	return f
}

func (f gitFixture) bare() string { return filepath.Join(f.root, "acme", "widget.git") }

// run runs git in dir with no configuration of the machine's and no prompt, so a refusal fails
// the command rather than waiting on a person.
func (f gitFixture) run(dir string, args ...string) (string, error) {
	f.t.Helper()
	cmd := exec.CommandContext(f.t.Context(), f.git, args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1", "GIT_TERMINAL_PROMPT=0",
		"GIT_ASKPASS=", "SSH_ASKPASS=", "GIT_AUTHOR_NAME=stand", "GIT_AUTHOR_EMAIL=stand@example.test",
		"GIT_COMMITTER_NAME=stand", "GIT_COMMITTER_EMAIL=stand@example.test")
	out, err := cmd.CombinedOutput()
	return string(out), err
}

// recorded reports whether the stand recorded a call answered status under token's SHA-256,
// marked minted, at a path that starts with prefix.
func recorded(stand *GitHubStand, token string, status int, prefix string) bool {
	sum := sha256.Sum256([]byte(token))
	for _, call := range stand.Calls() {
		if call.TokenSHA256 == hex.EncodeToString(sum[:]) && call.Minted && call.Status == status && strings.HasPrefix(call.Path, prefix) {
			return true
		}
	}
	return false
}

// TestGitHubStandServesGitOnlyToAMintedToken: git's smart HTTP under /{owner}/{repo}.git/ serves
// a bare repository of GitRoot through git's own http-backend to Basic x-access-token:<token> of a
// token the stand minted whose scope reaches the repository, and refuses every other credential,
// none among them, so git's ls-remote of that repository fails. Each call is recorded with the
// credential's SHA-256, whether the stand minted it, and the status it was answered.
func TestGitHubStandServesGitOnlyToAMintedToken(t *testing.T) {
	f := newGitFixture(t)
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, GitRoot: f.root, Git: f.git, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	contents := map[string]string{"contents": "read"}
	widget, other := standToken(t, service, contents, "widget"), standToken(t, service, contents, "other")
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
		out, err := f.run(f.root, "-c", "credential.helper=", "ls-remote", "http://"+c.userinfo+address+"/acme/widget.git")
		if served := err == nil && strings.Contains(out, "refs/heads/main"); served != c.served {
			t.Errorf("%s: ls-remote served %v (%v)\n%s; want %v", c.name, served, err, out, c.served)
		}
	}
	if !recorded(stand, widget, http.StatusOK, "/acme/widget.git/") {
		t.Errorf("the stand recorded %+v; want a 200 under the minted token's SHA-256, marked minted", stand.Calls())
	}
}

// TestGitHubStandServesGitByTheContentsATokenHolds: git's smart HTTP asks of a token what GitHub's
// own git service asks: a clone, a fetch or an ls-remote (git-upload-pack) needs contents at
// read, and a push (git-receive-pack) needs contents at write. So a token without contents lists
// nothing, a token of contents at read lists main and pushes nothing, and a token of contents at
// write lists main and pushes. Each refusal is GitHub's 403, recorded under the refused token.
func TestGitHubStandServesGitByTheContentsATokenHolds(t *testing.T) {
	f := newGitFixture(t)
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, GitRoot: f.root, Git: f.git, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	address := strings.TrimPrefix(service.URL(), "http://")

	for _, c := range []struct {
		holder         string
		permissions    map[string]string
		listed, pushed bool
	}{
		{"metadata alone", map[string]string{"metadata": "read"}, false, false},
		{"contents at read", map[string]string{"contents": "read"}, true, false},
		{"contents at write", map[string]string{"contents": "write"}, true, true},
	} {
		token := standToken(t, service, c.permissions, "widget")
		url := "http://x-access-token:" + token + "@" + address + "/acme/widget.git"
		out, err := f.run(f.root, "-c", "credential.helper=", "ls-remote", url)
		if listed := err == nil && strings.Contains(out, "refs/heads/main"); listed != c.listed {
			t.Errorf("a token of %s: ls-remote listed main %v (%v)\n%s; want %v", c.holder, listed, err, out, c.listed)
		}
		ref := "refs/heads/pushed-" + strings.ReplaceAll(c.holder, " ", "-")
		out, err = f.run(f.seed, "-c", "credential.helper=", "push", url, "main:"+ref)
		_, unknown := f.run(f.root, "--git-dir", f.bare(), "rev-parse", "--verify", "--quiet", ref)
		if pushed := err == nil && unknown == nil; pushed != c.pushed {
			t.Errorf("a token of %s: the push of %s landed %v (%v)\n%s; want %v", c.holder, ref, pushed, err, out, c.pushed)
		}
		if refused := recorded(stand, token, http.StatusForbidden, "/acme/widget.git/"); refused != (!c.listed || !c.pushed) {
			t.Errorf("a token of %s: the stand recorded a 403 under it %v; want %v: %+v", c.holder, refused, !c.listed || !c.pushed, stand.Calls())
		}
	}
}

// TestGitHubStandAsksContentsAtWriteOfEachPushRequest: a push is two requests, GET
// info/refs?service=git-receive-pack for the refs and POST git-receive-pack for the pack, and
// GitHub asks contents at write of each one, so a caller that skips the first is refused the
// second. Real git always sends both, so the push test above still fails its push when the stand
// checks only one of them; here each request goes alone. A token of contents at read is answered
// 403 naming contents:write, and a token of contents at write is passed to git's backend.
func TestGitHubStandAsksContentsAtWriteOfEachPushRequest(t *testing.T) {
	f := newGitFixture(t)
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, GitRoot: f.root, Git: f.git, DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	reader := standToken(t, service, map[string]string{"contents": "read"}, "widget")
	writer := standToken(t, service, map[string]string{"contents": "write"}, "widget")

	for _, r := range []struct {
		name, method, path, contentType string
	}{
		{"the refs a push asks for", http.MethodGet, "/acme/widget.git/info/refs?service=git-receive-pack", ""},
		{"the pack a push posts", http.MethodPost, "/acme/widget.git/git-receive-pack", "application/x-git-receive-pack-request"},
	} {
		for _, c := range []struct {
			holder, token string
			refused       bool
		}{
			{"contents at read", reader, true},
			{"contents at write", writer, false},
		} {
			request, err := http.NewRequestWithContext(t.Context(), r.method, service.URL()+r.path, strings.NewReader(""))
			if err != nil {
				t.Fatal(err)
			}
			request.SetBasicAuth("x-access-token", c.token)
			if r.contentType != "" {
				request.Header.Set("Content-Type", r.contentType)
			}
			answer, err := http.DefaultClient.Do(request)
			if err != nil {
				t.Fatalf("%s with a token of %s: %v", r.name, c.holder, err)
			}
			body, _ := io.ReadAll(answer.Body)
			answer.Body.Close()
			refused := answer.StatusCode == http.StatusForbidden && strings.Contains(string(body), "contents:write")
			if refused != c.refused || answer.StatusCode == http.StatusUnauthorized {
				t.Errorf("%s (%s %s) alone, with a token of %s: answered %d %s; want refused 403 naming contents:write %v",
					r.name, r.method, r.path, c.holder, answer.StatusCode, body, c.refused)
			}
		}
	}
}

// TestGitHubStandRedirectsALogToTheSStand: GET /repos/{owner}/{repo}/actions/jobs/{id}/logs
// answers a token of actions at read that reaches the repository 302 to the log under LogsURL, an
// address by IP literal, as GitHub sends a log to storage on another host. It refuses a token
// without actions 403, as GitHub refuses one, a credential the stand never minted 401 and a token
// of another repository 404, and is recorded with the status it was answered.
func TestGitHubStandRedirectsALogToTheSStand(t *testing.T) {
	service := newService(t, ServiceOptions{Plain: true})
	stand := NewGitHubStand(GitHubOptions{Installations: map[string]int64{"acme": 7}, LogsURL: "https://127.0.0.2:443", DistinctTokens: true})
	service.AnswerWith(stand.Answer)
	actions := map[string]string{"actions": "read"}
	widget, other := standToken(t, service, actions, "widget"), standToken(t, service, actions, "other")
	contents := standToken(t, service, map[string]string{"contents": "read"}, "widget")
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	for _, c := range []struct {
		name, token, location string
		status                int
	}{
		{"a token of actions at read that reaches the repository", widget, "https://127.0.0.2:443/logs/acme/widget/42", http.StatusFound},
		{"a token of contents at read, without actions", contents, "", http.StatusForbidden},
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
	if !recorded(stand, widget, http.StatusFound, "/repos/acme/widget/actions/jobs/42/logs") {
		t.Errorf("the stand recorded %+v; want the redirect recorded as 302", stand.Calls())
	}
}
