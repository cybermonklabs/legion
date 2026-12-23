//go:build e2e

package main

// The live proof of the server's GitHub call counts and covered repositories: each test starts the
// real envoy-dispatch process on a Postgres database of its own, behind the TLS front door of
// served_addresses_e2e_test.go's rig (newE2ERig, e2eRig.start), signs a person in through
// packages/envoy/cmd/dev-oidc-issuer where a step needs one, checks broker tokens against the stub
// broker of internal/ciphertoken/ciphertokentest, and runs this checkout's `dispatch` command with
// Bun. Each step is one subtest, named after the step, and none is skipped.
//
//   - TestGitHubCountsServerCountsResultsAndProxyCallsApart gives the process a throwaway GitHub
//     App whose every call goes to a loopback GitHub (countsGitHub, DISPATCH_GITHUB_API_BASE) that
//     answers each call with GitHub's rate headers. `dispatch results` reads an issue's check CI
//     proves from Dispatch's own CI record, which the test seeds as the CI-lane intake writes it
//     (cieventstest), and sends GitHub no CI request; its calls there are its read of the
//     repository acme/results, for its default branch, and its read of the pull requests of a
//     result's commit no stored head names. A signed-in person reads a pull request
//     through /api/github/rest/*, and GET /metrics then counts each read under its own caller kind,
//     results and proxy, in envoy_dispatch_github_requests_total and
//     envoy_dispatch_github_request_seconds, and the rate reading's first pass, which starts with
//     the process, under rate_reading and the App, app-4242.
//   - TestGitHubCountsServerListsTheCoveredRepositoriesToAService reads GET
//     /api/v2/covered-repositories with an account entry's broker token, which names a service,
//     system:serviceaccount:<namespace>:<name>, and no person under the project scope named with
//     no project (e2eRig.holdsAccountEntry): the repository of a merged head and a project's
//     default repository, stored in the process's database, sorted and in lower case.
//   - TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson mints a personal token with a
//     signed-in person's cookie, and `dispatch api` with it at /api/v1/covered-repositories (the
//     command sends paths under /api/v1 alone, and the route's one row serves both versions), and
//     a bearer GET of /api/v2/covered-repositories, are each 403 SERVICE_CALLER_REQUIRED.
//
// No runner script drives them; they run with go test from packages/envoy, bun on PATH:
//
//	DISPATCH_TEST_DATABASE_URL=postgres://<user>@127.0.0.1:<port>/<database>?sslmode=disable \
//	  [SERVED_ADDRESSES_E2E_DISPATCH_BIN=<envoy-dispatch>] [SERVED_ADDRESSES_E2E_ISSUER_BIN=<dev-oidc-issuer>] \
//	  [SERVED_ADDRESSES_E2E_DISPATCH_CLI=<bin/dispatch.ts>] \
//	  go test -tags e2e -count=1 -run '^TestGitHub(CountsServer|QuotaOnRunningDispatch)' ./cmd/dispatch/
//
// DISPATCH_TEST_DATABASE_URL names the Postgres server the tests make and drop a database on for
// each process (storetest.Open). The three optional variables are the rig's (e2eDispatchBinEnv,
// e2eIssuerBinEnv, e2eDispatchCLIEnv): unset, the tests build envoy-dispatch and dev-oidc-issuer
// from this checkout and run this checkout's packages/envoy-client/bin/dispatch.ts, whose tree
// needs its Bun dependencies installed (`bun install --frozen-lockfile --ignore-scripts`); where
// this checkout has none, SERVED_ADDRESSES_E2E_DISPATCH_CLI names the dispatch.ts of a copy that
// has them. A negative control names a build of a changed tree in SERVED_ADDRESSES_E2E_DISPATCH_BIN.

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/ciphertoken/ciphertokentest"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/cievents/cieventstest"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// The reads the counts test makes of its loopback GitHub: the head of the issue's pull request,
// acme/results#3, whose check runs the results read reads from Dispatch's record and must not list
// at GitHub; the commit of c2's pass, which heads no stored pull request, so the results read asks
// GitHub for the repository acme/results, for its default branch, and for that commit's pull
// requests; and the pull request a person reads through the GitHub proxy.
const (
	countsHeadSHA         = "3c9a0d6e1f2b4a5c8d7e6f0a1b2c3d4e5f6a7b8c"
	countsCheckRunsPath   = "/repos/acme/results/commits/" + countsHeadSHA + "/check-runs"
	countsResultCommit    = "4d0b1e7f2a3c5b6d9e8f7a1b2c3d4e5f6a7b8c9d"
	countsResultsRepoPath = "/repos/acme/results"
	countsResultPullsPath = "/repos/acme/results/commits/" + countsResultCommit + "/pulls"
	countsPullPath        = "/repos/acme/widgets/pulls/1"
	countsProxyPath       = "/api/github/rest" + countsPullPath
	countsCICheck         = "go-checks"
	countsInstallation    = "1"
	countsRefusalPath     = "/repos/acme/widgets/pulls/2"
)

