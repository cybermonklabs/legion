package workspace

import (
	"context"
	"encoding/json"
	"errors"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testport"
)

// refusedFrontRoute writes a route as a routed pod includes it (lattice
// gitcache/client/routes.on.gitconfig): every https://github.com/ URL goes to the git cache's
// front, which curl reaches by its own name, here at a loopback port that refuses each connection.
func refusedFrontRoute(t *testing.T) string {
	t.Helper()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	route := filepath.Join(t.TempDir(), "routes.gitconfig")
	config := "[url \"https://" + gitCacheFrontHost + ":" + port + "/\"]\n\tinsteadOf = https://github.com/\n" +
		"[http]\n\tcurloptResolve = " + gitCacheFrontHost + ":" + port + ":127.0.0.1\n"
	if err := os.WriteFile(route, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return route
}

// withPodRoute is env with a routed pod's git pairs: the pod's own (GitHubCredentialPairs), then
// route, the include the pod's container names (PodGitIncludesEnv), as admission adds it, then
// github, an include of the test's own that stands in for github.com. Both send https://github.com/
// elsewhere, and git takes the first of two rewrites of one prefix, so route wins while it is there.
func withPodRoute(t *testing.T, env []string, route, github string) []string {
	t.Helper()
	pairs := append(GitHubCredentialPairs(), [2]string{"include.path", route}, [2]string{"include.path", github})
	return append(appendGitConfig(slices.DeleteFunc(slices.Clone(env), isGitConfigPair), 0, pairs), podIncludes(t, route))
}

// podIncludes is the marker that names route as the include of the pod's container.
func podIncludes(t *testing.T, route string) string {
	t.Helper()
	marker, err := json.Marshal([]string{route})
	if err != nil {
		t.Fatal(err)
	}
	return PodGitIncludesEnv + "=" + string(marker)
}

// fakeLegionCredential is a directory holding a `legion` whose git-credential answers the role's
// token, so the pod's github.com helper (GitHubCredentialHelper) gives FIXTURE_GIT_TOKEN.
func fakeLegionCredential(t *testing.T) string {
	t.Helper()
	bin := t.TempDir()
	if err := execfile.Write(filepath.Join(bin, "legion"), []byte(`#!/bin/sh
[ "$1 $2" = 'git-credential get' ] || exit 0
cat >/dev/null
printf 'username=x-access-token\npassword=%s\n' "$FIXTURE_GIT_TOKEN"
`), 0o700); err != nil {
		t.Fatal(err)
	}
	return bin
}

func routedTransport(t *testing.T) []string {
	return []string{"PATH=" + fakeLegionCredential(t) + string(os.PathListSeparator) + os.Getenv("PATH"),
		"FIXTURE_GIT_TOKEN=" + testInstallationToken,
		"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1," + gitCacheFrontHost}
}

// pastFront is the line a pod runner logs for each of transfers it runs again past the front.
func pastFront(transfers ...string) []string {
	lines := make([]string, 0, len(transfers))
	for _, transfer := range transfers {
		lines = append(lines, pastGitCacheLine(transfer))
	}
	return lines
}

func TestOnlyLeavingThePairOutTakesTheRouteAway(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.gitconfig")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	route := refusedFrontRoute(t)
	env := withPodRoute(t, fixtureenv.Isolated(dir), route, empty)
	held := slices.Clone(env)
	rewrites := func(env []string, args ...string) string {
		t.Helper()
		out, err := RunCommand(t.Context(), procgroup.NoReaper, time.Minute, time.Now(), env, dir, nil,
			slices.Concat([]string{git}, args, []string{"config", "--get-regexp", `^url\.`}))
		if err != nil && exitOf(err).ExitCode != 1 {
			t.Fatalf("read git's rewrites: %v", err)
		}
		return out
	}
	routed := "url.https://" + gitCacheFrontHost
	if got := rewrites(env); !strings.Contains(got, routed) {
		t.Fatalf("control: git reads the rewrites %q with the pod's pairs, want the route to %s", got, gitCacheFrontHost)
	}
	if got := rewrites(env, "-c", "include.path=/dev/null"); !strings.Contains(got, routed) {
		t.Fatalf("git -c include.path=/dev/null reads the rewrites %q, want the route still there: the setting adds an include and removes none", got)
	}
	direct, leftOut, err := WithoutPodGitIncludes(env)
	if err != nil || !leftOut {
		t.Fatalf("WithoutPodGitIncludes = left out %t, %v; want the route left out", leftOut, err)
	}
	if got := rewrites(direct); got != "" {
		t.Fatalf("git reads the rewrites %q without the pod's includes, want none", got)
	}
	if !slices.Equal(env, held) {
		t.Fatal("WithoutPodGitIncludes changed the environment it was given")
	}
	for name, env := range map[string][]string{
		"the environment it gave":       direct,
		"no marker":                     slices.DeleteFunc(slices.Clone(env), func(entry string) bool { return strings.HasPrefix(entry, PodGitIncludesEnv+"=") }),
		"a marker and no include of it": append(fixtureenv.Isolated(dir), podIncludes(t, route)),
	} {
		if _, leftOut, err := WithoutPodGitIncludes(env); err != nil || leftOut {
			t.Errorf("WithoutPodGitIncludes of %s = left out %t, %v; want nothing left out", name, leftOut, err)
		}
	}
}

func TestOnlyAGitTransferThatCouldNotReachTheCacheFrontRunsAgain(t *testing.T) {
	t.Parallel()
	fetch := []string{"git", "fetch", "origin"}
	front := "fatal: unable to access 'https://" + gitCacheFrontHost + "/acme/widgets/': "
	refused := Result{ExitCode: gitFatalExit, Stderr: front + "Failed to connect to " + gitCacheFrontHost + " port 443 after 3 ms: Couldn't connect to server\n"}
	failed := func(stderr string) Result { return Result{ExitCode: gitFatalExit, Stderr: stderr} }
	for _, tc := range []struct {
		name     string
		argv     []string
		result   Result
		transfer string
	}{
		{"a refused connection", fetch, refused, "git fetch"},
		{"a connect that timed out", fetch, failed(front + "Failed to connect to " + gitCacheFrontHost + " port 443 after 127010 ms: Connection timed out\n"), "git fetch"},
		{"a name that does not resolve", fetch, failed(front + "Could not resolve host: " + gitCacheFrontHost + "\n"), "git fetch"},
		{"git's report in another language", fetch, failed("fatal: impossible d'accéder à 'https://" + gitCacheFrontHost + "/acme/widgets/' : Failed to connect to " +
			gitCacheFrontHost + " port 443 after 3 ms: Couldn't connect to server\n"), "git fetch"},
		{"jj's report of git's refused connection", []string{"/opt/jj/bin/jj", `--config=git.executable-path="/usr/bin/git"`, "-R", "/ws", "git", "fetch", "--remote", "origin"},
			Result{ExitCode: 1, Stderr: "Error: Git process failed: External git program failed:\n" + refused.Stderr}, "jj git fetch"},
		{"a clone after git's options", []string{"/usr/bin/git", "-c", "x.y=z", "--git-dir=/r", "-C", "/d", "clone", "https://github.com/acme/widgets"}, refused, "git clone"},
		{"an ls-remote", []string{"git", "ls-remote", "origin", "HEAD"}, refused, "git ls-remote"},
		{"jj git clone", []string{"jj", "--color", "never", "git", "clone", "https://github.com/acme/widgets", "/d"}, refused, "jj git clone"},
		{"a push", []string{"git", "push", "origin", "HEAD"}, refused, ""},
		{"jj git push", []string{"jj", "git", "push"}, refused, ""},
		{"a command that reads no remote", []string{"git", "cat-file", "-e", "HEAD"}, refused, ""},
		{"an alias named for a fetch", []string{"git", "-c", "alias.x=fetch", "status"}, refused, ""},
		{"a directory named fetch", []string{"git", "-C", "fetch", "status"}, refused, ""},
		{"jj log", []string{"jj", "log"}, refused, ""},
		{"jj with a repository named git", []string{"jj", "-R", "git", "fetch"}, refused, ""},
		{"gh", []string{"gh", "api", "repos/acme/widgets"}, refused, ""},
		{"no command", nil, refused, ""},
		{"a refused connection to GitHub", fetch, failed("fatal: unable to access 'https://github.com/acme/widgets/': Failed to connect to github.com port 443 after 3 ms: Couldn't connect to server\n"), ""},
		{"a proxy that refuses", fetch, failed(front + "Failed to connect to 127.0.0.1 port 1 after 0 ms: Couldn't connect to server\n"), ""},
		{"a host whose name starts with the front's", fetch, failed(front + "Could not resolve host: " + gitCacheFrontHost + ".example\n"), ""},
		{"the front's 503", fetch, failed(front + "The requested URL returned error: 503\n"), ""},
		{"a stream the front cut", fetch, failed("fatal: early EOF\nfatal: fetch-pack: invalid index-pack output\n"), ""},
		{"a line the remote sent", fetch, Result{ExitCode: 1, Stderr: "remote: fatal: unable to access 'https://x/': Failed to connect to " +
			gitCacheFrontHost + " port 443 after 1 ms: Couldn't connect to server\nerror: some refs were not updated\n"}, ""},
		{"a line the remote sent after progress", fetch, Result{ExitCode: 1, Stderr: "Receiving objects:  10%\rremote: Failed to connect to " +
			gitCacheFrontHost + " port 443 after 1 ms\n"}, ""},
		{"a command its bound stopped", fetch, Result{TimedOut: true, ExitCode: -1, Stderr: refused.Stderr}, ""},
		{"a success", fetch, Result{Stderr: refused.Stderr}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			transfer, past := pastGitCache(tc.argv, tc.result)
			if want := tc.transfer != ""; past != want || (past && transfer != tc.transfer) {
				t.Fatalf("pastGitCache(%q) = %q, %t; want %q, %t", tc.argv, transfer, past, tc.transfer, want)
			}
		})
	}
}

