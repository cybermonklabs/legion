package workspace

import (
	"context"
	"errors"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func TestGitHubFailureClassification(t *testing.T) {
	t.Parallel()
	const access = "fatal: unable to access 'https://github.com/acme/widgets/': "
	for _, tc := range []struct {
		name, stderr   string
		retry, outside bool
	}{
		{"http2 reset", "error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8)\nfatal: early EOF", true, true},
		{"cut short", "error: RPC failed; curl 18 transfer closed with outstanding read data remaining\nfatal: unexpected disconnect", true, true},
		{"dns failure", access + "Could not resolve host: github.com", true, true},
		{"connect failure", access + "Failed to connect to github.com port 443", true, true},
		{"connection reset", access + "Recv failure: Connection reset by peer", true, true},
		{"empty reply", access + "Empty reply from server", true, true},
		{"timeout", access + "Operation timed out after 300000 milliseconds", true, true},
		{"gnutls read", "error: RPC failed; curl 56 GnuTLS recv error (-9): Error decoding the received TLS packet.\nfatal: early EOF", true, true},
		{"gnutls handshake", access + "gnutls_handshake() failed: The TLS connection was non-properly terminated.", true, true},
		{"openssl handshake", access + "OpenSSL SSL_connect: SSL_ERROR_SYSCALL in connection to github.com:443", true, true},
		{"early eof", "fetch-pack: unexpected disconnect while reading sideband packet\nfatal: early EOF", true, true},
		{"pack 408", "error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408\nfatal: expected 'packfile'", true, true},
		{"pack 502", "error: RPC failed; HTTP 502 curl 22 The requested URL returned error: 502\nfatal: expected flush after ref listing", true, true},
		{"first 408", access + "The requested URL returned error: 408", true, true},
		{"first 429", access + "The requested URL returned error: 429", true, true},
		{"first 500", access + "The requested URL returned error: 500", true, true},
		{"first 503", access + "The requested URL returned error: 503", true, true},
		{"first 403", access + "The requested URL returned error: 403", false, true},
		{"pack 403", "error: RPC failed; HTTP 403 curl 22 The requested URL returned error: 403\nfatal: expected flush after ref listing", false, true},
		{"authentication refused", "fatal: Authentication failed for 'https://github.com/acme/widgets/'", false, true},
		{"repository not found", "remote: Repository not found.\nfatal: repository 'https://github.com/acme/widgets/' not found\n", false, true},
		{"no credential reached git", "fatal: could not read Username for 'https://github.com': terminal prompts disabled", false, false},
		{"gnutls certificate", access + "server certificate verification failed.", false, false},
		{"openssl certificate", access + "SSL certificate problem: unable to get local issuer certificate", false, false},
		{"pack certificate", "error: RPC failed; curl 60 SSL certificate problem\nfatal: expected flush after ref listing", false, false},
		{"pack write failure", "error: RPC failed; curl 23 Failure writing output to destination\nfatal: early EOF", false, false},
		{"disk write failure", "error: RPC failed; curl 23 Failed writing received data to disk/application", false, false},
		{"unknown cause trumps eof", "error: RPC failed; curl 999 unknown\nfatal: early EOF", false, false},
		{"disk full", "fatal: write error: No space left on device\nfatal: fetch-pack: invalid index-pack output", false, false},
		{"bad object", "fatal: bad object refs/jj/keep/1111111111111111111111111111111111111111", false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := Result{ExitCode: 128, Stderr: tc.stderr}
			if transientCloneFailure(r) != tc.retry || outsideVolumeFailure(r) != tc.outside {
				t.Errorf("retry=%t outside volume=%t, want %t and %t", transientCloneFailure(r), outsideVolumeFailure(r), tc.retry, tc.outside)
			}
		})
	}
	for _, r := range []Result{
		{ExitCode: 1, Stderr: "error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly"},
		{ExitCode: -1, Stderr: "error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly"},
		{ExitCode: -1, TimedOut: true},
	} {
		if transientCloneFailure(r) || outsideVolumeFailure(r) != r.TimedOut {
			t.Errorf("unexpected retry or classification for %#v", r)
		}
	}
}

func gitHubRunner(t *testing.T, github *fixturegit.GitHubStandIn) Runner {
	t.Helper()
	return NewPodRunner(procgroup.NoReaper, merge(merge(os.Environ(), testIdentity), github.Env), testTimeout, testTools(t))
}