// countsGitHub is the loopback GitHub of the counts test: one installation, 1, of the account
// acme, covering every repository; the App's own reads under its JWT (the App, an empty
// installation list for the rate reading, each repository's installation and the token mint); and,
// under an installation token, the repository acme/results, no pull request of countsResultCommit
// and the pull request acme/widgets#1. Every other answer is a 404, and each, a 404 among them,
// carries GitHub's rate headers for the core budget. It counts each call an installation token
// makes, by path.
type countsGitHub struct {
	reset  int64
	mu     sync.Mutex
	minted int
	reads  map[string]int
}

func newCountsGitHub() *countsGitHub {
	return &countsGitHub{reset: time.Now().Add(time.Hour).Unix(), reads: map[string]int{}}
}

func (g *countsGitHub) serve(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	defer g.mu.Unlock()
	header := w.Header()
	header.Set("X-RateLimit-Resource", "core")
	header.Set("X-RateLimit-Limit", "5000")
	header.Set("X-RateLimit-Used", "250")
	header.Set("X-RateLimit-Remaining", "4750")
	header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset, 10))
	permissions := map[string]string{"checks": "read", "pull_requests": "read", "metadata": "read", "statuses": "read", "contents": "read"}
	if !strings.HasPrefix(r.Header.Get("Authorization"), "Bearer ghs_") {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/app":
			_, _ = fmt.Fprint(w, `{"id":4242,"slug":"github-counts"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/app/installations":
			_, _ = fmt.Fprint(w, `[]`)
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/") && strings.HasSuffix(r.URL.Path, "/installation"):
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 1, "app_slug": "github-counts", "account": map[string]any{"login": "acme"}, "permissions": permissions})
		case r.Method == http.MethodPost && r.URL.Path == "/app/installations/"+countsInstallation+"/access_tokens":
			g.minted++
			w.WriteHeader(http.StatusCreated)
			_ = json.NewEncoder(w).Encode(map[string]any{
				"token": fmt.Sprintf("ghs_counts_%d", g.minted), "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339), "permissions": permissions,
			})
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
		}
		return
	}
	g.reads[r.URL.Path]++
	switch {
	case r.Method == http.MethodGet && r.URL.Path == countsResultsRepoPath:
		_, _ = fmt.Fprint(w, `{"full_name":"acme/results","default_branch":"main"}`)
	case r.Method == http.MethodGet && r.URL.Path == countsResultPullsPath:
		_, _ = fmt.Fprint(w, `[]`)
	case r.Method == http.MethodGet && r.URL.Path == countsPullPath:
		_, _ = fmt.Fprint(w, `{"number":1,"state":"open"}`)
	case r.Method == http.MethodGet && r.URL.Path == countsRefusalPath:
		header.Set("X-RateLimit-Used", "5000")
		header.Set("X-RateLimit-Remaining", "0")
		header.Set("X-RateLimit-Reset", strconv.FormatInt(g.reset+60, 10))
		w.WriteHeader(http.StatusForbidden)
		_, _ = fmt.Fprint(w, `{"message":"API rate limit exceeded"}`)
	default:
		w.WriteHeader(http.StatusNotFound)
		_, _ = fmt.Fprint(w, `{"message":"Not Found"}`)
	}
}

// readsOf is how many calls an installation token made to path.
func (g *countsGitHub) readsOf(path string) int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.reads[path]
}

// sent is every path an installation token called, with its count, sorted, for a failure to name.
func (g *countsGitHub) sent() string {
	g.mu.Lock()
	defer g.mu.Unlock()
	lines := make([]string, 0, len(g.reads))
	for path, count := range g.reads {
		lines = append(lines, fmt.Sprintf("%s=%d", path, count))
	}
	slices.Sort(lines)
	return strings.Join(lines, " ")
}

// exec runs statement with args on the process's own database, which is how a test stores a row no
// route writes: a pull request head, as an event or a reconcile stores one.
func (s *e2eServer) exec(t *testing.T, what, statement string, args ...any) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), s.process.databaseURL)
	if err != nil {
		t.Fatalf("connect to the process's database to store %s: %v", what, err)
	}
	defer conn.Close(context.Background())
	if _, err := conn.Exec(t.Context(), statement, args...); err != nil {
		t.Fatalf("store %s: %v", what, err)
	}
}

// signedProof is the Authorization and DPoP headers of caller's request method target presenting
// token: e2eProof for a request at another path than /api/v1/whoami, the proof's htu target itself.
func signedProof(t *testing.T, caller *ciphertokentest.Caller, method, target, token string) http.Header {
	t.Helper()
	signed := caller.Signed(t, method, target, token)
	return http.Header{"Authorization": {signed.Header.Get("Authorization")}, "Dpop": {signed.Header.Get("DPoP")}}
}

// e2eCommand is one run of the dispatch command: its exit code, its standard output, and its
// standard output and error together.
type e2eCommand struct {
	code         int
	stdout, said string
}

// dispatchCommand runs the dispatch command with args as c-l-cli runs it: with Bun, as the agent
// session e2eSession, DISPATCH_URL the canonical address and DISPATCH_TOKEN token, reaching the
// example hosts through a CONNECT proxy to the front door (serveConnect) and trusting the run's
// CA, with a home of its own and nothing else of the test's environment.
func (s *e2eServer) dispatchCommand(t *testing.T, token string, args ...string) e2eCommand {
	t.Helper()
	bun, cli := e2eDispatchCLI(t)
	home := t.TempDir()
	authority := filepath.Join(home, "front-door-ca.pem")
	if err := os.WriteFile(authority, s.rig.caPEM, 0o600); err != nil {
		t.Fatal(err)
	}
	connect := s.serveConnect(t)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bun, append([]string{cli}, args...)...)
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + e2eSession,
		"DISPATCH_URL=" + e2eCanonical, "DISPATCH_TOKEN=" + token,
		"HTTPS_PROXY=http://" + connect, "NODE_EXTRA_CA_CERTS=" + authority,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	runErr := cmd.Run()
	if cmd.ProcessState == nil {
		t.Fatalf("dispatch %s did not run: %v", strings.Join(args, " "), runErr)
	}
	return e2eCommand{
		code:   cmd.ProcessState.ExitCode(),
		stdout: stdout.String(),
		said:   strings.TrimSpace(stdout.String() + "\n" + stderr.String()),
	}
}

// gitHubSample is one sample of a GitHub series /metrics serves: its name, its labels and its
// value.
type gitHubSample struct {
	name   string
	labels map[string]string
	value  float64
}

// metricsLabel is one label of a sample as the registry writes it: name="value".
var metricsLabel = regexp.MustCompile(`([a-z_]+)="([^"]*)"`)