// fakeTransportGit stands in for git on both of a pod's paths. With the pod's include marker it is
// routed and fails as git does when the cache's front refuses; without it, as a pod runner runs it
// past the front, it is direct and gives what FAKE_DIRECT_STDERR and FAKE_DIRECT_EXIT say. Each run
// appends its path to the file FAKE_RUNS names.
const fakeTransportGit = `#!/bin/sh
if [ -n "${LEGION_POD_GIT_INCLUDES-}" ]; then
	printf 'routed\n' >>"$FAKE_RUNS"
	sleep "${FAKE_ROUTED_SLEEP:-0}"
	printf "fatal: unable to access 'https://%s/acme/widgets/': Failed to connect to %s port 443 after 1 ms: Couldn't connect to server\n" "$FAKE_FRONT" "$FAKE_FRONT" >&2
	exit 128
fi
printf 'direct\n' >>"$FAKE_RUNS"
sleep "${FAKE_DIRECT_SLEEP:-0}"
printf '%s' "${FAKE_DIRECT_STDERR-}" >&2
exit "${FAKE_DIRECT_EXIT:-0}"
`

type fakeTransport struct {
	runner   execRunner
	dir      string
	runsFile string
	mu       sync.Mutex
	logged   []string
}

// newFakeTransport is a runner of newRunner's over fakeTransportGit. include puts the route the
// marker names among the environment's git pairs, as a routed pod's admission does.
func newFakeTransport(t *testing.T, newRunner func(procgroup.Starter, []string, time.Duration, map[string]string) Runner, include bool, env ...string) *fakeTransport {
	t.Helper()
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	if err := execfile.Write(git, []byte(fakeTransportGit), 0o700); err != nil {
		t.Fatal(err)
	}
	route := filepath.Join(dir, "routes.gitconfig")
	f := &fakeTransport{dir: dir, runsFile: filepath.Join(dir, "runs")}
	base := []string{"PATH=" + os.Getenv("PATH"), "FAKE_RUNS=" + f.runsFile, "FAKE_FRONT=" + gitCacheFrontHost, podIncludes(t, route)}
	if include {
		base = append(base, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0="+route)
	}
	f.runner = newRunner(procgroup.NoReaper, merge(base, env), time.Minute, map[string]string{"git": git}).(execRunner)
	f.runner.log = func(line string) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.logged = append(f.logged, line)
	}
	return f
}

