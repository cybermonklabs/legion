package main

import (
	"bytes"
	"encoding/json"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/paneuser"
)

func TestTheRelayWaitsForTheRetainedReviewBeforeCreatingItsPull(t *testing.T) {
	t.Parallel()
	candidates, _ := realGHCandidates()
	if len(candidates) == 0 {
		t.Skip("no real gh on PATH; set LEGION_GH_PATH to run the real pr create path")
	}
	const repo, branch = "acme/widgets", "legion/ACME-9.join"
	const reviewToken, implementToken = "ghs_relay_reviewer", "ghs_relay_branch_preparer"
	const pullURL = "https://github.com/" + repo + "/pull/17"
	const pending = "RETAINED_REVIEW_PENDING"
	var daemonStatus atomic.Int32
	daemonStatus.Store(http.StatusConflict)
	daemonURL, bootFile := ghPullTestDaemon(t, repo, branch, func() int { return int(daemonStatus.Load()) })
	env, proxy := ghRelayRig(t)
	env["LEGION_GH_PATH"] = candidates[0]
	env["LEGION_ROLE"] = "reviewer"
	env["LEGION_DAEMON_URL"] = daemonURL
	env["LEGION_GENERATION"] = "1"
	env["LEGION_BOOT_TOKEN_FILE"] = bootFile
	credential := ghconfig.BranchCredential{Repository: repo, Branch: branch, Token: implementToken}
	if _, err := ghconfig.Write(ghconfig.Dir(env["LEGION_GH_OWNERS_DIR"], "acme"),
		ghconfig.Render(reviewToken, "review", time.Now().Add(time.Hour)).WithBranchCredential(credential), paneuser.Modes{}); err != nil {
		t.Fatal(err)
	}
	var refs, pulls atomic.Int32
	proxy.mu.Lock()
	proxy.handle = func(w http.ResponseWriter, req *http.Request, body []byte) bool {
		w.Header().Set("Content-Type", "application/json")
		auth := req.Header.Get("Authorization")
		switch {
		case req.URL.Path == "/repos/"+repo && req.Method == http.MethodGet:
			_, _ = io.WriteString(w, `{"full_name":"`+repo+`","visibility":"private","node_id":"R_1"}`)
		case req.URL.Path == "/repos/"+repo+"/git/refs" && req.Method == http.MethodPost:
			if auth != "token "+implementToken || !bytes.Contains(body, []byte(`"ref":"refs/heads/`+branch+`"`)) {
				t.Error("branch creation did not use the scoped credential for its ref")
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			refs.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"ref":"refs/heads/`+branch+`"}`)
		case req.URL.Path == "/repos/"+repo+"/pulls" && req.Method == http.MethodPost:
			pulls.Add(1)
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"number":17,"html_url":"`+pullURL+`"}`)
		case req.URL.Path == "/graphql" && bytes.Contains(body, []byte("createPullRequest")):
			pulls.Add(1)
			if auth != "token "+implementToken {
				t.Error("gh pr create used a token other than the scoped credential")
				w.WriteHeader(http.StatusForbidden)
				return true
			}
			_, _ = io.WriteString(w, `{"data":{"createPullRequest":{"pullRequest":{"id":"PR_17","url":"`+pullURL+`"}}}}`)
		case req.URL.Path == "/graphql" && bytes.Contains(body, []byte("RepositoryInfo")):
			_, _ = io.WriteString(w, `{"data":{"repository":{"id":"R_1","name":"widgets","owner":{"login":"acme"},"viewerPermission":"WRITE","defaultBranchRef":{"name":"main"}}}}`)
		case req.URL.Path == "/graphql" && bytes.Contains(body, []byte("PullRequestForBranch")):
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequests":{"nodes":[]},"defaultBranchRef":{"name":"main"}}}}`)
		default:
			return false
		}
		return true
	}
	proxy.mu.Unlock()

	create := []string{"pr", "create", "-R", repo, "--head", branch, "--base", "main", "--title", "Saved review", "--body", "Review of the saved input."}
	if run := ghRelayRun(t, env, "api", "--method", "POST", "repos/"+repo+"/git/refs", "-f", "ref=refs/heads/"+branch, "-f", "sha="+strings.Repeat("1", 40)); run.code != 0 || refs.Load() != 1 {
		t.Fatalf("before receipt, branch-ref command exit %d, writes %d, stdout %q, stderr %q; want one successful scoped ref creation", run.code, refs.Load(), run.stdout, run.stderr)
	}
	noAuthority := maps.Clone(env)
	delete(noAuthority, "LEGION_DAEMON_URL")
	delete(noAuthority, "LEGION_GENERATION")
	delete(noAuthority, "LEGION_BOOT_TOKEN_FILE")
	if run := ghRelayRun(t, noAuthority, create...); run.code == 0 || pulls.Load() != 0 ||
		!strings.Contains(run.stderr, "Could not read the current branch preparation from the Legion daemon.") {
		t.Fatalf("without daemon identity, gh pr create exit %d, pull creations %d, stderr %q; want a refusal before sending either credential", run.code, pulls.Load(), run.stderr)
	}
	for _, args := range [][]string{
		create,
		{"api", "--method", "POST", "repos/" + repo + "/pulls", "-f", "head=" + branch, "-f", "base=main", "-f", "title=Rest pull"},
	} {
		run := ghRelayRun(t, env, args...)
		t.Logf("before receipt, real gh %q exit %d, pull creations %d, stderr %q", args, run.code, pulls.Load(), run.stderr)
		if run.code == 0 || pulls.Load() != 0 || !strings.Contains(run.stderr, pending) {
			t.Fatalf("before receipt, %q exit %d, pull creations %d, stdout %q, stderr %q; want observable refusal %s and no GitHub pull creation", args, run.code, pulls.Load(), run.stdout, run.stderr, pending)
		}
	}
	daemonStatus.Store(http.StatusOK)
	if run := ghRelayRun(t, env, create...); run.code != 0 || pulls.Load() != 1 || !strings.Contains(run.stdout, pullURL) {
		t.Fatalf("after receipt, gh pr create exit %d, pull creations %d, stdout %q, stderr %q; want one successful scoped pull", run.code, pulls.Load(), run.stdout, run.stderr)
	}
}

func ghPullTestDaemon(t *testing.T, repo, branch string, status func() int) (address, bootFile string) {
	t.Helper()
	const bootToken = "relay-fixture-boot-token"
	bootFile = filepath.Join(t.TempDir(), "boot")
	if err := os.WriteFile(bootFile, []byte(bootToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	daemon := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/legion/v1/repositories/visibility" {
			http.NotFound(w, r)
			return
		}
		var request struct {
			BootToken  string `json:"bootToken"`
			Generation uint64 `json:"generation"`
			Repository string `json:"repository"`
			Branch     string `json:"branch"`
			Base       string `json:"base"`
		}
		if r.Method != http.MethodPost || r.URL.Path != "/legion/v1/reviews/pull-creation" ||
			json.NewDecoder(r.Body).Decode(&request) != nil || request.BootToken != bootToken ||
			request.Generation != 1 || request.Repository != repo || request.Branch != branch || request.Base != "main" {
			t.Errorf("invalid daemon request %s %s", r.Method, r.URL.Path)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		if answer := status(); answer != http.StatusOK {
			w.WriteHeader(answer)
			_, _ = io.WriteString(w, `{"code":"RETAINED_REVIEW_PENDING","error":"requires the changed retained receipt"}`)
			return
		}
		_, _ = io.WriteString(w, `{"preparesBranch":true}`)
	}))
	t.Cleanup(daemon.Close)
	return daemon.URL, bootFile
}