// gitHubSamples selects Dispatch's request and quota series from the real scrape.
func gitHubSamples(t *testing.T, text string) []gitHubSample {
	t.Helper()
	var samples []gitHubSample
	for line := range strings.Lines(text) {
		line = strings.TrimSpace(line)
		if !strings.HasPrefix(line, "envoy_dispatch_github_") && !strings.HasPrefix(line, "github_api_rate_limit_") {
			continue
		}
		space := strings.LastIndexByte(line, ' ')
		value, err := strconv.ParseFloat(line[space+1:], 64)
		if space < 0 || err != nil {
			t.Fatalf("a /metrics line holds no value: %q", line)
		}
		name, labels, _ := strings.Cut(line[:space], "{")
		sample := gitHubSample{name: name, labels: map[string]string{}, value: value}
		for _, label := range metricsLabel.FindAllStringSubmatch(labels, -1) {
			sample.labels[label[1]] = label[2]
		}
		samples = append(samples, sample)
	}
	return samples
}

// counted is the sum of the samples of name whose labels hold every label of match.
func counted(samples []gitHubSample, name string, match map[string]string) float64 {
	var total float64
	for _, sample := range samples {
		if sample.name != name {
			continue
		}
		holds := true
		for label, value := range match {
			holds = holds && sample.labels[label] == value
		}
		if holds {
			total += sample.value
		}
	}
	return total
}