func (f *fakeTransport) run(t *testing.T, timeout time.Duration, argv ...string) (Result, error) {
	t.Helper()
	return f.runner.Run(t.Context(), Command{Argv: argv, Dir: f.dir, Timeout: timeout})
}

func (f *fakeTransport) runs(t *testing.T) []string {
	t.Helper()
	body, err := os.ReadFile(f.runsFile)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	return strings.Fields(string(body))
}

func TestAPodRunnerRunsAGitTransferAgainPastAnUnreachedCacheFront(t *testing.T) {
	t.Parallel()
	gitHubRefused := "fatal: unable to access 'https://github.com/acme/widgets/': Failed to connect to github.com port 443 after 2 ms: Couldn't connect to server\n"
	frontRefused := "fatal: unable to access 'https://" + gitCacheFrontHost + "/acme/widgets/': Failed to connect to " + gitCacheFrontHost + " port 443 after 1 ms: Couldn't connect to server\n"
	for _, tc := range []struct {
		name         string
		env          []string
		exit         int
		directStderr string
	}{
		{name: "a direct attempt that succeeds"},
		{name: "a direct attempt GitHub refuses", env: []string{"FAKE_DIRECT_EXIT=128", "FAKE_DIRECT_STDERR=" + gitHubRefused}, exit: gitFatalExit, directStderr: gitHubRefused},
		{name: "a direct attempt that cannot reach the front either", env: []string{"FAKE_DIRECT_EXIT=128", "FAKE_DIRECT_STDERR=" + frontRefused}, exit: gitFatalExit, directStderr: frontRefused},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeTransport(t, NewPodRunner, true, tc.env...)
			result, err := f.run(t, time.Minute, "git", "fetch", "origin")
			if err != nil || result.ExitCode != tc.exit || result.Stderr != tc.directStderr {
				t.Fatalf("Run = exit %d, stderr %q, %v; want the direct attempt's exit %d and stderr %q", result.ExitCode, result.Stderr, err, tc.exit, tc.directStderr)
			}
			if got := f.runs(t); !slices.Equal(got, []string{"routed", "direct"}) {
				t.Fatalf("the fetch ran %q, want once routed and once direct", got)
			}
			if !slices.Equal(f.logged, pastFront("git fetch")) {
				t.Fatalf("the runner logged %q, want %q", f.logged, pastFront("git fetch"))
			}
		})
	}
}