func transferIssueRefs(t *testing.T, ctx context.Context, run Runner, token func() (string, error), clock Clock, log func(string)) (string, error) {
	t.Helper()
	clone := filepath.Join(t.TempDir(), "widgets")
	runSetup(t, filepath.Dir(clone), "git", "init", "--quiet", clone)
	source := ForIssuePod(token, t.TempDir(), clock, 0, log)
	opened, err := source.open(ghrepo.MustParse("acme/widgets"), "legion/WIDGETS-42", "main")
	if err != nil {
		return "", err
	}
	defer func() { _ = opened.remove() }()
	// This helper exercises the ref transfer without conflating its retries with those of a checkout.
	_, _, _, err = fetchIssuePod(ctx, run, clone, opened, false)
	return filepath.Join(clone, ".git"), err
}

func TestFreshIssueProvisionFetchesOnlyTheCheckoutBlobs(t *testing.T) {
	t.Parallel()
	for _, routed := range []bool{true, false} {
		name := "empty include"
		if routed {
			name = "injected route"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			repo := localBareRemote(t)
			pushTreeFiles(t, repo, "main", map[string]string{"alpha.txt": "old contents\n"})
			oldBlob := strings.TrimSpace(runSetup(t, repo, "git", "rev-parse", "main:alpha.txt"))
			tree := map[string]string{"alpha.txt": "new contents\n", "nested/beta.txt": "another blob\n"}
			pushTreeFiles(t, repo, "main", tree)
			upstream := fixturegit.NewGitHubStandIn(t, repo, false, testInstallationToken)
			route := fixturegit.NewHTTPOrigin(t, repo, "acme/widgets", testInstallationToken)
			dir := t.TempDir()
			routes, packet, ca := filepath.Join(dir, "routes"), filepath.Join(dir, "packets"), filepath.Join(dir, "ca.pem")
			upstreamCA, err := os.ReadFile(strings.TrimPrefix(upstream.Env[0], "GIT_SSL_CAINFO="))
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(ca, slices.Concat(upstreamCA, route.CA), 0o600); err != nil {
				t.Fatal(err)
			}
			if routed {
				routes = writeGitRoute(t, route)
			} else if err := os.WriteFile(routes, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			env := merge(merge(os.Environ(), testIdentity), upstream.Env)
			env = merge(env, []string{"no_proxy=127.0.0.1", "GIT_SSL_CAINFO=" + ca, "GIT_TRACE_PACKET=" + packet,
				"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + routes})
			run := NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t))
			req := provisionRequest(t)
			req.Log = func(line string) { t.Log(line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), newTestClock(), 0, req.Log)
			working, err := Provision(t.Context(), run, req)
			if err != nil {
				t.Fatal(err)
			}
			requireWholeTree(t, working, tree)
			if got := runSetup(t, working.Clone, "git", "remote", "get-url", "origin"); strings.TrimSpace(got) != "https://github.com/acme/widgets" {
				t.Errorf("origin = %q", got)
			}
			if got := len(upstream.Presented()); (got == 0) != routed {
				t.Errorf("upstream received %d authenticated requests, routed=%t", got, routed)
			}
			if got := route.Presented(); (len(got) != 0) != routed || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
				t.Errorf("route received %d authenticated requests, routed=%t", len(got), routed)
			}
			offline := fixturegit.Runner{TB: t, Env: setupEnvironment()}.With("GIT_NO_LAZY_FETCH=1")
			if _, err := offline.Try(working.Clone, "git", "cat-file", "-e", oldBlob); err == nil {
				t.Errorf("the fresh issue clone fetched historical blob %s", oldBlob)
			}
			out, err := os.ReadFile(packet)
			if err != nil {
				t.Fatal(err)
			}
			if n := strings.Count(string(out), "fetch> command=fetch"); n != 2 {
				t.Errorf("sent %d fetches, want one filtered history fetch and one batched checkout fetch", n)
			}
		})
	}
}

func TestRetainedPartialCloneProvisionsANewCheckout(t *testing.T) {
	t.Parallel()
	repo := localBareRemote(t)
	github := fixturegit.NewGitHubStandIn(t, repo, false, testInstallationToken)
	run := gitHubRunner(t, github)
	req := provisionRequest(t)
	req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), newTestClock(), 0, req.Log)
	if _, err := Provision(t.Context(), run, req); err != nil {
		t.Fatal(err)
	}
	tree := map[string]string{"alpha.txt": "new main\n", "beta.txt": "another new blob\n"}
	pushTreeFiles(t, repo, "main", tree)
	req.Issue = "WIDGETS-43"
	ws, err := Provision(t.Context(), run, req)
	if err != nil {
		t.Fatal(err)
	}
	requireWholeTree(t, ws, tree)
}