// TestGitHubCountsServerCountsResultsAndProxyCallsApart runs the results read and the GitHub proxy
// on the real process against countsGitHub, and reads what /metrics counted of each.
func TestGitHubCountsServerCountsResultsAndProxyCallsApart(t *testing.T) {
	rig := newE2ERig(t)
	github := newCountsGitHub()
	fake := githubtest.Serve(t, githubtest.Spec{Handle: github.serve})
	settings := rig.settings(rig.atCanonical)
	maps.Copy(settings, githubAppEnv(t, fake.URL))
	server := rig.start(t, rig.dispatchBin, settings)
	// session is the person's session cookie, and issue the key of the issue whose check CI
	// proves; a later step that needs either fails at once where the step that makes it did not.
	var session *http.Cookie
	const title = "Read by the results read and the GitHub proxy"

	t.Run("a person signs in at a.example.test", func(t *testing.T) {
		signIn := server.signIn(t, "a.example.test")
		if signIn.cookie == nil {
			t.Fatalf("the sign-in at a.example.test set no session cookie: start %s, authorization %s, callback %s", signIn.started, signIn.authorized, signIn.called)
		}
		session = signIn.cookie
	})

	t.Run("an issue whose Verification check CI proves, at its open pull request's stored head, which Dispatch's CI record holds passing", func(t *testing.T) {
		if session == nil {
			t.Fatal("no person signed in, whom the issue's project names as its default assignee")
		}
		server.seed(t, title)
		key := server.issues[title]
		verification := ":::check{#c1 negative_control=\"A head whose " + countsCICheck + " run failed.\" ci_check=\"" + countsCICheck + "\"}\n" +
			"The server builds at the head.\n:::\n\n:::check{#c2 surface=\"cli\" run=\"go test ./...\"}\nThe server's tests pass.\n:::\n"
		written := server.api(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", e2eWrite(map[string]any{"name": "verification.md", "content": verification}))
		var document struct {
			Artifact struct {
				ID string `json:"id"`
			} `json:"artifact"`
		}
		if written.status != http.StatusCreated || json.Unmarshal(written.body, &document) != nil || document.Artifact.ID == "" {
			t.Fatalf("write the Verification document of %s: %s", key, written)
		}
		server.exec(t, "the head of "+key+"'s pull request", `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at)
			values ('acme/results', 3, $1, 'legion/work', 'main', 'open', $2, now(), now())
		`, countsHeadSHA, key)
		// c2's pass at a commit of acme/results that heads no stored pull request: the results read
		// asks GitHub for the repository acme/results, for its default branch, and for that commit's
		// pull requests, its only calls there.
		server.exec(t, "c2's pass at "+countsResultCommit, `
			insert into check_results (issue_key, check_issue_key, check_artifact_id, check_block_id, check_version,
				check_sha256, role, commit_sha, commit_repo, verdict, failed, actor)
			select $1, $1, artifact_id, block_id, changed_version, text_sha256, 'tester', $2, 'acme/results', 'pass', 0,
				'{"kind":"user","id":"alice"}'::jsonb
			from document_blocks where artifact_id = $3::uuid and block_id = 'c2'
		`, key, countsResultCommit, document.Artifact.ID)
		// The head whole in Dispatch's CI record, as the CI-lane intake writes it from GitHub's
		// events: run 9001 of GitHub Actions passed, its suite completed with its workflow run.
		pool, err := pgxpool.New(t.Context(), server.process.databaseURL)
		if err != nil {
			t.Fatalf("connect to the process's database to seed its CI record: %v", err)
		}
		defer pool.Close()
		cieventstest.ServeForTest(t, store.NewPool(pool))
		cieventstest.New(t, store.NewPool(pool)).Head(cieventstest.Run{
			Repo: "acme/results", SHA: countsHeadSHA, Name: countsCICheck, ID: 9001, SuiteID: 9101, Conclusion: "success",
			URL: "https://github.com/acme/results/runs/9001", Title: "go-checks passed", Summary: "Every check passed.",
		})
	})

	t.Run("dispatch results reads the head's check from Dispatch's CI record and asks GitHub nothing for CI", func(t *testing.T) {
		key := server.issues[title]
		if key == "" {
			t.Fatal("no issue was made")
		}
		run := server.dispatchCommand(t, dispatchTestAgentToken, "results", "--issue", key, "--json")
		t.Logf("dispatch results --issue %s --json: exit %d", key, run.code)
		if run.code != 0 {
			t.Fatalf("dispatch results --issue %s --json exited %d:\n%s", key, run.code, run.said)
		}
		// check is one check as the results read answers it: its block id and its ci member.
		type check struct {
			BlockID string `json:"block_id"`
			CI      *struct {
				State  string `json:"state"`
				Repo   string `json:"repo"`
				Commit string `json:"commit"`
				Result string `json:"result"`
			} `json:"ci"`
		}
		var results struct {
			Checks []check `json:"checks"`
		}
		if err := json.Unmarshal([]byte(run.stdout), &results); err != nil {
			t.Fatalf("dispatch results --json printed no JSON: %v:\n%s", err, run.said)
		}
		index := slices.IndexFunc(results.Checks, func(read check) bool { return read.BlockID == "c1" })
		if index < 0 || results.Checks[index].CI == nil {
			t.Fatalf("dispatch results names no ci of check c1:\n%s", run.stdout)
		}
		ci := results.Checks[index].CI
		t.Logf("check c1's ci: state %s at %s@%s, result %s; GitHub was sent %d reads of %s and %d of %s", ci.State, ci.Repo, ci.Commit, ci.Result,
			github.readsOf(countsCheckRunsPath), countsCheckRunsPath, github.readsOf(countsResultPullsPath), countsResultPullsPath)
		if ci.State != "pass" || ci.Repo != "acme/results" || ci.Commit != countsHeadSHA || ci.Result != "ci-run:9001" {
			t.Errorf("check c1's ci is %+v, want the pass of run 9001 at acme/results@%s", *ci, countsHeadSHA)
		}
		if reads := github.readsOf(countsCheckRunsPath); reads != 0 {
			t.Errorf("GitHub was sent %d reads of %s, want none: the results read takes CI from Dispatch's record", reads, countsCheckRunsPath)
		}
		if github.readsOf(countsResultPullsPath) == 0 {
			t.Errorf("GitHub was sent no read of %s, the pull requests of c2's commit; it was sent %s", countsResultPullsPath, github.sent())
		}
	})

	t.Run("a signed-in person reads a pull request through /api/github/rest/*", func(t *testing.T) {
		if session == nil {
			t.Fatal("no person signed in")
		}
		answer := server.send(t, server.caller, http.MethodGet, e2eCanonical+countsProxyPath, http.Header{"Cookie": {session.Name + "=" + session.Value}}, "")
		t.Logf("GET %s with the session cookie: %s; GitHub was sent %d reads of %s", countsProxyPath, answer, github.readsOf(countsPullPath), countsPullPath)
		var pull struct {
			Number int    `json:"number"`
			State  string `json:"state"`
		}
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &pull) != nil || pull.Number != 1 || pull.State != "open" {
			t.Errorf("GET %s answered %s, want 200 and GitHub's pull request acme/widgets#1", countsProxyPath, answer)
		}
		if github.readsOf(countsPullPath) != 1 {
			t.Errorf("GitHub was sent %d reads of %s, want 1", github.readsOf(countsPullPath), countsPullPath)
		}
	})

	t.Run("GET /metrics counts the results read's and the proxy's calls under their own callers, and the rate reading's first pass under the App", func(t *testing.T) {
		answer := server.direct(t, http.MethodGet, "/metrics", "", nil, "")
		if answer.status != http.StatusOK {
			t.Fatalf("GET /metrics answered %s", answer)
		}
		samples := gitHubSamples(t, string(answer.body))
		for line := range strings.Lines(string(answer.body)) {
			if strings.HasPrefix(line, "envoy_dispatch_github_requests_total") || strings.HasPrefix(line, "envoy_dispatch_github_request_seconds_count") {
				t.Logf("/metrics: %s", strings.TrimSpace(line))
			}
		}
		// The results read's calls are its read of acme/results, whose default branch tells it where
		// c2's commit can stand, and its read of that commit's pull requests; the proxy's is the one
		// pull request a person read.
		for _, caller := range []struct {
			kind  string
			paths []string
		}{{"results", []string{countsResultsRepoPath, countsResultPullsPath}}, {"proxy", []string{countsPullPath}}} {
			sent := 0
			for _, path := range caller.paths {
				sent += github.readsOf(path)
			}
			requests := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": caller.kind, "installation": countsInstallation})
			timed := counted(samples, "envoy_dispatch_github_request_seconds_count", map[string]string{"caller": caller.kind})
			t.Logf("caller %s: GitHub was sent %d reads of %v under installation %s's token; envoy_dispatch_github_requests_total{caller=%q,installation=%q} sums %v, envoy_dispatch_github_request_seconds_count{caller=%q} %v",
				caller.kind, sent, caller.paths, countsInstallation, caller.kind, countsInstallation, requests, caller.kind, timed)
			if sent == 0 || requests != float64(sent) {
				t.Errorf("envoy_dispatch_github_requests_total counts %v calls of installation %s under caller %q, want the %d reads of %v GitHub was sent; it was sent %s", requests, countsInstallation, caller.kind, sent, caller.paths, github.sent())
			}
			if timed < max(requests, 1) {
				t.Errorf("envoy_dispatch_github_request_seconds counts %v calls under caller %q, want at least one and no fewer than the %v of installation %s its requests count", timed, caller.kind, requests, countsInstallation)
			}
		}
		// The rate reading's first pass, which starts with the process, lists the App's
		// installations under the App's JWT, which GitHub charges to the App, so the series count it
		// under the App, app-<id> (githubAppEnv's DISPATCH_APP_ID, 4242), and its caller kind. This
		// read does not show when main sets the recorder: the process counts the pass with the
		// recorder set before or after the router's build alike.
		const app = "app-4242"
		reading := counted(samples, "envoy_dispatch_github_requests_total", map[string]string{"caller": "rate_reading", "installation": app})
		t.Logf("caller rate_reading: envoy_dispatch_github_requests_total{caller=\"rate_reading\",installation=%q} sums %v", app, reading)
		if reading < 1 {
			t.Errorf("envoy_dispatch_github_requests_total counts %v calls of the rate reading under %s, want its first pass's installation list at least", reading, app)
		}
	})

}