func TestAPodRunnerRunsOnceWhatItCannotTakePastTheCacheFront(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		newRunner func(procgroup.Starter, []string, time.Duration, map[string]string) Runner
		include   bool
		argv      []string
	}{
		{"a command that reads no remote", NewPodRunner, true, []string{"git", "cat-file", "-e", "HEAD"}},
		{"a push", NewPodRunner, true, []string{"git", "push", "origin", "HEAD"}},
		{"a runner outside a pod", func(start procgroup.Starter, env []string, timeout time.Duration, tools map[string]string) Runner {
			return NewRunnerIn(start, env, timeout, tools)
		}, true, []string{"git", "fetch", "origin"}},
		{"a pod whose git includes nothing of its container's", NewPodRunner, false, []string{"git", "fetch", "origin"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeTransport(t, tc.newRunner, tc.include)
			result, err := f.run(t, time.Minute, tc.argv...)
			if err != nil || result.ExitCode != gitFatalExit || !strings.Contains(result.Stderr, "Failed to connect to "+gitCacheFrontHost) {
				t.Fatalf("Run = exit %d, stderr %q, %v; want the routed failure", result.ExitCode, result.Stderr, err)
			}
			if got := f.runs(t); !slices.Equal(got, []string{"routed"}) || len(f.logged) != 0 {
				t.Fatalf("%q ran %q and logged %q; want one routed run and no line", tc.argv, got, f.logged)
			}
		})
	}
}

func TestAPodRunnersSecondRunEndsWithinTheCommandsOwnTimeLimit(t *testing.T) {
	t.Parallel()
	const limit = 4 * time.Second
	f := newFakeTransport(t, NewPodRunner, true, "FAKE_ROUTED_SLEEP=3", "FAKE_DIRECT_SLEEP=30")
	began := time.Now()
	result, err := f.run(t, limit, "git", "fetch", "origin")
	took := time.Since(began)
	if err != nil || !result.TimedOut {
		t.Fatalf("Run = %+v, %v; want the direct attempt stopped at the command's time limit", result, err)
	}
	if got := f.runs(t); !slices.Equal(got, []string{"routed", "direct"}) {
		t.Fatalf("the fetch ran %q, want once routed and once direct", got)
	}
	// The routed attempt takes 3s of the 4s limit, so the direct one has 1s: a limit of its own
	// would end the pair after 7s.
	if took > limit+procgroup.StopGrace+500*time.Millisecond {
		t.Fatalf("the routed and direct attempts took %s together, want them within the command's %s limit", took, limit)
	}
	t.Logf("the routed and direct attempts took %s under a %s limit", took, limit)
}

func TestARunPastTheCacheFrontEndsWithinItsCallersLimit(t *testing.T) {
	t.Parallel()
	const limit = 4 * time.Second
	f := newFakeTransport(t, NewPodRunner, true, "FAKE_ROUTED_SLEEP=3", "FAKE_DIRECT_SLEEP=30")
	clock := newTestClock()
	steps := cloneSteps{clock: clock, deadline: clock.Now().Add(limit), bound: limit, dir: f.dir}
	began := time.Now()
	err := steps.runIn(t.Context(), f.runner, f.dir,
		[]string{"git", "--git-dir=" + filepath.Join(f.dir, "clone"), "ls-remote", "--symref", "https://github.com/acme/widgets", "HEAD"}, nil)
	took := time.Since(began)
	if err == nil {
		t.Fatal("the read of the origin's refs succeeded, want it stopped at the clone step's limit")
	}
	if got := f.runs(t); !slices.Equal(got, []string{"routed", "direct"}) {
		t.Fatalf("the read ran %q, want once routed and once direct", got)
	}
	if took > limit+procgroup.StopGrace+500*time.Millisecond {
		t.Fatalf("the routed and direct reads took %s together, want them within the clone step's %s limit: %v", took, limit, err)
	}
	t.Logf("the routed and direct reads took %s under the clone step's %s limit: %v", took, limit, err)
}

