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
	marker, err := json.Marshal([]string{route})
	if err != nil {
		t.Fatal(err)
	}
	pairs := append(GitHubCredentialPairs(), [2]string{"include.path", route}, [2]string{"include.path", github})
	return append(appendGitConfig(slices.DeleteFunc(slices.Clone(env), isGitConfigPair), 0, pairs), PodGitIncludesEnv+"="+string(marker))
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

func TestOnlyLeavingThePairOutTakesTheRouteAway(t *testing.T) {
	t.Parallel()
	git := fixturegit.CompiledGit(t)
	dir := t.TempDir()
	empty := filepath.Join(dir, "empty.gitconfig")
	if err := os.WriteFile(empty, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	env := withPodRoute(t, fixtureenv.Isolated(dir), refusedFrontRoute(t), empty)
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
	route := "url.https://" + gitCacheFrontHost
	if got := rewrites(env); !strings.Contains(got, route) {
		t.Fatalf("control: git reads the rewrites %q with the pod's pairs, want the route to %s", got, gitCacheFrontHost)
	}
	if got := rewrites(env, "-c", "include.path=/dev/null"); !strings.Contains(got, route) {
		t.Fatalf("git -c include.path=/dev/null reads the rewrites %q, want the route still there: the setting adds an include and removes none", got)
	}
	direct, err := GitPushEnvironment(env)
	if err != nil {
		t.Fatal(err)
	}
	if got := rewrites(direct); got != "" {
		t.Fatalf("git reads the rewrites %q without the pod's includes, want none", got)
	}
	if !slices.Equal(env, held) {
		t.Fatal("GitPushEnvironment changed the environment it was given")
	}
}

func TestOnlyAnUnreachedCacheFrontSendsAnAttemptDirect(t *testing.T) {
	t.Parallel()
	front := "fatal: unable to access 'https://" + gitCacheFrontHost + "/acme/widgets/': "
	for _, tc := range []struct {
		name   string
		routed Result
		direct bool
	}{
		{name: "a refused connection", direct: true,
			routed: Result{ExitCode: gitFatalExit, Stderr: front + "Failed to connect to " + gitCacheFrontHost + " port 443 after 3 ms: Couldn't connect to server\n"}},
		{name: "a connect that timed out", direct: true,
			routed: Result{ExitCode: gitFatalExit, Stderr: front + "Failed to connect to " + gitCacheFrontHost + " port 443 after 127010 ms: Couldn't connect to server\n"}},
		{name: "a name that does not resolve", direct: true,
			routed: Result{ExitCode: gitFatalExit, Stderr: front + "Could not resolve host: " + gitCacheFrontHost + "\n"}},
		{name: "jj's report of git's refused connection", direct: true,
			routed: Result{ExitCode: 1, Stderr: "Fetching from Git remotes: origin\nError: Git process failed: External git program failed:\n" +
				front + "Failed to connect to " + gitCacheFrontHost + " port 443 after 1 ms: Could not connect to server\n"}},
		{name: "a refused connection to GitHub",
			routed: Result{ExitCode: gitFatalExit, Stderr: "fatal: unable to access 'https://github.com/acme/widgets/': Failed to connect to github.com port 443 after 3 ms: Couldn't connect to server\n"}},
		{name: "a proxy that refuses",
			routed: Result{ExitCode: gitFatalExit, Stderr: front + "Failed to connect to 127.0.0.1 port 1 after 0 ms: Couldn't connect to server\n"}},
		{name: "a host whose name starts with the front's",
			routed: Result{ExitCode: gitFatalExit, Stderr: front + "Could not resolve host: " + gitCacheFrontHost + ".example\n"}},
		{name: "the front's 503",
			routed: Result{ExitCode: gitFatalExit, Stderr: front + "The requested URL returned error: 503\n"}},
		{name: "a stream the front cut", routed: Result{ExitCode: gitFatalExit, Stderr: "fatal: early EOF\nfatal: fetch-pack: invalid index-pack output\n"}},
		{name: "a command its bound stopped",
			routed: Result{TimedOut: true, ExitCode: -1, Stderr: front + "Failed to connect to " + gitCacheFrontHost + " port 443 after 3 ms: Couldn't connect to server\n"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			failed := errors.New("the routed attempt failed")
			var logged []string
			directs := 0
			result, err := directPastGitCache(func(line string) { logged = append(logged, line) }, "the fetch",
				func() (Result, error) { return tc.routed, failed },
				func() (Result, error) { directs++; return Result{}, nil })
			if !tc.direct {
				if directs != 0 || !errors.Is(err, failed) || result.Stderr != tc.routed.Stderr || len(logged) != 0 {
					t.Fatalf("ran direct %d times, gave %v and logged %q; want the routed failure alone", directs, err, logged)
				}
				return
			}
			if directs != 1 || err != nil || len(logged) != 1 ||
				!strings.HasPrefix(logged[0], "the fetch could not reach the git cache's front at "+gitCacheFrontHost+"; running it again at once") {
				t.Fatalf("ran direct %d times, gave %v and logged %q; want one direct attempt, its success and one line naming the front", directs, err, logged)
			}
		})
	}
	t.Run("a routed success", func(t *testing.T) {
		t.Parallel()
		_, err := directPastGitCache(func(string) { t.Fatal("logged a success") }, "the fetch",
			func() (Result, error) { return Result{}, nil },
			func() (Result, error) { t.Fatal("ran a routed success again directly"); return Result{}, nil })
		if err != nil {
			t.Fatal(err)
		}
	})
	t.Run("no direct runner", func(t *testing.T) {
		t.Parallel()
		refused := Result{ExitCode: gitFatalExit, Stderr: front + "Could not resolve host: " + gitCacheFrontHost + "\n"}
		result, err := directPastGitCache(func(string) { t.Fatal("logged a fallback it cannot run") }, "the fetch",
			func() (Result, error) { return refused, errors.New("refused") }, nil)
		if err == nil || result.Stderr != refused.Stderr || result.ExitCode != refused.ExitCode {
			t.Fatalf("gave %+v, %v; want the routed failure", result, err)
		}
	})
}

type frontFetches struct {
	Runner
	mu                      sync.Mutex
	routed, direct, withTip int
	withoutTip              int
}

func (r *frontFetches) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "fetch") {
		r.mu.Lock()
		if command.withoutPodIncludes {
			r.direct++
		} else {
			r.routed++
		}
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
	env := withPodRoute(t, merge(f.fixture.Env, routedTransport(t)), route, github)
	return &frontFetches{Runner: NewPodRunner(procgroup.NoReaper, env, CommandTimeout, map[string]string{"git": f.git})}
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
	if run.routed != 1 || run.direct != 1 || len(clock.waits) != 0 {
		t.Fatalf("the review fetch ran %d times through the route and %d times directly and waited %v; want one of each and no wait",
			run.routed, run.direct, clock.waits)
	}
	if len(logged) != 1 || !strings.Contains(logged[0], "review fetch could not reach the git cache's front at "+gitCacheFrontHost) ||
		!strings.Contains(logged[0], "Failed to connect to "+gitCacheFrontHost+" port ") {
		t.Fatalf("the preparation logged %q, want one line that names the front's refused connection", logged)
	}
	if got := github.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("GitHub received %d credentials, want the review role's credential alone", len(got))
	}
	if _, err := f.fixture.Try(f.ws.Clone, f.git, "cat-file", "-e", head); err != nil {
		t.Fatalf("the shared clone lacks the head %s after the direct fetch: %v", head, err)
	}
	if took > 20*time.Second {
		t.Fatalf("the preparation took %s, want a few seconds: no wait for the front", took)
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
	if run.routed != 1 || run.direct != 0 || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("the review fetch ran %d times through the route and %d times directly, waited %v and logged %q; want one routed fetch alone",
			run.routed, run.direct, clock.waits, logged)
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
	f, base, head, _ := routedReview(t)
	run := &frontFetches{Runner: NewPodRunner(procgroup.NoReaper, merge(f.fixture.Env, []string{"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1"}),
		CommandTimeout, map[string]string{"git": f.git})}
	store, err := openReviewPreparation(t.Context(), run, f.ws.Dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	clock := newTestClock()
	store.clock, store.log = clock, func(string) {}
	origin := originWithHelper("https://"+testport.Refused(t)+"/"+f.ws.Repo.String(), GitHubCredentialHelper)

	err = store.fetchAbsentCommits(t.Context(), origin, reviewFetch{ids: []string{head}, have: base, depth: 1, deadline: clock.Now().Add(CloneTimeout)})
	var negotiated *reviewNegotiatedFetchError
	if err == nil || errors.As(err, &negotiated) || !strings.Contains(err.Error(), "Failed to connect to 127.0.0.1 port ") {
		t.Fatalf("fetch from a refusing origin = %v, want its refused connection, never a negotiation failure", err)
	}
	if want := len(fetchBackoff) + 1; run.withTip != want || run.withoutTip != 0 || !slices.Equal(clock.waits, fetchBackoff) {
		t.Fatalf("the fetch ran %d times with its negotiation tip and %d without and waited %v; want %d with it, none without and the waits %v once",
			run.withTip, run.withoutTip, clock.waits, want, fetchBackoff)
	}
}

// routedStart is newBranchFixture's issue clone with origin at its GitHub URL, as a pod's clone
// has it, and runners that read git's configuration as a routed pod's role does.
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
	direct, err := GitPushEnvironment(env)
	if err != nil {
		t.Fatal(err)
	}
	s := &routedStart{f: f}
	runIn := func(env []string, calls *[]string) func(args ...string) (string, error) {
		return func(args ...string) (string, error) {
			use := env
			if filepath.Base(args[0]) == "git" && slices.Contains(args, "push") {
				use = direct // The image's git (docker/git) pushes without the pod's includes.
			}
			s.mu.Lock()
			*calls = append(*calls, strings.Join(args, " "))
			s.mu.Unlock()
			return RunCommand(context.Background(), procgroup.NoReaper, time.Minute, time.Now(), use, f.ws, nil, args)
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
	if len(logged) != 3 || slices.ContainsFunc(logged, func(line string) bool {
		return !strings.Contains(line, "could not reach the git cache's front at "+gitCacheFrontHost) || strings.Contains(line, "retrying in")
	}) {
		t.Fatalf("Prepare logged %q, want three lines that each name the front and no retry", logged)
	}
	if got := strings.TrimSpace(s.f.git("ls-remote", "origin", "refs/heads/"+nextBranch)); !strings.HasPrefix(got, tip+"\t") {
		t.Fatalf("origin's %s is %q after Prepare, want main's head %s", nextBranch, got, tip)
	}
	if took > 30*time.Second {
		t.Fatalf("Prepare took %s, want seconds: no wait for the front", took)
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