func TestGitHubQuotaOnRunningDispatch(t *testing.T) {
	rig := newE2ERig(t)
	github := newCountsGitHub()
	fake := githubtest.Serve(t, githubtest.Spec{Handle: github.serve})
	settings := rig.settings(rig.atCanonical)
	maps.Copy(settings, githubAppEnv(t, fake.URL))
	server := rig.start(t, rig.dispatchBin, settings)
	session := server.signIn(t, "a.example.test").cookie
	if session == nil {
		t.Fatal("no person signed in")
	}
	headers := http.Header{"Cookie": {session.Name + "=" + session.Value}}
	if answer := server.send(t, server.caller, http.MethodGet, e2eCanonical+countsProxyPath, headers, ""); answer.status != http.StatusOK || github.readsOf(countsPullPath) != 1 {
		t.Fatalf("the quota read did not reach GitHub once: %s", answer)
	}
	refusal := server.send(t, server.caller, http.MethodGet, e2eCanonical+"/api/github/rest"+countsRefusalPath, headers, "")
	if got := github.readsOf(countsRefusalPath); got != 1 {
		t.Fatalf("GitHub received %d refusal requests, want exactly one; proxy answered %s", got, refusal)
	}
	body := server.direct(t, http.MethodGet, "/metrics", "", nil, "")
	if body.status != http.StatusOK {
		t.Fatalf("quota scrape answered %s", body)
	}
	samples := gitHubSamples(t, string(body.body))
	match := map[string]string{"installation": countsInstallation, "resource": "core", "source": "response"}
	const prefix = "github_api_rate_limit_"
	for _, want := range []struct {
		reset                  int64
		used, remaining, ratio float64
	}{
		{github.reset, 250, 4750, 0.05},
		{github.reset + 60, 5000, 0, 1},
	} {
		var windows []gitHubSample
		for _, sample := range samples {
			if sample.name == prefix+"reset_timestamp_seconds" && sample.value == float64(want.reset) &&
				sample.labels["installation"] == countsInstallation && sample.labels["source"] == "response" {
				windows = append(windows, sample)
			}
		}
		if len(windows) != 1 || windows[0].labels["window_slot"] == "" {
			t.Fatalf("reset %d: want one quota window, got %v", want.reset, windows)
		}
		match["window_slot"] = windows[0].labels["window_slot"]
		for name, value := range map[string]float64{"used": want.used, "remaining": want.remaining, "limit": 5000, "utilization_ratio": want.ratio} {
			var count int
			var got float64
			for _, sample := range samples {
				if sample.name == prefix+name && maps.Equal(sample.labels, match) {
					count++
					got = sample.value
				}
			}
			if count != 1 || got != value {
				t.Errorf("reset %d: %s = %v on %d samples, want %v on one sample", want.reset, name, got, count, value)
			}
		}
	}
	delete(match, "window_slot")
	match["class"] = "primary"
	if at := counted(samples, prefix+"last_refusal_timestamp_seconds", match); at < float64(time.Now().Add(-time.Minute).Unix()) {
		t.Errorf("the just-refused primary quota event did not reach the metrics scrape (timestamp %v)", at)
	}
}