func TestAnIssueCloneScrubsTheTokenFromTheDirectAttemptsError(t *testing.T) {
	t.Parallel()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	// The pod's own way to GitHub, which the direct attempt keeps, goes to a refusing port at a
	// URL that holds the token, so git's report of the refused connection would carry it.
	forms := []string{testInstallationToken}
	github := filepath.Join(t.TempDir(), "github.gitconfig")
	if err := os.WriteFile(github, []byte("[url \"https://127.0.0.1:"+port+"/"+strings.Join(forms, "/")+"/\"]\n\tinsteadOf = https://github.com/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	route := refusedFrontRoute(t)
	env := merge(merge(os.Environ(), testIdentity), []string{"no_proxy=127.0.0.1," + gitCacheFrontHost, "NO_PROXY=127.0.0.1," + gitCacheFrontHost,
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + route,
		"GIT_CONFIG_KEY_1=include.path", "GIT_CONFIG_VALUE_1=" + github, podIncludes(t, route)})
	var mu sync.Mutex
	var logged, past []string
	keep := func(lines *[]string) func(string) {
		return func(line string) {
			mu.Lock()
			defer mu.Unlock()
			*lines = append(*lines, line)
		}
	}
	run := NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t)).(execRunner)
	run.log = keep(&past)
	clock := newTestClock()

	_, err = fillIssueClone(t, run, clock, issuePodRemote(t, staticToken(testInstallationToken), "", clock, keep(&logged)))
	if err == nil {
		t.Fatal("the clone succeeded, want the direct attempt's refused connection")
	}
	if !strings.Contains(err.Error(), "Failed to connect to 127.0.0.1 port "+port) || !strings.Contains(err.Error(), "127.0.0.1:"+port+"/***/") || len(past) == 0 {
		t.Fatalf("the clone failed with %q after the pod runner logged %q; want the direct attempt's refused connection, its URL scrubbed", err, past)
	}
	for _, text := range slices.Concat([]string{err.Error()}, logged, past) {
		for _, form := range forms {
			if strings.Contains(text, form) {
				t.Fatalf("%q holds the provisioning token", text)
			}
		}
	}
}

// routedIssueClone fills an issue pod's clone as provisioning does (ensureRepoClone with
// issuePodRemote) through a pod runner whose git configuration includes the route routeTo writes,
// as the pod's container names it. A server that takes the provisioning token alone stands in for
// github.com; routeTo also gives the certificate authority its route needs.
type routedIssueClone struct {
	repo, clone string
	upstream    *fixturegit.GitHubStandIn
	clock       *testClock
	mu          sync.Mutex
	past        []string
}

func cloneIssueThroughRoute(t *testing.T, routeTo func(repo string) (route string, ca []byte)) (*routedIssueClone, error) {
	t.Helper()
	c := &routedIssueClone{repo: localBareRemote(t), clock: newTestClock()}
	c.upstream = fixturegit.NewGitHubStandIn(t, c.repo, false, testInstallationToken)
	route, routeCA := routeTo(c.repo)
	upstreamCA, err := os.ReadFile(strings.TrimPrefix(c.upstream.Env[0], "GIT_SSL_CAINFO="))
	if err != nil {
		t.Fatal(err)
	}
	ca := filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, slices.Concat(upstreamCA, routeCA), 0o600); err != nil {
		t.Fatal(err)
	}
	env := merge(merge(os.Environ(), testIdentity), c.upstream.Env)
	env = merge(env, []string{"no_proxy=127.0.0.1," + gitCacheFrontHost, "NO_PROXY=127.0.0.1," + gitCacheFrontHost, "GIT_SSL_CAINFO=" + ca,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + route, podIncludes(t, route)})
	run := NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t)).(execRunner)
	run.log = func(line string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.past = append(c.past, line)
	}
	c.clone, err = fillIssueClone(t, run, c.clock, issuePodRemote(t, staticToken(testInstallationToken), "", c.clock, func(line string) { t.Log(line) }))
	return c, err
}

func TestAnIssueCloneGoesToGitHubAtOnceWhenTheCacheFrontRefuses(t *testing.T) {
	t.Parallel()
	began := time.Now()
	c, err := cloneIssueThroughRoute(t, func(string) (string, []byte) { return refusedFrontRoute(t), nil })
	took := time.Since(began)
	if err != nil {
		t.Fatalf("clone with the cache's front refusing: %v (waited %v)", err, c.clock.waits)
	}
	if len(c.clock.waits) != 0 {
		t.Fatalf("the clone waited %v, want no wait for the front", c.clock.waits)
	}
	transfers := pastFront("git clone", "git fetch", "git ls-remote", "jj git clone", "jj git fetch")
	if len(c.past) == 0 || slices.ContainsFunc(c.past, func(line string) bool { return !slices.Contains(transfers, line) }) {
		t.Fatalf("the pod runner logged %q, want a line for each transfer it ran again past the front", c.past)
	}
	c.upstream.TokensPresented(t, testInstallationToken)
	head := strings.TrimSpace(runSetup(t, c.repo, "git", "rev-parse", "main"))
	runSetup(t, filepath.Join(c.clone, ".git"), "git", "cat-file", "-e", head+"^{commit}")
	t.Logf("the issue clone went past the refused front to GitHub in %s; the pod runner logged %q", took, c.past)
}