func TestJujutsuImportsAndRebasesInAnIssuePartialClone(t *testing.T) {
	t.Parallel()
	remote := localBareRemote(t)
	pushTreeFiles(t, remote, "main", map[string]string{"base.txt": "historical contents\n"})
	historyBlob := strings.TrimSpace(runSetup(t, remote, "git", "rev-parse", "main:base.txt"))
	pushTreeFiles(t, remote, "main", map[string]string{"base.txt": "initial contents\n"})
	github := fixturegit.NewGitHubStandIn(t, remote, false, testInstallationToken)
	req := provisionRequest(t)
	req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), newTestClock(), 0, req.Log)
	ws, err := Provision(t.Context(), gitHubRunner(t, github), req)
	if err != nil {
		t.Fatal(err)
	}
	packet := filepath.Join(t.TempDir(), "packets")
	role := fixturegit.Runner{TB: t, Env: setupEnvironment()}.With(
		"GIT_TRACE_PACKET="+packet, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url.file://"+remote+".insteadOf",
		"GIT_CONFIG_VALUE_0=https://github.com/acme/widgets")
	offline := role.With("GIT_NO_LAZY_FETCH=1")
	role.Run(ws.Dir, "jj", "new", "main@origin")
	if err := os.WriteFile(filepath.Join(ws.Dir, "local.txt"), []byte("local work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	update := map[string]string{"base.txt": "new default tip\n", "another.txt": "new file\n"}
	pushTreeFiles(t, remote, "main", update)
	tip := strings.TrimSpace(runSetup(t, remote, "git", "rev-parse", "main"))
	tipBlob := strings.TrimSpace(runSetup(t, remote, "git", "rev-parse", "main:base.txt"))
	role.Run(ws.Dir, "git", "fetch", "origin")
	if _, err := offline.Try(ws.Dir, "git", "cat-file", "-e", tipBlob); err == nil {
		t.Fatal("fixture fetch unexpectedly sent the default tip's blob")
	}
	before, err := os.ReadFile(packet)
	if err != nil {
		t.Fatal(err)
	}
	role.Run(ws.Dir, "jj", "git", "import")
	role.Run(ws.Dir, "jj", "rebase", "-r", "@", "-d", "main@origin")
	if got := role.Run(ws.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"); got != tip {
		t.Errorf("the rebased change's parent is %s, want %s", got, tip)
	}
	update["local.txt"] = "local work\n"
	for name, want := range update {
		body, err := os.ReadFile(filepath.Join(ws.Dir, name))
		if err != nil || string(body) != want {
			t.Errorf("%s after rebase = %q, %v; want %q", name, body, err, want)
		}
	}
	if diff := role.Run(ws.Dir, "jj", "diff", "--summary"); diff != "A local.txt" {
		t.Errorf("rebased change = %q, want only the local edit", diff)
	}
	if _, err := offline.Try(ws.Dir, "git", "cat-file", "-e", historyBlob); err == nil {
		t.Error("rebasing materialized an unrelated historical blob")
	}
	after, err := os.ReadFile(packet)
	if err != nil {
		t.Fatal(err)
	}
	if n := strings.Count(string(after[len(before):]), "fetch> command=fetch"); n != 1 {
		t.Errorf("Jujutsu import and rebase fetched %d packs after the ref fetch, want one for both missing blobs", n)
	}
}

func writeGitRoute(t *testing.T, route *fixturegit.HTTPOrigin) string {
	t.Helper()
	dir := t.TempDir()
	routes, ca, helper := filepath.Join(dir, "routes"), filepath.Join(dir, "ca.pem"), filepath.Join(dir, "credential")
	if err := os.WriteFile(ca, route.CA, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := execfile.Write(helper, []byte(`#!/bin/sh
[ "$1" = get ] || exit 0
path=
while IFS= read -r line && [ -n "$line" ]; do
	case "$line" in path=*) path=${line#path=} ;; esac
done
printf 'protocol=https\nhost=github.com\npath=%s\n\n' "$path" | GIT_TERMINAL_PROMPT=0 git credential fill
`), 0o700); err != nil {
		t.Fatal(err)
	}
	config := "[url \"" + route.Base + "/\"]\n\tinsteadOf = https://github.com/\n" +
		"[http \"" + route.Base + "/\"]\n\tsslCAInfo = " + ca + "\n" +
		"[credential \"" + route.Base + "\"]\n\tuseHttpPath = true\n\thelper = " + helper + "\n"
	if err := os.WriteFile(routes, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return routes
}

func TestFetchRetriesWhatARealGitPrintsForATransientFailure(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		http2    bool
		failures []fixturegit.PackFailure
		logged   []string
	}{
		{"408 then cut short", false, []fixturegit.PackFailure{http.StatusRequestTimeout, fixturegit.CutShort}, []string{"HTTP 408", "curl 18 transfer closed with outstanding read data remaining"}},
		{"HTTP/2 reset", true, []fixturegit.PackFailure{fixturegit.ResetStream}, []string{"curl 92 HTTP/2 stream"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), tc.http2, testInstallationToken, tc.failures...)
			clock := newTestClock()
			var logs []string
			gitDir, err := transferIssueRefs(t, t.Context(), gitHubRunner(t, github), staticToken(testInstallationToken), clock, func(line string) { logs = append(logs, line) })
			if err != nil {
				t.Fatal(err)
			}
			if len(logs) != len(tc.logged) || !slices.Equal(clock.waits, fetchBackoff[:len(tc.logged)]) {
				t.Fatalf("retry logs %q, waits %v", logs, clock.waits)
			}
			for i, want := range tc.logged {
				if !strings.Contains(logs[i], want) {
					t.Errorf("retry log %q does not name %q", logs[i], want)
				}
			}
			if n := github.AttemptCount(); n != len(tc.failures)+2 {
				t.Errorf("Git made %d attempts, want one advertisement, %d failures and a success", n, len(tc.failures))
			}
			github.TokensPresented(t, testInstallationToken)
			if got, want := runSetup(t, gitDir, "git", "rev-parse", "refs/heads/main"), runSetup(t, github.Remote, "git", "rev-parse", "main"); got != want {
				t.Errorf("the clone's main is %q, not the remote's %q", got, want)
			}
		})
	}
}