// The covered repositories the service reads: a merged head's repository, which the head stores
// in mixed case, and a project's default repository, which is stored in lower case.
const (
	coveredHeadRepo    = "Acme/Widgets"
	coveredDefaultRepo = "acme/deploy-tools"
)

// coveredReaderAccount is the Kubernetes service account whose pods read the covered
// repositories, in the form the broker names an account entry's service.
const coveredReaderAccount = "system:serviceaccount:envoy:envoy-intake"

// holdsAccountEntry makes the broker answer token as the broker token of a pod under an account
// entry that names no person and no project (cipher/identity/kubernetes's AccountEntry), bound to
// caller's key: live, naming a session and account as its service, no person, no OAuth scope, and
// the project scope named with no project, the credential Envoy intake presents. e2eRig.holds
// answers a machine's token nobody signed in on instead, under the project scope person, which
// the covered repositories refuse.
func (r *e2eRig) holdsAccountEntry(account, token string, caller *ciphertokentest.Caller) {
	r.broker.Says(token, ciphertoken.Introspection{
		Active: true, Session: "ses_covered_reader", Service: account, ProjectScope: ciphertoken.ProjectScopeNamed,
		ExpiresAt: time.Now().Add(time.Hour).Unix(), ClientID: ciphertoken.ExchangeClientID, Thumbprint: caller.JKT(),
	})
}