func TestAnIssueCloneKeepsAWorkingCacheRoute(t *testing.T) {
	t.Parallel()
	var cache *fixturegit.HTTPOrigin
	c, err := cloneIssueThroughRoute(t, func(repo string) (string, []byte) {
		cache = fixturegit.NewHTTPOrigin(t, repo, "acme/widgets", testInstallationToken)
		return writeGitRoute(t, cache), cache.CA
	})
	if err != nil {
		t.Fatalf("clone through a working route: %v", err)
	}
	if len(c.past) != 0 || len(c.clock.waits) != 0 {
		t.Fatalf("the pod runner logged %q and the clone waited %v; want nothing run past a working route", c.past, c.clock.waits)
	}
	if got := cache.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("the cache received %d credentials, want the provisioning credential", len(got))
	}
	if got := c.upstream.Presented(); len(got) != 0 {
		t.Fatalf("GitHub received %d authenticated requests, want none while the route works", len(got))
	}
}

// frontFetches is a pod runner that counts the fetches its callers run and keeps the lines it logs
// for each it runs again past the cache's front.
type frontFetches struct {
	Runner
	mu                           sync.Mutex
	fetches, withTip, withoutTip int
	past                         []string
}

func newFrontFetches(env []string, git string) *frontFetches {
	r := &frontFetches{}
	pod := NewPodRunner(procgroup.NoReaper, env, CommandTimeout, map[string]string{"git": git}).(execRunner)
	pod.log = func(line string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		r.past = append(r.past, line)
	}
	r.Runner = pod
	return r
}

func (r *frontFetches) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "fetch") {
		r.mu.Lock()
		r.fetches++
		if slices.ContainsFunc(command.Argv, func(arg string) bool { return strings.HasPrefix(arg, "--negotiation-tip=") }) {
			r.withTip++
		} else {
			r.withoutTip++
		}
		r.mu.Unlock()
	}
	return r.Runner.Run(ctx, command)
}

// routedReview is a reviewer's shared clone that holds base and lacks head, which only remote
// holds, served as GitHub's https://github.com/example/review.
func routedReview(t *testing.T) (f *reviewFixture, base, head, remote string) {
	t.Helper()
	f = newReviewFixture(t)
	remote = localBareRemote(t)
	base = f.fixture.Run(remote, f.git, "rev-parse", "main")
	f.fixture.Run(f.ws.Clone, f.git, "fetch", remote, "main")
	f.checkout(base)
	head = pushRemoteBranch(t, remote, "review-head", "notes.txt")
	return f, base, head, remote
}

func routedReviewRunner(t *testing.T, f *reviewFixture, route, github string) *frontFetches {
	t.Helper()
	return newFrontFetches(withPodRoute(t, merge(f.fixture.Env, routedTransport(t)), route, github), f.git)
}

func TestAReviewFetchGoesToGitHubAtOnceWhenTheCacheFrontRefuses(t *testing.T) {
	t.Parallel()
	f, base, head, remote := routedReview(t)
	github := fixturegit.NewHTTPOrigin(t, remote, f.ws.Repo.String(), testInstallationToken)
	run := routedReviewRunner(t, f, refusedFrontRoute(t), writeGitRoute(t, github))
	clock := newTestClock()
	var logged []string
	began := time.Now()

	err := prepareReviewSnapshotsOn(t.Context(), run, clock, func(line string) { logged = append(logged, line) },
		f.ws.Dir, base, head, originWithHelper(GitHubURL(f.ws.Repo), GitHubCredentialHelper))
	took := time.Since(began)
	if err != nil {
		t.Fatalf("prepare with the cache's front refusing: %v (logged %q, waited %v)", err, logged, clock.waits)
	}
	if run.fetches != 1 || !slices.Equal(run.past, pastFront("git fetch")) || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("the preparation ran %d fetches, the pod runner logged %q, and the preparation waited %v and logged %q; "+
			"want one fetch, run again once past the front, and no wait or retry", run.fetches, run.past, clock.waits, logged)
	}
	if got := github.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("GitHub received %d credentials, want the review role's credential alone", len(got))
	}
	if _, err := f.fixture.Try(f.ws.Clone, f.git, "cat-file", "-e", head); err != nil {
		t.Fatalf("the shared clone lacks the head %s after the direct fetch: %v", head, err)
	}
	t.Logf("the review fetch went past the refused front to GitHub; the preparation took %s", took)
}