func TestFetchFailsWhatARealGitPrintsForAPermanentFailureAtOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, token, message string
		failures             []fixturegit.PackFailure
		attempts             int
	}{
		{"a 403", testInstallationToken, "HTTP 403", []fixturegit.PackFailure{http.StatusForbidden, http.StatusForbidden}, 2},
		{"a refused token", "ghs_another", "Authentication failed", nil, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, tc.token, tc.failures...)
			clock := newTestClock()
			_, err := transferIssueRefs(t, t.Context(), gitHubRunner(t, github), staticToken(testInstallationToken), clock, func(line string) { t.Errorf("unexpected retry: %s", line) })
			if !errors.Is(err, ErrOutsideVolume) || !strings.Contains(err.Error(), tc.message) {
				t.Fatalf("fetch = %v, want %q outside the volume", err, tc.message)
			}
			if n := github.AttemptCount(); n != tc.attempts || len(clock.waits) != 0 {
				t.Errorf("%d attempts and waits %v; want %d attempts and no retry", n, clock.waits, tc.attempts)
			}
			github.TokensPresented(t, testInstallationToken)
		})
	}
}

type advancingFetch struct {
	Runner
	clock    *testClock
	took     time.Duration
	timeouts []time.Duration
}

func (r *advancingFetch) Run(ctx context.Context, command Command) (Result, error) {
	if command.Argv[0] != "git" || !slices.Contains(command.Argv, "fetch") {
		return r.Runner.Run(ctx, command)
	}
	r.timeouts = append(r.timeouts, command.Timeout)
	r.clock.advance(min(command.Timeout, r.took))
	if command.Timeout <= r.took {
		return Result{ExitCode: -1, TimedOut: true}, nil
	}
	return Result{ExitCode: 128, Stderr: "error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408"}, nil
}

func TestFetchSharesOneBoundAcrossRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name            string
		took, overshoot time.Duration
		cancel          bool
		want            string
		timeouts        []time.Duration
	}{
		{"limit", 0, 0, false, "retries a fetch at most 4 times", []time.Duration{FetchTimeout, FetchTimeout - 5*time.Second, FetchTimeout - 20*time.Second, FetchTimeout - 50*time.Second, FetchTimeout - 110*time.Second}},
		{"timeout", 10 * time.Minute, 0, false, "command timed out", []time.Duration{FetchTimeout, 20*time.Minute - 5*time.Second, 10*time.Minute - 20*time.Second}},
		{"retry would overshoot", FetchTimeout - 3*time.Second, 0, false, "a retry in 5s would start past", []time.Duration{FetchTimeout}},
		{"late timer", FetchTimeout - 5*time.Second - time.Millisecond, 2 * time.Millisecond, false, "its retry after the 5s wait would start past", []time.Duration{FetchTimeout}},
		{"cancel during wait", 0, 0, true, "context canceled", []time.Duration{FetchTimeout}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			clock := newTestClock()
			clock.overshoot = tc.overshoot
			run := &advancingFetch{Runner: newLocalRunner(t), clock: clock, took: tc.took}
			ctx, cancel := context.WithCancel(t.Context())
			defer cancel()
			_, err := transferIssueRefs(t, ctx, run, staticToken(testInstallationToken), clock, func(string) {
				if tc.cancel {
					cancel()
				}
			})
			if !errors.Is(err, ErrOutsideVolume) || !strings.Contains(err.Error(), tc.want) || tc.cancel && !errors.Is(err, context.Canceled) {
				t.Errorf("fetch = %v, want %q outside the volume", err, tc.want)
			}
			if !slices.Equal(run.timeouts, tc.timeouts) {
				t.Errorf("attempt deadlines = %v, want %v", run.timeouts, tc.timeouts)
			}
		})
	}
}

type duringFetchWait struct {
	*testClock
	change func() error
}

func (c duringFetchWait) Sleep(ctx context.Context, d time.Duration) error {
	if len(c.waits) == 0 {
		if err := c.change(); err != nil {
			return err
		}
	}
	return c.testClock.Sleep(ctx, d)
}

func TestFetchReadsTheProvisioningTokenAgainBeforeRetry(t *testing.T) {
	t.Parallel()
	for _, remove := range []bool{false, true} {
		name := "rewritten"
		if remove {
			name = "removed"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			file := filepath.Join(t.TempDir(), "token")
			if err := os.WriteFile(file, []byte("ghs_stale"), 0o600); err != nil {
				t.Fatal(err)
			}
			github := fixturegit.NewGitHubStandIn(t, localBareRemote(t), false, "ghs_stale", http.StatusRequestTimeout)
			github.Accept("ghs_fresh")
			clock := duringFetchWait{testClock: newTestClock(), change: func() error {
				if remove {
					return os.Remove(file)
				}
				return os.WriteFile(file, []byte("ghs_fresh"), 0o600)
			}}
			_, err := transferIssueRefs(t, t.Context(), gitHubRunner(t, github), func() (string, error) {
				value, err := os.ReadFile(file)
				return string(value), err
			}, clock, func(string) {})
			if remove {
				if !errors.Is(err, ErrOutsideVolume) || !strings.Contains(err.Error(), "fetch attempt 2: read the provisioning token") {
					t.Fatalf("fetch = %v", err)
				}
				if got := github.AttemptCount(); got != 2 {
					t.Errorf("fetch made %d attempts, want advertisement and one failed fetch", got)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			presented := github.Presented()
			fresh := slices.Index(presented, "ghs_fresh")
			if github.AttemptCount() != 3 || fresh <= 0 || slices.Contains(presented[fresh:], "ghs_stale") {
				t.Fatalf("Git presented %q, want the rewritten token alone on retry", presented)
			}
		})
	}
}

func TestFetchScrubsTheTokenFromATransferASignalEnded(t *testing.T) {
	t.Parallel()
	git, err := exec.LookPath("git")
	if err != nil {
		t.Fatal(err)
	}
	fake := filepath.Join(t.TempDir(), "git")
	script := "#!/bin/sh\nif [ -n \"${" + provisioningTokenFileEnv + ":-}\" ]; then\n" +
		"  echo \"fatal: unable to access 'https://x-access-token:$(cat \"$" + provisioningTokenFileEnv + "\")@github.com/acme/widgets/': The requested URL returned error: 502\" >&2\n" +
		"  kill -KILL $$\nfi\nexec '" + git + "' \"$@\"\n"
	if err := execfile.Write(fake, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	run := NewRunner(procgroup.NoReaper, time.Minute, map[string]string{"git": fake})
	_, err = transferIssueRefs(t, t.Context(), run, staticToken(testInstallationToken), newTestClock(), func(string) {})
	if err == nil || strings.Contains(err.Error(), testInstallationToken) ||
		!strings.Contains(err.Error(), ": signal: killed\nfatal: unable to access 'https://x-access-token:***@github.com/acme/widgets/'") {
		t.Errorf("fetch = %v, want the signal and its original Git message, with the token scrubbed", err)
	}
}