// TestGitHubCountsServerListsTheCoveredRepositoriesToAService reads GET
// /api/v2/covered-repositories on the real process with an account entry's broker token.
func TestGitHubCountsServerListsTheCoveredRepositoriesToAService(t *testing.T) {
	rig := newE2ERig(t)
	server := rig.start(t, rig.dispatchBin, rig.settings(rig.atCanonical))

	t.Run("a merged pull request head and a project's default repository stored in the process's database", func(t *testing.T) {
		// A project names its default assignee (projects.default_assignee is not null).
		server.exec(t, "the project COV and its default repository", `
			insert into projects (key, name, default_assignee, default_repo) values ('COV', 'Covered repositories', $1, $2)
		`, e2ePerson, coveredDefaultRepo)
		server.exec(t, "the merged head of "+coveredHeadRepo+"#7", `
			insert into pull_request_heads (repo, number, head_sha, state) values ($1, 7, $2, 'merged')
		`, coveredHeadRepo, fmt.Sprintf("%040d", 7))
	})

	t.Run("an account entry's broker token that names a service and no person reads GET /api/v2/covered-repositories", func(t *testing.T) {
		const token = "github-counts-e2e-covered-reader"
		reader := ciphertokentest.NewCaller(t)
		rig.holdsAccountEntry(coveredReaderAccount, token, reader)
		target := e2eCanonical + "/api/v2/covered-repositories"
		answer := server.send(t, server.caller, http.MethodGet, target, signedProof(t, reader, http.MethodGet, target, token), "")
		var page struct {
			Items []struct {
				Repo string `json:"repo"`
			} `json:"items"`
			Total int `json:"total"`
		}
		if answer.status != http.StatusOK || json.Unmarshal(answer.body, &page) != nil {
			t.Fatalf("GET /api/v2/covered-repositories with the service's broker token answered %s, want 200 and a page", answer)
		}
		var repos []string
		for _, item := range page.Items {
			repos = append(repos, item.Repo)
		}
		want := []string{coveredDefaultRepo, strings.ToLower(coveredHeadRepo)}
		t.Logf("GET /api/v2/covered-repositories with the service's broker token: %d, repositories %q, total %d", answer.status, repos, page.Total)
		if !slices.Equal(repos, want) || page.Total != len(want) {
			t.Errorf("GET /api/v2/covered-repositories answered %q (total %d), want %q: the project's default repository and the merged head's, sorted and in lower case", repos, page.Total, want)
		}
	})
}