func TestAReviewFetchKeepsAWorkingCacheRoute(t *testing.T) {
	t.Parallel()
	f, base, head, remote := routedReview(t)
	cache := fixturegit.NewHTTPOrigin(t, remote, f.ws.Repo.String(), testInstallationToken)
	github := fixturegit.NewHTTPOrigin(t, remote, f.ws.Repo.String(), testInstallationToken)
	run := routedReviewRunner(t, f, writeGitRoute(t, cache), writeGitRoute(t, github))
	clock := newTestClock()
	var logged []string

	err := prepareReviewSnapshotsOn(t.Context(), run, clock, func(line string) { logged = append(logged, line) },
		f.ws.Dir, base, head, originWithHelper(GitHubURL(f.ws.Repo), GitHubCredentialHelper))
	if err != nil {
		t.Fatalf("prepare through a working route: %v", err)
	}
	if run.fetches != 1 || len(run.past) != 0 || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("the preparation ran %d fetches, the pod runner logged %q, and the preparation waited %v and logged %q; want one routed fetch alone",
			run.fetches, run.past, clock.waits, logged)
	}
	if got := cache.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("the cache received %d credentials, want the review role's credential", len(got))
	}
	if got := github.Presented(); len(got) != 0 {
		t.Fatalf("GitHub received %d requests, want none while the route works", len(got))
	}
}

func TestARefusedReviewFetchWithANegotiationTipRunsOneSeriesOfRetries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		present bool
	}{
		{"commits still absent", false},
		{"commits another fetch brought", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, base, head, _ := routedReview(t)
			run := newFrontFetches(merge(f.fixture.Env, []string{"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1"}), f.git)
			store, err := openReviewPreparation(t.Context(), run, f.ws.Dir, base, head)
			if err != nil {
				t.Fatal(err)
			}
			defer store.close()
			clock := newTestClock()
			store.clock, store.log = clock, func(string) {}
			origin := originWithHelper("https://"+testport.Refused(t)+"/"+f.ws.Repo.String(), GitHubCredentialHelper)
			want := head
			if tc.present {
				want = base
			}

			err = store.fetchAbsentCommits(t.Context(), origin, reviewFetch{ids: []string{want}, have: base, depth: 1, deadline: clock.Now().Add(CloneTimeout)})
			if tc.present && err != nil {
				t.Fatalf("fetch of commits the clone holds = %v, want nil once the fetch's retries end", err)
			}
			if !tc.present && (err == nil || !strings.Contains(err.Error(), "Failed to connect to 127.0.0.1 port ")) {
				t.Fatalf("fetch from a refusing origin = %v, want its refused connection", err)
			}
			if n := len(fetchBackoff) + 1; run.withTip != n || run.withoutTip != 0 || !slices.Equal(clock.waits, fetchBackoff) {
				t.Fatalf("the fetch ran %d times with its negotiation tip and %d without and waited %v; want %d with it, none without and the waits %v once",
					run.withTip, run.withoutTip, clock.waits, n, fetchBackoff)
			}
		})
	}
}

// routedStart is newBranchFixture's issue clone with origin at its GitHub URL, as a pod's clone
// has it, and runners that read git's configuration as `legion working-copy` in a routed pod does.
type routedStart struct {
	f              *branchFixture
	mu             sync.Mutex
	routed, direct []string
	run, runDirect func(args ...string) (string, error)
}