// e2eServiceCallerRequired is the answer of the covered repositories to a caller that proves no
// service.
const e2eServiceCallerRequired = "403 SERVICE_CALLER_REQUIRED"

// TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson reads the covered repositories on
// the real process with a signed-in person's personal token.
func TestGitHubCountsServerRefusesTheCoveredRepositoriesToAPerson(t *testing.T) {
	rig := newE2ERig(t)
	server := rig.start(t, rig.dispatchBin, rig.settings(rig.atCanonical))
	server.exec(t, "the merged head of "+coveredHeadRepo+"#7", `
		insert into pull_request_heads (repo, number, head_sha, state) values ($1, 7, $2, 'merged')
	`, coveredHeadRepo, fmt.Sprintf("%040d", 7))
	// personal is the personal token the person minted with their session cookie.
	var personal string

	t.Run("a person signs in at a.example.test and mints a personal token", func(t *testing.T) {
		signIn := server.signIn(t, "a.example.test")
		if signIn.cookie == nil {
			t.Fatalf("the sign-in at a.example.test set no session cookie: start %s, authorization %s, callback %s", signIn.started, signIn.authorized, signIn.called)
		}
		minted := server.cookieWrite(t, "a.example.test", e2eCanonical, nil, signIn.cookie)
		var token struct {
			Token string `json:"token"`
		}
		if minted.status != http.StatusCreated || json.Unmarshal(minted.body, &token) != nil || !strings.HasPrefix(token.Token, "dsp_") {
			t.Fatalf("POST /api/v1/me/agent-tokens with the session cookie answered %s, want 201 and a personal token", e2eSummary(minted))
		}
		personal = token.Token
	})

	t.Run("dispatch api --path /api/v1/covered-repositories with the personal token is 403 SERVICE_CALLER_REQUIRED", func(t *testing.T) {
		if personal == "" {
			t.Fatal("no personal token was minted")
		}
		// The command prints the refusal's code and words, not its status, which the process's own
		// request line names.
		since := len(server.process.Output.String())
		run := server.dispatchCommand(t, personal, "api", "--path", "/api/v1/covered-repositories")
		t.Logf("dispatch api --path /api/v1/covered-repositories with the personal token: exit %d:\n%s", run.code, run.said)
		line := server.waitForLine(t, since, accesslog.Message, "the command's GET /api/v1/covered-repositories", func(line map[string]string) bool {
			return line["path"] == "/api/v1/covered-repositories"
		})
		t.Logf("its request line: route %s, status %s, caller_kind %s", line["route"], line["status"], line["caller_kind"])
		if run.code != 1 || !strings.HasPrefix(run.said, "SERVICE_CALLER_REQUIRED: ") || strings.Contains(run.said, strings.ToLower(coveredHeadRepo)) || line["status"] != "403" {
			t.Errorf("dispatch api --path /api/v1/covered-repositories exited %d and its request was answered %s, want exit 1 and the refusal 403 SERVICE_CALLER_REQUIRED naming no repository:\n%s",
				run.code, line["status"], run.said)
		}
	})

	t.Run("GET /api/v2/covered-repositories with the personal token is 403 SERVICE_CALLER_REQUIRED", func(t *testing.T) {
		if personal == "" {
			t.Fatal("no personal token was minted")
		}
		answer := server.send(t, server.caller, http.MethodGet, e2eCanonical+"/api/v2/covered-repositories", http.Header{"Authorization": {"Bearer " + personal}}, "")
		t.Logf("GET /api/v2/covered-repositories with the personal token: %s", e2eSummary(answer))
		if e2eSummary(answer) != e2eServiceCallerRequired || strings.Contains(string(answer.body), strings.ToLower(coveredHeadRepo)) {
			t.Errorf("GET /api/v2/covered-repositories with the personal token answered %s, want %s naming no repository", answer, e2eServiceCallerRequired)
		}
	})
}