func newRoutedStart(t *testing.T, routeTo func(f *branchFixture) string) *routedStart {
	t.Helper()
	f := newBranchFixture(t)
	route := routeTo(f)
	repository := ghrepo.MustParse("acme/widgets")
	f.run.Run(f.clone, "git", "remote", "set-url", "origin", GitHubURL(repository))
	stand := t.TempDir()
	if err := os.MkdirAll(filepath.Join(stand, "acme"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(f.remote, filepath.Join(stand, filepath.FromSlash(repository.String()))); err != nil {
		t.Fatal(err)
	}
	github := filepath.Join(t.TempDir(), "github.gitconfig")
	if err := os.WriteFile(github, []byte("[url \""+stand+"/\"]\n\tinsteadOf = https://github.com/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := withPodRoute(t, merge(fixtureenv.Isolated(f.home), append(routedTransport(t), "GIT_ALLOW_PROTOCOL=file:https")), route, github)
	direct, leftOut, err := WithoutPodGitIncludes(env)
	if err != nil || !leftOut {
		t.Fatalf("WithoutPodGitIncludes = left out %t, %v; want the route left out", leftOut, err)
	}
	s := &routedStart{f: f}
	ctx := t.Context()
	runIn := func(env []string, calls *[]string) func(args ...string) (string, error) {
		return func(args ...string) (string, error) {
			use := env
			if filepath.Base(args[0]) == "git" && slices.Contains(args, "push") {
				use = direct // The image's git (docker/git) pushes without the pod's includes.
			}
			s.mu.Lock()
			*calls = append(*calls, strings.Join(args, " "))
			s.mu.Unlock()
			return RunCommand(ctx, procgroup.NoReaper, time.Minute, time.Now(), use, f.ws, nil, args)
		}
	}
	s.run, s.runDirect = runIn(env, &s.routed), runIn(direct, &s.direct)
	return s
}

func (s *routedStart) prepare(t *testing.T, clock *testClock, logged *[]string) (StartedAt, error) {
	t.Helper()
	start := WorkingCopyStart{Branch: nextBranch, Base: "main", MergedHead: s.f.mergedHead,
		Clock: clock, Log: func(line string) { *logged = append(*logged, line) }, Deadline: clock.Now().Add(time.Minute), RunDirect: s.runDirect}
	return start.Prepare(t.Context(), s.run, nil, "git", s.f.jj, s.f.ws)
}

func countRuns(calls []string, command string) int {
	n := 0
	for _, call := range calls {
		if strings.Contains(call, command) {
			n++
		}
	}
	return n
}

func TestAStartFetchGoesToGitHubAtOnceWhenTheCacheFrontRefuses(t *testing.T) {
	t.Parallel()
	s := newRoutedStart(t, func(*branchFixture) string { return refusedFrontRoute(t) })
	old := s.f.workingCopy()
	tip := s.f.advanceMain()
	clock := newTestClock()
	var logged []string
	began := time.Now()

	started, err := s.prepare(t, clock, &logged)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("Prepare with the cache's front refusing: %v (logged %q, waited %v)", err, logged, clock.waits)
	}
	if want := (StartedAt{Moved: true, From: old, At: tip, Base: "main"}); started != want {
		t.Fatalf("Prepare = %+v, want %+v", started, want)
	}
	fetch := " fetch --no-tags --no-write-fetch-head origin " + tip
	if routed, direct := countRuns(s.routed, fetch), countRuns(s.direct, fetch); routed != 1 || direct != 1 || len(clock.waits) != 0 {
		t.Fatalf("the fetch of %s ran %d times through the route and %d times directly and waited %v; want one of each and no wait",
			tip, routed, direct, clock.waits)
	}
	for _, command := range []string{" ls-remote origin ", " git fetch --remote origin "} {
		if routed, direct := countRuns(s.routed, command), countRuns(s.direct, command); routed != 1 || direct != 1 {
			t.Errorf("%q ran %d times through the route and %d times directly, want one of each", command, routed, direct)
		}
	}
	if want := pastFront("git ls-remote", "git fetch", "jj git fetch"); !slices.Equal(slices.Sorted(slices.Values(logged)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("Prepare logged %q, want %q: a line for each transfer it ran again past the front, and no retry", logged, want)
	}
	if got := strings.TrimSpace(s.f.git("ls-remote", "origin", "refs/heads/"+nextBranch)); !strings.HasPrefix(got, tip+"\t") {
		t.Fatalf("origin's %s is %q after Prepare, want main's head %s", nextBranch, got, tip)
	}
	t.Logf("the start went past the refused front to GitHub; Prepare took %s", took)
}

func TestAStartKeepsAWorkingCacheRoute(t *testing.T) {
	t.Parallel()
	var cache *fixturegit.HTTPOrigin
	s := newRoutedStart(t, func(f *branchFixture) string {
		cache = fixturegit.NewHTTPOrigin(t, f.remote, "acme/widgets", testInstallationToken)
		return writeGitRoute(t, cache)
	})
	old := s.f.workingCopy()
	tip := s.f.advanceMain()
	clock := newTestClock()
	var logged []string

	started, err := s.prepare(t, clock, &logged)
	if err != nil {
		t.Fatalf("Prepare through a working route: %v", err)
	}
	if want := (StartedAt{Moved: true, From: old, At: tip, Base: "main"}); started != want {
		t.Fatalf("Prepare = %+v, want %+v", started, want)
	}
	if len(s.direct) != 0 || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("Prepare ran %q directly, waited %v and logged %q; want nothing direct while the route works", s.direct, clock.waits, logged)
	}
	if countRuns(s.routed, " fetch --no-tags --no-write-fetch-head origin "+tip) != 1 {
		t.Fatalf("Prepare ran %q through the route, want one fetch of %s", s.routed, tip)
	}
	if got := cache.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("the cache received %d credentials, want the role's credential", len(got))
	}
}
