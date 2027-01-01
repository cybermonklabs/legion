package workspace

import (
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/execfile"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testport"
)

const (
	frontHost  = "front.cache.example"
	mirrorHost = "mirror.example"
)

func refusingRoute(t *testing.T, host string) string {
	t.Helper()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	route := filepath.Join(t.TempDir(), "routes.gitconfig")
	config := "[url \"https://" + host + ":" + port + "/\"]\n\tinsteadOf = https://github.com/\n" +
		"[http]\n\tcurloptResolve = " + host + ":" + port + ":127.0.0.1\n"
	if err := os.WriteFile(route, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return route
}

func withPodRoute(t *testing.T, env []string, route, github string) []string {
	t.Helper()
	pairs := append(GitHubCredentialPairs(), [2]string{"include.path", route}, [2]string{"include.path", github})
	return appendGitConfig(slices.DeleteFunc(slices.Clone(env), isGitConfigPair), 0, pairs)
}

func podIncludes(t *testing.T, route string) string {
	t.Helper()
	marker, err := json.Marshal([]string{route})
	if err != nil {
		t.Fatal(err)
	}
	return PodGitIncludesEnv + "=" + string(marker)
}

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
		"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1," + frontHost + "," + mirrorHost}
}

func pastLines(host string, transfers ...string) []string {
	lines := make([]string, 0, len(transfers))
	for _, transfer := range transfers {
		lines = append(lines, pastRouteLine(transfer, []string{host}))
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
	route := refusingRoute(t, frontHost)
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
	routed := "url.https://" + frontHost
	if got := rewrites(env); !strings.Contains(got, routed) {
		t.Fatalf("control: git reads the rewrites %q with the pod's pairs, want the route to %s", got, frontHost)
	}
	if got := rewrites(env, "-c", "include.path=/dev/null"); !strings.Contains(got, routed) {
		t.Fatalf("git -c include.path=/dev/null reads the rewrites %q, want the route still there: the setting adds an include and removes none", got)
	}
	probe, err := RunCommand(t.Context(), procgroup.NoReaper, time.Minute, time.Now(), env, dir, nil, slices.Concat([]string{git}, rewriteProbe))
	if err != nil {
		t.Fatalf("read where git's rewrites come from: %v", err)
	}
	if got := rewritesTo(probe, []string{frontHost}); !slices.Equal(got, []string{route}) {
		t.Fatalf("the files that send a URL to %s are %q, want the route %s alone", frontHost, got, route)
	}
	direct, leftOut, err := withoutIncludes(env, rewritesTo(probe, []string{frontHost}))
	if err != nil || !slices.Equal(leftOut, []string{route}) {
		t.Fatalf("withoutIncludes = left out %q, %v; want the route", leftOut, err)
	}
	if got := rewrites(direct); got != "" {
		t.Fatalf("git reads the rewrites %q without the route, want none", got)
	}
	if _, kept, err := withoutIncludes(direct, []string{empty}); err != nil || !slices.Equal(kept, []string{empty}) {
		t.Fatalf("the environment without the route includes %q of the other include %s, %v; want it kept", kept, empty, err)
	}
	if !slices.Equal(env, held) {
		t.Fatal("withoutIncludes changed the environment it was given")
	}
	marked := append(slices.Clone(env), podIncludes(t, route))
	pushed, err := GitPushEnvironment(marked)
	if err != nil || !slices.Equal(pushed, direct) {
		t.Fatalf("GitPushEnvironment = %q, %v; want the environment without the route or its marker, %q", pushed, err, direct)
	}
}

func rewriteEntry(origin, base string) string {
	return origin + "\x00url." + base + ".insteadof\nhttps://github.com/\x00"
}

func TestOnlyARewriteToAnUnreachedHostIsARoute(t *testing.T) {
	t.Parallel()
	front := "https://" + frontHost + "/"
	for _, tc := range []struct {
		name string
		out  string
		want []string
	}{
		{"a rewrite to the host", rewriteEntry("file:/r", front), []string{"/r"}},
		{"a rewrite to the host at a port", rewriteEntry("file:/r", "https://"+frontHost+":8443/"), []string{"/r"}},
		{"a rewrite to the host in other letters", rewriteEntry("file:/r", "https://FRONT.Cache.Example/"), []string{"/r"}},
		{"a rewrite to another host", rewriteEntry("file:/other", "https://"+mirrorHost+"/"), nil},
		{"a rewrite to a host whose name starts with the host's", rewriteEntry("file:/other", "https://"+frontHost+".example/"), nil},
		{"the rewrite among others", rewriteEntry("file:/other", "https://"+mirrorHost+"/") + rewriteEntry("file:/r", front) + rewriteEntry("file:/r", front), []string{"/r"}},
		{"a rewrite set on git's command line", rewriteEntry("command line:", front), nil},
		{"a remote whose URL names the host", "file:/c\x00remote.origin.url\nhttps://" + frontHost + "/acme/widgets\x00", nil},
		{"no rewrite", "", nil},
	} {
		if got := rewritesTo(tc.out, []string{frontHost}); !slices.Equal(got, tc.want) {
			t.Errorf("%s: rewritesTo = %q, want %q", tc.name, got, tc.want)
		}
	}
}

func TestOnlyAGitTransferThatCouldNotReachARoutedHostRunsAgain(t *testing.T) {
	t.Parallel()
	env := appendGitConfig([]string{"PATH=/usr/bin"}, 0, [][2]string{{"include.path", "/r"}, {"include.path", "/m"}})
	rewrites := rewriteEntry("file:/r", "https://"+frontHost+"/") + rewriteEntry("file:/m", "https://"+mirrorHost+"/")
	ask := func(args ...string) (string, error) {
		if !slices.Equal(args, rewriteProbe) {
			return "", errors.New("not the rewrite probe")
		}
		return rewrites, nil
	}
	fetch := []string{"git", "fetch", "origin"}
	front := "fatal: unable to access 'https://" + frontHost + "/acme/widgets/': "
	refused := Result{ExitCode: gitFatalExit, Stderr: front + "Failed to connect to " + frontHost + " port 443 after 3 ms: Couldn't connect to server\n"}
	failed := func(stderr string) Result { return Result{ExitCode: gitFatalExit, Stderr: stderr} }
	for _, tc := range []struct {
		name     string
		argv     []string
		result   Result
		transfer string
		left     string
		host     string
	}{
		{"a refused connection", fetch, refused, "git fetch", "/r", frontHost},
		{"a connect that timed out", fetch, failed(front + "Failed to connect to " + frontHost + " port 443 after 127010 ms: Connection timed out\n"), "git fetch", "/r", frontHost},
		{"a name that does not resolve", fetch, failed(front + "Could not resolve host: " + frontHost + "\n"), "git fetch", "/r", frontHost},
		{"git's report in French, which a transfer in the C locale does not give", fetch, failed("fatal\u00a0: impossible d'accéder à 'https://" + frontHost +
			"/acme/widgets/'\u00a0: Failed to connect to " + frontHost + " port 443 after 3 ms: Couldn't connect to server\n"), "", "", ""},
		{"git's report in German, which a transfer in the C locale does not give", fetch, failed("schwerwiegend: Konnte nicht auf 'https://" + frontHost +
			"/acme/widgets/' zugreifen: Failed to connect to " + frontHost + " port 443 after 3 ms: Couldn't connect to server\n"), "", "", ""},
		{"git's report after a clone's first line", []string{"git", "clone", "https://github.com/acme/widgets", "/d"}, failed("Cloning into '/d'...\n" + refused.Stderr),
			"git clone", "/r", frontHost},
		{"git's report after progress", fetch, failed("Receiving objects:  10% (1/10)\r" + refused.Stderr), "git fetch", "/r", frontHost},
		{"a refused connection to another routed host", fetch, failed("fatal: unable to access 'https://" + mirrorHost + "/acme/widgets/': Failed to connect to " +
			mirrorHost + " port 443 after 2 ms: Couldn't connect to server\n"), "git fetch", "/m", mirrorHost},
		{"jj's report of git's refused connection", []string{"/opt/jj/bin/jj", `--config=git.executable-path="/usr/bin/git"`, "-R", "/ws", "git", "fetch", "--remote", "origin"},
			Result{ExitCode: 1, Stderr: "Error: Git process failed: External git program failed:\n" + refused.Stderr}, "jj git fetch", "/r", frontHost},
		{"a jj fetch with its options after it", []string{"jj", "git", "fetch", "--branch", "main", "--ignore-working-copy", "--color=never", "-R", "/c"}, refused, "jj git fetch", "/r", frontHost},
		{"a clone after git's options", []string{"/usr/bin/git", "-c", "x.y=z", "--git-dir=/r", "-C", "/d", "clone", "https://github.com/acme/widgets"}, refused, "git clone", "/r", frontHost},
		{"an ls-remote", []string{"git", "ls-remote", "origin", "HEAD"}, refused, "git ls-remote", "/r", frontHost},
		{"jj git clone", []string{"jj", "--color", "never", "git", "clone", "https://github.com/acme/widgets", "/d"}, refused, "jj git clone", "/r", frontHost},
		{"a push", []string{"git", "push", "origin", "HEAD"}, refused, "", "", ""},
		{"jj git push", []string{"jj", "git", "push"}, refused, "", "", ""},
		{"a command that reads no remote", []string{"git", "cat-file", "-e", "HEAD"}, refused, "", "", ""},
		{"an alias named for a fetch", []string{"git", "-c", "alias.x=fetch", "status"}, refused, "", "", ""},
		{"a directory named fetch", []string{"git", "-C", "fetch", "status"}, refused, "", "", ""},
		{"git's help for a fetch", []string{"git", "--help", "fetch"}, refused, "", "", ""},
		{"jj log", []string{"jj", "log"}, refused, "", "", ""},
		{"jj with a repository named git", []string{"jj", "-R", "git", "fetch"}, refused, "", "", ""},
		{"gh", []string{"gh", "api", "repos/acme/widgets"}, refused, "", "", ""},
		{"no command", nil, refused, "", "", ""},
		{"a refused connection to a host no include sends a URL to", fetch, failed("fatal: unable to access 'https://github.com/acme/widgets/': Failed to connect to github.com port 443 after 3 ms: Couldn't connect to server\n"), "", "", ""},
		{"a proxy that refuses", fetch, failed(front + "Failed to connect to 127.0.0.1 port 1 after 0 ms: Couldn't connect to server\n"), "", "", ""},
		{"a host whose name starts with the routed host's", fetch, failed(front + "Could not resolve host: " + frontHost + ".example\n"), "", "", ""},
		{"the routed host's 503", fetch, failed(front + "The requested URL returned error: 503\n"), "", "", ""},
		{"a stream the routed host cut", fetch, failed("fatal: early EOF\nfatal: fetch-pack: invalid index-pack output\n"), "", "", ""},
		{"a line the remote sent", fetch, Result{ExitCode: 1, Stderr: "remote: fatal: unable to access 'https://x/': Failed to connect to " +
			frontHost + " port 443 after 1 ms: Couldn't connect to server\nerror: some refs were not updated\n"}, "", "", ""},
		{"a line the remote sent after progress", fetch, Result{ExitCode: 1, Stderr: "Receiving objects:  10%\rremote: Failed to connect to " +
			frontHost + " port 443 after 1 ms: x\n"}, "", "", ""},
		{"a server's remote error", fetch, failed("fatal: remote error: Failed to connect to " + frontHost + " port 443 after 1 ms: Couldn't connect to server\n"), "", "", ""},
		{"a server's message with a carriage return", fetch, failed("remote: Permission denied.\rFailed to connect to " + frontHost + " port 443 after 1 ms: x\n" +
			"fatal: unable to access 'https://" + frontHost + "/acme/widgets/': The requested URL returned error: 403\n"), "", "", ""},
		{"a server's message with git's whole report after a carriage return", fetch, failed("remote: Permission denied.\r" + refused.Stderr +
			"fatal: unable to access 'https://" + frontHost + "/acme/widgets/': The requested URL returned error: 403\n"), "", "", ""},
		{"a server's sideband error whose next line is git's whole report", fetch, failed("remote: Permission denied.\n" + refused.Stderr +
			"fatal: protocol error: bad pack header\n"), "", "", ""},
		{"git's report of a URL with an apostrophe", fetch, failed("fatal: unable to access 'https://" + frontHost + "/o'reilly/widgets/': Failed to connect to " +
			frontHost + " port 443 after 1 ms: Couldn't connect to server\n"), "git fetch", "/r", frontHost},
		{"a server's error over more lines", fetch, failed("fatal: remote error: Permission denied.\nfatal: unable to access 'https://" + frontHost + "/acme/widgets/': Failed to connect to " +
			frontHost + " port 443 after 1 ms: Couldn't connect to server\n"), "", "", ""},
		{"curl's words outside git's report", fetch, failed("error: Failed to connect to " + frontHost + " port 443 after 1 ms: Couldn't connect to server\n"), "", "", ""},
		{"a server's words after git's report of a ref list it cannot read", []string{"git", "ls-remote", "https://github.com/acme/widgets"},
			failed("fatal: invalid ls-refs response: invalid-ref\n" + refused.Stderr), "", "", ""},
		{"a server's words in git's report of its error", fetch, failed("fatal: remote error: unable to access 'https://x/': Failed to connect to " +
			frontHost + " port 443 after 1 ms: Couldn't connect to server\n"), "", "", ""},
		{"a fetch from a URL that names the routed host itself", []string{"git", "fetch", "https://" + frontHost + "/acme/widgets"}, refused, "", "", ""},
		{"a jj clone from a URL that names the routed host itself", []string{"jj", "git", "clone", "https://" + frontHost + "/acme/widgets", "/d"}, refused, "", "", ""},
		{"a jj clone from the routed host's URL after a tag", []string{"jj", "git", "clone", "--tag", "release", "https://" + frontHost + "/acme/widgets", "/d"}, refused, "", "", ""},
		{"a jj clone from the routed host's URL after a short tag", []string{"jj", "git", "clone", "-t", "release", "https://" + frontHost + "/acme/widgets", "/d"}, refused, "", "", ""},
		{"a jj clone from the routed host's URL after an object hash", []string{"jj", "git", "clone", "--object-hash", "sha1", "https://" + frontHost + "/acme/widgets", "/d"},
			refused, "", "", ""},
		{"a fetch from a URL that names the routed host at another port", []string{"git", "fetch", "https://" + frontHost + ":8443/acme/widgets"}, refused, "git fetch", "/r", frontHost},
		{"a fetch from a remote, whatever its URL", []string{"git", "fetch", "cache"}, refused, "git fetch", "/r", frontHost},
		{"a fetch from the routed host's URL after an option and its value", []string{"git", "fetch", "--depth", "1", "https://" + frontHost + "/acme/widgets"}, refused, "", "", ""},
		{"a clone from the routed host's URL after short options and a value", []string{"git", "clone", "-qj", "2", "https://" + frontHost + "/acme/widgets"}, refused, "", "", ""},
		{"a fetch from the routed host's URL after --", []string{"git", "fetch", "--", "https://" + frontHost + "/acme/widgets"}, refused, "", "", ""},
		{"an ls-remote whose upload-pack names the routed host", []string{"git", "ls-remote", "--upload-pack", "https://" + frontHost + "/acme/widgets", "origin"},
			refused, "git ls-remote", "/r", frontHost},
		{"a clone into a directory named like the routed host's URL", []string{"git", "clone", "https://github.com/acme/widgets", "https://" + frontHost + "/acme/widgets"},
			refused, "git clone", "/r", frontHost},
		{"a fetch after an option git may read as a longer one", []string{"git", "fetch", "--upload", "https://" + frontHost + "/acme/widgets", "origin"},
			refused, "git fetch", "/r", frontHost},
		{"a jj fetch, which names no URL", []string{"jj", "git", "fetch", "--remote", "https://" + frontHost + "/acme/widgets"}, refused, "jj git fetch", "/r", frontHost},
		{"words that are not curl's report", fetch, failed("fatal: Failed to connect to " + frontHost + " port 443\n"), "", "", ""},
		{"a command its bound stopped", fetch, Result{TimedOut: true, ExitCode: -1, Stderr: refused.Stderr}, "", "", ""},
		{"a success", fetch, Result{Stderr: refused.Stderr}, "", "", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			line, direct, past := pastUnreachedRoute(tc.argv, tc.result, env, ask)
			if want := tc.left != ""; past != want {
				t.Fatalf("pastUnreachedRoute(%q) runs again %t, want %t", tc.argv, past, want)
			}
			if !past {
				return
			}
			if want := pastRouteLine(tc.transfer, []string{tc.host}); line != want {
				t.Fatalf("pastUnreachedRoute(%q) logs %q, want %q", tc.argv, line, want)
			}
			kept := slices.DeleteFunc([]string{"/r", "/m"}, func(file string) bool { return file == tc.left })
			if _, left, err := withoutIncludes(direct, []string{tc.left}); err != nil || len(left) != 0 {
				t.Fatalf("the second run's environment includes %q, %v; want %s left out", left, err, tc.left)
			}
			if _, still, err := withoutIncludes(direct, kept); err != nil || !slices.Equal(still, kept) {
				t.Fatalf("the second run's environment includes %q of %q, %v; want them kept", still, kept, err)
			}
		})
	}
}

const fakeTransportGit = `#!/bin/sh
if [ "$1" = config ]; then
	exec "$FAKE_REAL_GIT" "$@"
fi
key=$("$FAKE_REAL_GIT" config --get-regexp '^url\..*\.insteadof$' | { read -r key _ && printf '%s' "$key"; })
host=${key#url.https://}
host=${host%%/*}
host=${host%%:*}
other=
[ "$("$FAKE_REAL_GIT" config --get user.name)" = other ] && other=+other
if [ -n "$host" ]; then
	printf 'routed%s\n' "$other" >>"$FAKE_RUNS"
	sleep "${FAKE_ROUTED_SLEEP:-0}"
	case "${LC_ALL:-${LC_MESSAGES:-${LANG-}}}" in
	fr*) printf "fatal\302\240: impossible d'acc\303\251der \303\240 'https://%s/acme/widgets/'\302\240: Failed to connect to %s port 443 after 1 ms: Couldn't connect to server\n" "$host" "${FAKE_UNREACHED:-$host}" >&2 ;;
	*) printf "fatal: unable to access 'https://%s/acme/widgets/': Failed to connect to %s port 443 after 1 ms: Couldn't connect to server\n" "$host" "${FAKE_UNREACHED:-$host}" >&2 ;;
	esac
	exit 128
fi
printf 'direct%s\n' "$other" >>"$FAKE_RUNS"
sleep "${FAKE_DIRECT_SLEEP:-0}"
printf '%s' "${FAKE_DIRECT_STDERR-}" >&2
exit "${FAKE_DIRECT_EXIT:-0}"
`

type fakeGitConfig struct {
	pairs    []string
	global   string
	fromHome bool
}

var fakeGitConfigFiles = map[string]string{
	"routes":    "[url \"https://" + frontHost + "/\"]\n\tinsteadOf = https://github.com/\n",
	"elsewhere": "[url \"https://" + mirrorHost + "/\"]\n\tinsteadOf = https://github.com/\n",
	"other":     "[user]\n\tname = other\n",
}

type fakeTransport struct {
	runner   execRunner
	dir      string
	runsFile string
	mu       sync.Mutex
	logged   []string
}

func newFakeTransport(t *testing.T, newRunner func(procgroup.Starter, []string, time.Duration, map[string]string) Runner, config fakeGitConfig, env ...string) *fakeTransport {
	t.Helper()
	dir := t.TempDir()
	git := filepath.Join(dir, "git")
	if err := execfile.Write(git, []byte(fakeTransportGit), 0o700); err != nil {
		t.Fatal(err)
	}
	for name, body := range fakeGitConfigFiles {
		if err := os.WriteFile(filepath.Join(dir, name+".gitconfig"), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	global := os.DevNull
	if config.global != "" {
		global = filepath.Join(dir, config.global+".gitconfig")
	}
	f := &fakeTransport{dir: dir, runsFile: filepath.Join(dir, "runs")}
	base := []string{"PATH=" + os.Getenv("PATH"), "HOME=" + dir, "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + global,
		"FAKE_RUNS=" + f.runsFile, "FAKE_REAL_GIT=" + fixturegit.CompiledGit(t)}
	var pairs [][2]string
	for _, name := range config.pairs {
		path := filepath.Join(dir, name+".gitconfig")
		if config.fromHome {
			path = "~/" + name + ".gitconfig"
		}
		pairs = append(pairs, [2]string{"include.path", path})
	}
	f.runner = newRunner(procgroup.NoReaper, appendGitConfig(merge(base, env), 0, pairs), time.Minute, map[string]string{"git": git}).(execRunner)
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

var routedPod = fakeGitConfig{pairs: []string{"routes"}}

func TestAPodRunnerRunsAGitTransferAgainPastAnUnreachedRoute(t *testing.T) {
	t.Parallel()
	gitHubRefused := "fatal: unable to access 'https://github.com/acme/widgets/': Failed to connect to github.com port 443 after 2 ms: Couldn't connect to server\n"
	frontRefused := "fatal: unable to access 'https://" + frontHost + "/acme/widgets/': Failed to connect to " + frontHost + " port 443 after 1 ms: Couldn't connect to server\n"
	for _, tc := range []struct {
		name         string
		config       fakeGitConfig
		env          []string
		exit         int
		directStderr string
		runs         []string
		host         string
	}{
		{name: "a direct attempt that succeeds", config: routedPod},
		{name: "a direct attempt GitHub refuses", config: routedPod, env: []string{"FAKE_DIRECT_EXIT=128", "FAKE_DIRECT_STDERR=" + gitHubRefused}, exit: gitFatalExit, directStderr: gitHubRefused},
		{name: "a direct attempt that cannot reach the routed host either", config: routedPod, env: []string{"FAKE_DIRECT_EXIT=128", "FAKE_DIRECT_STDERR=" + frontRefused}, exit: gitFatalExit, directStderr: frontRefused},
		{name: "a pod that includes another file as well", config: fakeGitConfig{pairs: []string{"other", "routes"}}, runs: []string{"routed+other", "direct+other"}},
		{name: "a route to another host", config: fakeGitConfig{pairs: []string{"elsewhere"}}, host: mirrorHost},
		{name: "a route included from HOME", config: fakeGitConfig{pairs: []string{"routes"}, fromHome: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeTransport(t, NewPodRunner, tc.config, tc.env...)
			result, err := f.run(t, time.Minute, "git", "fetch", "origin")
			if err != nil || result.ExitCode != tc.exit || result.Stderr != tc.directStderr {
				t.Fatalf("Run = exit %d, stderr %q, %v; want the direct attempt's exit %d and stderr %q", result.ExitCode, result.Stderr, err, tc.exit, tc.directStderr)
			}
			want := tc.runs
			if want == nil {
				want = []string{"routed", "direct"}
			}
			if got := f.runs(t); !slices.Equal(got, want) {
				t.Fatalf("the fetch ran %q, want %q: once routed, then once without the route alone", got, want)
			}
			host := tc.host
			if host == "" {
				host = frontHost
			}
			if !slices.Equal(f.logged, pastLines(host, "git fetch")) {
				t.Fatalf("the runner logged %q, want %q", f.logged, pastLines(host, "git fetch"))
			}
		})
	}
}

func TestAPodRunnerRunsOnceWhatItCannotTakePastAnUnreachedRoute(t *testing.T) {
	t.Parallel()
	outside := func(start procgroup.Starter, env []string, timeout time.Duration, tools map[string]string) Runner {
		return NewRunnerIn(start, env, timeout, tools)
	}
	fetch := []string{"git", "fetch", "origin"}
	for _, tc := range []struct {
		name      string
		newRunner func(procgroup.Starter, []string, time.Duration, map[string]string) Runner
		config    fakeGitConfig
		env       []string
		argv      []string
	}{
		{"a command that reads no remote", NewPodRunner, routedPod, nil, []string{"git", "cat-file", "-e", "HEAD"}},
		{"a push", NewPodRunner, routedPod, nil, []string{"git", "push", "origin", "HEAD"}},
		{"a runner outside a pod", outside, fakeGitConfig{pairs: []string{"routes"}, global: "routes"}, nil, fetch},
		{"a route git reads from a file no pair includes", NewPodRunner, fakeGitConfig{global: "routes"}, nil, fetch},
		{"a pair whose file sends GitHub to a host curl did not name", NewPodRunner, fakeGitConfig{pairs: []string{"elsewhere"}, global: "routes"}, nil, fetch},
		{"an include for a host curl did not name", NewPodRunner, routedPod, []string{"FAKE_UNREACHED=127.0.0.1"}, fetch},
		{"a URL that names the routed host itself", NewPodRunner, routedPod, nil, []string{"git", "fetch", "https://" + frontHost + "/acme/widgets"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newFakeTransport(t, tc.newRunner, tc.config, tc.env...)
			result, err := f.run(t, time.Minute, tc.argv...)
			if err != nil || result.ExitCode != gitFatalExit || !strings.Contains(result.Stderr, "Failed to connect to ") {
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
	const limit = 8 * time.Second
	f := newFakeTransport(t, NewPodRunner, routedPod, "FAKE_ROUTED_SLEEP=3", "FAKE_DIRECT_SLEEP=30")
	began := time.Now()
	result, err := f.run(t, limit, "git", "fetch", "origin")
	took := time.Since(began)
	if err != nil || !result.TimedOut {
		t.Fatalf("Run = %+v, %v; want the direct attempt stopped at the command's time limit", result, err)
	}
	if got := f.runs(t); !slices.Equal(got, []string{"routed", "direct"}) {
		t.Fatalf("the fetch ran %q, want once routed and once direct", got)
	}
	if took > limit+procgroup.StopGrace+500*time.Millisecond {
		t.Fatalf("the routed and direct attempts took %s together, want them within the command's %s limit", took, limit)
	}
	t.Logf("the routed and direct attempts took %s under a %s limit", took, limit)
}

func TestARunPastAnUnreachedRouteEndsWithinItsCallersLimit(t *testing.T) {
	t.Parallel()
	const limit = 8 * time.Second
	f := newFakeTransport(t, NewPodRunner, routedPod, "FAKE_ROUTED_SLEEP=3", "FAKE_DIRECT_SLEEP=30")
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

type minuteSpentClock struct {
	*testClock
	spent  time.Duration
	jumped bool
}

func (c *minuteSpentClock) Now() time.Time {
	now := c.testClock.Now()
	if !c.jumped {
		c.jumped = true
		c.advance(c.spent)
	}
	return now
}

func TestAClonesFormatReadPastAnUnreachedRouteEndsWithinItsMinute(t *testing.T) {
	t.Parallel()
	const left = 8 * time.Second
	f := newFakeTransport(t, NewPodRunner, routedPod, "FAKE_ROUTED_SLEEP=3", "FAKE_DIRECT_SLEEP=30")
	clock := &minuteSpentClock{testClock: newTestClock(), spent: time.Minute - left}
	steps := cloneSteps{clock: clock, deadline: clock.testClock.Now().Add(time.Hour), bound: time.Hour, dir: f.dir}
	began := time.Now()
	_, err := cloneOriginFormat(t.Context(), f.runner, steps, filepath.Join(f.dir, "clone"), "https://github.com/acme/widgets")
	took := time.Since(began)
	if err == nil {
		t.Fatal("the read of the origin's format succeeded, want it stopped at the end of its minute")
	}
	if got := f.runs(t); !slices.Equal(got, []string{"routed", "direct"}) {
		t.Fatalf("the read ran %q, want once routed and once direct", got)
	}
	if took > left+procgroup.StopGrace+500*time.Millisecond {
		t.Fatalf("the routed and direct reads took %s together, want them within the %s left of the format read's minute: %v", took, left, err)
	}
	t.Logf("the routed and direct reads took %s under the %s left of the format read's minute: %v", took, left, err)
}

type refusedDirect struct {
	run  execRunner
	port string
	mu   sync.Mutex
	past []string
}

func refuseTheDirectAttemptAt(t *testing.T, route string, path ...string) *refusedDirect {
	t.Helper()
	_, port, err := net.SplitHostPort(testport.Refused(t))
	if err != nil {
		t.Fatal(err)
	}
	github := filepath.Join(t.TempDir(), "github.gitconfig")
	if err := os.WriteFile(github, []byte("[url \"https://127.0.0.1:"+port+"/"+strings.Join(path, "/")+"/\"]\n\tinsteadOf = https://github.com/\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	env := merge(merge(os.Environ(), testIdentity), []string{"no_proxy=127.0.0.1," + frontHost, "NO_PROXY=127.0.0.1," + frontHost,
		"GIT_CONFIG_COUNT=2", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + route,
		"GIT_CONFIG_KEY_1=include.path", "GIT_CONFIG_VALUE_1=" + github})
	r := &refusedDirect{port: port}
	r.run = NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t)).(execRunner)
	r.run.log = r.keep(&r.past)
	return r
}

func (r *refusedDirect) keep(lines *[]string) func(string) {
	return func(line string) {
		r.mu.Lock()
		defer r.mu.Unlock()
		*lines = append(*lines, line)
	}
}

func (r *refusedDirect) requireScrubbed(t *testing.T, err error, forms, logged []string) {
	t.Helper()
	if err == nil {
		t.Fatal("the read succeeded, want the direct attempt's refused connection")
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	scrubbed := "127.0.0.1:" + r.port + "/" + strings.Repeat("***/", len(forms))
	if !strings.Contains(err.Error(), "Failed to connect to 127.0.0.1 port "+r.port) || !strings.Contains(err.Error(), scrubbed) || len(r.past) == 0 {
		t.Fatalf("the read failed with %q after the pod runner logged %q; want the direct attempt's refused connection at %s", err, r.past, scrubbed)
	}
	for _, text := range slices.Concat([]string{err.Error()}, logged, r.past) {
		for _, form := range forms {
			if strings.Contains(text, form) {
				t.Fatalf("%q holds the token", text)
			}
		}
	}
}

func TestAClonesFormatReadScrubsTheTokenFromTheDirectAttemptsError(t *testing.T) {
	t.Parallel()
	forms := []string{testInstallationToken, basicCredential(testInstallationToken)}
	r := refuseTheDirectAttemptAt(t, refusingRoute(t, frontHost), forms...)
	source, err := newProvisioningCredential(t.TempDir(), testInstallationToken)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = source.remove() }()
	err = ensureRepoClone(t.Context(), r.run, newTestClock(), filepath.Join(t.TempDir(), "repos", "acme", "widgets"), "https://github.com/acme/widgets", source)
	if err == nil || !strings.Contains(err.Error(), "read the clone origin's object format") {
		t.Fatalf("ensureRepoClone = %v, want the format read's failure", err)
	}
	r.requireScrubbed(t, err, forms, nil)
}

func TestAnIssueCloneScrubsTheTokenFromTheDirectAttemptsError(t *testing.T) {
	t.Parallel()
	forms := []string{testInstallationToken, basicCredential(testInstallationToken)}
	r := refuseTheDirectAttemptAt(t, refusingRoute(t, frontHost), forms...)
	var logged []string
	clock := newTestClock()
	_, err := fillIssueClone(t, r.run, clock, issuePodRemote(t, staticToken(testInstallationToken), "", clock, r.keep(&logged)))
	r.requireScrubbed(t, err, forms, logged)
}

func throughAPlainRoute(t *testing.T, handler http.HandlerFunc, argv ...string) (Result, []string) {
	t.Helper()
	server := httptest.NewServer(handler)
	t.Cleanup(server.Close)
	_, port, err := net.SplitHostPort(strings.TrimPrefix(server.URL, "http://"))
	if err != nil {
		t.Fatal(err)
	}
	route := filepath.Join(t.TempDir(), "routes.gitconfig")
	if err := os.WriteFile(route, []byte("[url \"http://"+frontHost+":"+port+"/\"]\n\tinsteadOf = https://github.com/\n"+
		"[http]\n\tcurloptResolve = "+frontHost+":"+port+":127.0.0.1\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := refuseTheDirectAttemptAt(t, route, "direct")
	result, err := r.run.Run(t.Context(), Command{Argv: argv, Dir: t.TempDir(), Timeout: time.Minute,
		Env: []string{"GIT_ALLOW_PROTOCOL=http:https"}})
	if err != nil {
		t.Fatal(err)
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	return result, slices.Clone(r.past)
}

func TestAPodRunnerRunsOnceWhenTheRoutedHostAnswersWithCurlsWords(t *testing.T) {
	t.Parallel()
	for _, said := range []string{
		"Permission denied.\rFailed to connect to " + frontHost + " port 443 after 1 ms: Couldn't connect to server",
		"Permission denied.\rfatal: unable to access 'https://github.com/acme/widgets/': Failed to connect to " + frontHost + " port 443 after 1 ms: Couldn't connect to server",
	} {
		result, past := throughAPlainRoute(t, func(w http.ResponseWriter, _ *http.Request) {
			http.Error(w, said, http.StatusForbidden)
		}, "git", "ls-remote", "https://github.com/acme/widgets")
		if result.ExitCode == 0 || !strings.Contains(result.Stderr, "remote: "+said+"\n") || !strings.Contains(result.Stderr, "error: 403") {
			t.Fatalf("Run = exit %d, stderr %q; want the routed host's 403, with its message as git prints it", result.ExitCode, result.Stderr)
		}
		if len(past) != 0 {
			t.Fatalf("the pod runner logged %q after the message %q, want no second run past a host that answered", past, said)
		}
	}
}

func packetLine(payload string) string {
	return fmt.Sprintf("%04x%s\n", len(payload)+5, payload)
}

func TestAPodRunnerRunsOnceWhenAServerWritesGitsReportAfterGitsOwn(t *testing.T) {
	t.Parallel()
	access := "fatal: unable to access 'https://github.com/acme/widgets/': "
	refused := access + "Failed to connect to " + frontHost + " port 443 after 1 ms: Couldn't connect to server"
	untrusted := access + "SSL certificate problem: self-signed certificate"
	for _, tc := range []struct {
		name, answer, git, forged string
	}{
		{"a ref list git cannot read", "invalid-ref", "fatal: invalid ls-refs response: invalid-ref", refused},
		{"a server's error", "ERR Negotiation failed.", "fatal: remote error: Negotiation failed.", refused},
		{"a server's error that names a certificate refusal", "ERR Negotiation failed.", "fatal: remote error: Negotiation failed.", untrusted},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			result, past := throughAPlainRoute(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Method == http.MethodGet {
					w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
					_, _ = io.WriteString(w, packetLine("version 2")+packetLine("ls-refs")+packetLine("fetch")+"0000")
					return
				}
				w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
				_, _ = io.WriteString(w, packetLine(tc.answer+"\n"+tc.forged)+"0000")
			}, "git", "ls-remote", "https://github.com/acme/widgets")
			if result.ExitCode != gitFatalExit || !strings.Contains(result.Stderr, tc.git+"\n"+tc.forged+"\n") {
				t.Fatalf("Run = exit %d, stderr %q; want git's %q with the server's line after it", result.ExitCode, result.Stderr, tc.git)
			}
			if len(past) != 0 {
				t.Fatalf("the pod runner logged %q, want no second run on a server's words", past)
			}
			if tc.forged == untrusted && reviewTransportFailure(result) {
				t.Fatal("a review fetch reads the server's certificate words as a transport failure")
			}
		})
	}
}

func TestAPodRunnerRunsOnceWhenAServersSidebandErrorHoldsGitsReport(t *testing.T) {
	t.Parallel()
	forged := "fatal: unable to access 'https://github.com/acme/widgets/': Failed to connect to " + frontHost + " port 443 after 1 ms: Couldn't connect to server"
	tip := strings.Repeat("1", 40)
	result, past := throughAPlainRoute(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet {
			w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
			_, _ = io.WriteString(w, packetLine("# service=git-upload-pack")+"0000"+
				packetLine(tip+" HEAD\x00multi_ack_detailed side-band-64k ofs-delta object-format=sha1")+packetLine(tip+" refs/heads/main")+"0000")
			return
		}
		w.Header().Set("Content-Type", "application/x-git-upload-pack-result")
		_, _ = io.WriteString(w, packetLine("NAK")+packetLine("\x03Permission denied.\n"+forged)+"0000")
	}, "git", "clone", "https://github.com/acme/widgets", "widgets")
	if result.ExitCode == 0 || !strings.Contains(result.Stderr, "remote: Permission denied.\n"+forged+"\n") {
		t.Fatalf("Run = exit %d, stderr %q; want the server's error on git's remote: line and the line after it", result.ExitCode, result.Stderr)
	}
	if len(past) != 0 {
		t.Fatalf("the pod runner logged %q, want no second run on a server's words", past)
	}
}

func TestAPodRunnerHasGitReportATransfersFailureInItsOwnWords(t *testing.T) {
	t.Parallel()
	f := newFakeTransport(t, NewPodRunner, routedPod, "LANG=fr_FR.UTF-8", "LC_ALL=fr_FR.UTF-8")
	result, err := f.run(t, time.Minute, "git", "fetch", "origin")
	if err != nil || result.ExitCode != 0 {
		t.Fatalf("Run = exit %d, stderr %q, %v; want the direct run's success", result.ExitCode, result.Stderr, err)
	}
	if got := f.runs(t); !slices.Equal(got, []string{"routed", "direct"}) {
		t.Fatalf("the fetch ran %q, want once routed and once direct", got)
	}
}

func TestRunPastUnreachedRoutesHasGitReportATransfersFailureInItsOwnWords(t *testing.T) {
	t.Parallel()
	var envs [][]string
	runIn := func(env []string) func(args ...string) (string, error) {
		return func(...string) (string, error) {
			envs = append(envs, env)
			return "", nil
		}
	}
	run := RunPastUnreachedRoutes(func(string) {}, "git", []string{"LC_ALL=fr_FR.UTF-8"}, runIn)
	for _, args := range [][]string{{"/usr/bin/git", "fetch", "origin"}, {"/usr/bin/git", "status"}} {
		if _, err := run(args...); err != nil {
			t.Fatal(err)
		}
	}
	if want := [][]string{{"LC_ALL=C"}, {"LC_ALL=fr_FR.UTF-8"}}; !slices.EqualFunc(envs, want, func(a, b []string) bool { return slices.Equal(a, b) }) {
		t.Fatalf("the fetch and the status ran in %q, want %q", envs, want)
	}
}

func TestAnIncludeIsFoundByThePathGitGivesIt(t *testing.T) {
	t.Parallel()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, "sub", "inner"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(home, "sub", "inner"), filepath.Join(home, "link")); err != nil {
		t.Fatal(err)
	}
	route := filepath.Join(home, "sub", "routes.gitconfig")
	if err := os.WriteFile(route, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, pair, named string
		found             bool
	}{
		{"an absolute pair", route, route, true},
		{"a pair in HOME", "~/sub/routes.gitconfig", route, true},
		{"a pair and a push marker both in HOME", "~/sub/routes.gitconfig", "~/sub/routes.gitconfig", true},
		{"a pair through a link and up, as git reports it", "~/link/../routes.gitconfig", home + "/link/../routes.gitconfig", true},
		{"a pair through a link and up, by the file's own path", "~/link/../routes.gitconfig", route, true},
		{"another file", "~/sub/other.gitconfig", route, false},
	} {
		env := appendGitConfig([]string{"HOME=" + home}, 0, [][2]string{{"include.path", tc.pair}})
		if _, leftOut, err := withoutIncludes(env, []string{tc.named}); err != nil || (len(leftOut) == 1) != tc.found {
			t.Errorf("%s: withoutIncludes left out %q, %v; want the pair %q left out %t for %q", tc.name, leftOut, err, tc.pair, tc.found, tc.named)
		}
	}
}

func TestOnlyGitsOwnReportOfACertificateRefusalIsATransportFailure(t *testing.T) {
	t.Parallel()
	access := "fatal: unable to access 'https://github.com/acme/widgets/': "
	for _, tc := range []struct {
		name, stderr string
		transport    bool
	}{
		{"GnuTLS's untrusted signer", access + "server verification failed: certificate signer not trusted. (CAfile: /etc/ssl/certs/ca-certificates.crt CRLfile: none)\n", true},
		{"GnuTLS's older report", access + "server certificate verification failed. CAfile: /etc/ssl/certs/ca-certificates.crt CRLfile: none\n", true},
		{"GnuTLS's failed verify", access + "server cert verify failed: -48\n", true},
		{"OpenSSL's self-signed certificate", access + "SSL certificate problem: self-signed certificate\n", true},
		{"OpenSSL's name mismatch", access + "SSL: no alternative certificate subject name matches target host name 'github.com'\n", true},
		{"a server's error that names a certificate check", "fatal: remote error: server verification failed while preparing refs\n", false},
		{"a server's message", "remote: SSL certificate problem\nerror: some refs were not updated\n", false},
		{"a server's error whose next line is shaped like git's report", "fatal: remote error: Negotiation failed.\n" + access +
			"SSL certificate problem: self-signed certificate\n", false},
		{"a server's error that quotes curl's words", "fatal: remote error: RPC failed; SSL certificate problem: self-signed certificate\n", false},
		{"git's report after a clone's first line", "Cloning into 'widgets'...\n" + access + "SSL certificate problem: self-signed certificate\n", true},
	} {
		if got := reviewTransportFailure(Result{ExitCode: gitFatalExit, Stderr: tc.stderr}); got != tc.transport {
			t.Errorf("%s: reviewTransportFailure = %t, want %t", tc.name, got, tc.transport)
		}
	}
}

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
	env = merge(env, []string{"no_proxy=127.0.0.1," + frontHost, "NO_PROXY=127.0.0.1," + frontHost, "GIT_SSL_CAINFO=" + ca,
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=include.path", "GIT_CONFIG_VALUE_0=" + route})
	run := NewPodRunner(procgroup.NoReaper, env, testTimeout, testTools(t)).(execRunner)
	run.log = func(line string) {
		c.mu.Lock()
		defer c.mu.Unlock()
		c.past = append(c.past, line)
	}
	c.clone, err = fillIssueClone(t, run, c.clock, issuePodRemote(t, staticToken(testInstallationToken), "", c.clock, func(line string) { t.Log(line) }))
	return c, err
}

func TestAnIssueCloneGoesToGitHubAtOnceWhenItsRouteRefuses(t *testing.T) {
	t.Parallel()
	began := time.Now()
	c, err := cloneIssueThroughRoute(t, func(string) (string, []byte) { return refusingRoute(t, frontHost), nil })
	took := time.Since(began)
	if err != nil {
		t.Fatalf("clone with the route's host refusing: %v (waited %v)", err, c.clock.waits)
	}
	if len(c.clock.waits) != 0 {
		t.Fatalf("the clone waited %v, want no wait for the route's host", c.clock.waits)
	}
	transfers := pastLines(frontHost, "git clone", "git fetch", "git ls-remote", "jj git clone", "jj git fetch")
	if len(c.past) == 0 || slices.ContainsFunc(c.past, func(line string) bool { return !slices.Contains(transfers, line) }) {
		t.Fatalf("the pod runner logged %q, want a line for each transfer it ran again past the route", c.past)
	}
	c.upstream.TokensPresented(t, testInstallationToken)
	head := strings.TrimSpace(runSetup(t, c.repo, "git", "rev-parse", "main"))
	runSetup(t, filepath.Join(c.clone, ".git"), "git", "cat-file", "-e", head+"^{commit}")
	t.Logf("the issue clone went past the refused route to GitHub in %s; the pod runner logged %q", took, c.past)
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
	if got := c.upstream.Requests(); got != 0 {
		t.Fatalf("GitHub received %d requests, want none while the route works", got)
	}
}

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

func TestAReviewFetchGoesToGitHubAtOnceWhenItsRouteRefuses(t *testing.T) {
	t.Parallel()
	f, base, head, remote := routedReview(t)
	github := fixturegit.NewHTTPOrigin(t, remote, f.ws.Repo.String(), testInstallationToken)
	run := routedReviewRunner(t, f, refusingRoute(t, frontHost), writeGitRoute(t, github))
	clock := newTestClock()
	var logged []string
	began := time.Now()

	err := prepareReviewSnapshotsOn(t.Context(), run, clock, func(line string) { logged = append(logged, line) },
		f.ws.Dir, base, head, originWithHelper(GitHubURL(f.ws.Repo), GitHubCredentialHelper))
	took := time.Since(began)
	if err != nil {
		t.Fatalf("prepare with the route's host refusing: %v (logged %q, waited %v)", err, logged, clock.waits)
	}
	if run.fetches != 1 || !slices.Equal(run.past, pastLines(frontHost, "git fetch")) || len(clock.waits) != 0 || len(logged) != 0 {
		t.Fatalf("the preparation ran %d fetches, the pod runner logged %q, and the preparation waited %v and logged %q; "+
			"want one fetch, run again once past the route, and no wait or retry", run.fetches, run.past, clock.waits, logged)
	}
	if got := github.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("GitHub received %d credentials, want the review role's credential alone", len(got))
	}
	if _, err := f.fixture.Try(f.ws.Clone, f.git, "cat-file", "-e", head); err != nil {
		t.Fatalf("the shared clone lacks the head %s after the direct fetch: %v", head, err)
	}
	t.Logf("the review fetch went past the refused route to GitHub; the preparation took %s", took)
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
	if got := github.Requests(); got != 0 {
		t.Fatalf("GitHub received %d requests, want none while the route works", got)
	}
}

func TestAReviewersFetchThroughTheWorkerRouteGoesToGitHubAtOnceWhenItsRouteRefuses(t *testing.T) {
	t.Parallel()
	h := newReviewHistoryFixture(t, 10, 1)
	const branch = "refs/heads/routed-review"
	parent := addReviewOriginCommit(t, h, branch, h.base, "parent", 20)
	head := addReviewOriginCommit(t, h, branch, parent, "head", 21)
	if err := PrepareReviewSnapshots(t.Context(), h.run, h.ws.Dir, h.base, head, h.originRead()); err != nil {
		t.Fatal(err)
	}
	if _, err := h.fixture.Try(h.ws.Clone, h.git, "cat-file", "-e", parent); err == nil {
		t.Fatalf("control: the launch fetched history at %s", parent)
	}
	const served = "renamed/review"
	github := fixturegit.NewHTTPOrigin(t, h.origin, served, testInstallationToken)
	bin := t.TempDir()
	worker := filepath.Join(bin, "legion")
	if err := execfile.Write(worker, []byte("#!/bin/sh\n[ \"$1 $2\" = 'git-credential get' ] || exit 0\n"+
		"printf 'username=x-access-token\\npassword=%s\\n' '"+testInstallationToken+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	env := withPodRoute(t, []string{"PATH=" + bin + ":" + filepath.Dir(h.git) + ":/usr/bin:/bin", ReviewFetchRepoEnv + "=" + served,
		"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1," + frontHost}, refusingRoute(t, frontHost), writeGitRoute(t, github))
	began := time.Now()

	diff, err := readReviewPullDiff(t.Context(), procgroup.NoReaper, h.git, h.ws.Dir, h.base, head, "", worker, env)
	took := time.Since(began)
	if err != nil || diff.From != h.base || !strings.Contains(string(diff.Patch), "+head\n") {
		t.Fatalf("review diff through the worker's route with the route's host refusing = %+v, %v", diff, err)
	}
	if got := github.Presented(); len(got) == 0 || slices.ContainsFunc(got, func(password string) bool { return password != testInstallationToken }) {
		t.Fatalf("GitHub received %d credentials, want the review worker's credential", len(got))
	}
	if took >= fetchBackoff[0] {
		t.Fatalf("the diff took %s, want it read before the first retry's %s wait", took, fetchBackoff[0])
	}
	t.Logf("the worker's review fetch went past the refused route to GitHub; the diff took %s", took)
}

type arrivingClock struct {
	*testClock
	arrive func()
}

func (c *arrivingClock) Sleep(ctx context.Context, d time.Duration) error {
	if arrive := c.arrive; arrive != nil {
		c.arrive = nil
		arrive()
	}
	return c.testClock.Sleep(ctx, d)
}

func refusingOrigin(t *testing.T, status int, body string) (base string, ca string) {
	t.Helper()
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, body, status)
	}))
	t.Cleanup(server.Close)
	ca = filepath.Join(t.TempDir(), "ca.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return server.URL, ca
}

func TestAReviewFetchWithANegotiationTipThatFailsInItsTransportRunsNoTiplessFetch(t *testing.T) {
	t.Parallel()
	refusing := func(t *testing.T, f *reviewFixture, _ string) (*frontFetches, ReviewOrigin) {
		return newFrontFetches(merge(f.fixture.Env, []string{"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1"}), f.git),
			originWithHelper("https://"+testport.Refused(t)+"/"+f.ws.Repo.String(), GitHubCredentialHelper)
	}
	for _, tc := range []struct {
		name    string
		origin  func(t *testing.T, f *reviewFixture, remote string) (*frontFetches, ReviewOrigin)
		arrives bool
		waits   []time.Duration
		failure string
	}{
		{name: "a refused connection", origin: refusing, waits: fetchBackoff, failure: "Failed to connect to 127.0.0.1 port "},
		{name: "a refused connection while another fetch brings the commits", origin: refusing, arrives: true, waits: fetchBackoff},
		{name: "an HTTP status", origin: func(t *testing.T, f *reviewFixture, _ string) (*frontFetches, ReviewOrigin) {
			url, ca := refusingOrigin(t, http.StatusForbidden, "Permission denied.")
			return newFrontFetches(merge(f.fixture.Env, []string{"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1", "GIT_SSL_CAINFO=" + ca}), f.git),
				originWithHelper(url+"/"+f.ws.Repo.String(), GitHubCredentialHelper)
		}, failure: "The requested URL returned error: 403"},
		{name: "the repository GitHub does not find", origin: func(t *testing.T, f *reviewFixture, _ string) (*frontFetches, ReviewOrigin) {
			url, ca := refusingOrigin(t, http.StatusNotFound, "Repository not found.")
			return newFrontFetches(merge(f.fixture.Env, []string{"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1", "GIT_SSL_CAINFO=" + ca, "LC_ALL=C"}), f.git),
				originWithHelper(url+"/"+f.ws.Repo.String(), GitHubCredentialHelper)
		}, failure: "remote: Repository not found."},
		{name: "a credential GitHub refuses", origin: func(t *testing.T, f *reviewFixture, remote string) (*frontFetches, ReviewOrigin) {
			github := fixturegit.NewHTTPOrigin(t, remote, f.ws.Repo.String(), "not-the-review-roles-token")
			env := withPodRoute(t, merge(f.fixture.Env, append(routedTransport(t), "LC_ALL=C")), writeGitRoute(t, github), os.DevNull)
			return newFrontFetches(env, f.git), originWithHelper(GitHubURL(f.ws.Repo), GitHubCredentialHelper)
		}, failure: "Authentication failed"},
		{name: "a certificate the fetch does not trust", origin: func(t *testing.T, f *reviewFixture, _ string) (*frontFetches, ReviewOrigin) {
			url, _ := refusingOrigin(t, http.StatusForbidden, "Permission denied.")
			return newFrontFetches(merge(f.fixture.Env, []string{"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1", "LC_ALL=C"}), f.git),
				originWithHelper(url+"/"+f.ws.Repo.String(), GitHubCredentialHelper)
		}, failure: "certificate"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f, base, head, remote := routedReview(t)
			run, origin := tc.origin(t, f, remote)
			store, err := openReviewPreparation(t.Context(), run, f.ws.Dir, base, head)
			if err != nil {
				t.Fatal(err)
			}
			defer store.close()
			clock := &arrivingClock{testClock: newTestClock()}
			if tc.arrives {
				clock.arrive = func() { f.fixture.Run(f.ws.Clone, f.git, "fetch", remote, "review-head") }
			}
			store.clock, store.log = clock, func(string) {}

			err = store.fetchAbsentCommits(t.Context(), origin, reviewFetch{ids: []string{head}, have: base, depth: 1, deadline: clock.Now().Add(CloneTimeout)})
			if tc.failure == "" && err != nil {
				t.Fatalf("fetch of commits another fetch brought = %v, want nil once the fetch's retries end", err)
			}
			if tc.failure != "" && (err == nil || !strings.Contains(err.Error(), tc.failure)) {
				t.Fatalf("fetch = %v, want its failure %q", err, tc.failure)
			}
			if n := len(tc.waits) + 1; run.withTip != n || run.withoutTip != 0 || !slices.Equal(clock.waits, tc.waits) {
				t.Fatalf("the fetch ran %d times with its negotiation tip and %d without and waited %v; want %d with it, none without and the waits %v",
					run.withTip, run.withoutTip, clock.waits, n, tc.waits)
			}
		})
	}
}

func TestAReviewFetchThatAnotherTrustedOriginAnswersWithA404RunsItsTiplessFetch(t *testing.T) {
	t.Parallel()
	f, base, head, _ := routedReview(t)
	url, ca := refusingOrigin(t, http.StatusNotFound, "404 page not found")
	run := newFrontFetches(merge(f.fixture.Env, []string{"https_proxy=http://127.0.0.1:1", "no_proxy=127.0.0.1", "GIT_SSL_CAINFO=" + ca, "LC_ALL=C"}), f.git)
	store, err := openReviewPreparation(t.Context(), run, f.ws.Dir, base, head)
	if err != nil {
		t.Fatal(err)
	}
	defer store.close()
	clock := &arrivingClock{testClock: newTestClock()}
	store.clock, store.log = clock, func(string) {}

	origin := originWithHelper(url+"/"+f.ws.Repo.String(), GitHubCredentialHelper)
	err = store.fetchAbsentCommits(t.Context(), origin, reviewFetch{ids: []string{head}, have: base, depth: 1, deadline: clock.Now().Add(CloneTimeout)})
	if err == nil || !strings.Contains(err.Error(), "fatal: repository '") {
		t.Fatalf("fetch = %v, want git's report of the 404", err)
	}
	if run.withTip != 1 || run.withoutTip != 1 || len(clock.waits) != 0 {
		t.Fatalf("the fetch ran %d times with its negotiation tip and %d without and waited %v; want once with it, once without and no wait",
			run.withTip, run.withoutTip, clock.waits)
	}
}

type routedStart struct {
	f              *branchFixture
	env            []string
	mu             sync.Mutex
	routed, direct []string
	runIn          func(env []string) func(args ...string) (string, error)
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
	env = append(env, podIncludes(t, route))
	s := &routedStart{f: f, env: env}
	ctx := t.Context()
	s.runIn = func(use []string) func(args ...string) (string, error) {
		calls := &s.routed
		if !slices.Equal(use, env) && !slices.Equal(use, merge(env, []string{"LC_ALL=C"})) {
			calls = &s.direct
		}
		return func(args ...string) (string, error) {
			use := use
			if filepath.Base(args[0]) == "git" && slices.Contains(args, "push") {
				pushed, err := GitPushEnvironment(use)
				if err != nil {
					return "", err
				}
				use = pushed
			}
			s.mu.Lock()
			*calls = append(*calls, strings.Join(args, " "))
			s.mu.Unlock()
			return RunCommand(ctx, procgroup.NoReaper, time.Minute, time.Now(), use, f.ws, nil, args)
		}
	}
	return s
}

func (s *routedStart) prepare(t *testing.T, clock *testClock, logged *[]string) (StartedAt, error) {
	t.Helper()
	log := func(line string) { *logged = append(*logged, line) }
	start := WorkingCopyStart{Branch: nextBranch, Base: "main", MergedHead: s.f.mergedHead,
		Clock: clock, Log: log, Deadline: clock.Now().Add(time.Minute)}
	return start.Prepare(t.Context(), RunPastUnreachedRoutes(log, "git", s.env, s.runIn), nil, "git", s.f.jj, s.f.ws)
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

func TestAStartFetchGoesToGitHubAtOnceWhenItsRouteRefuses(t *testing.T) {
	t.Parallel()
	s := newRoutedStart(t, func(*branchFixture) string { return refusingRoute(t, frontHost) })
	old := s.f.workingCopy()
	tip := s.f.advanceMain()
	clock := newTestClock()
	var logged []string
	began := time.Now()

	started, err := s.prepare(t, clock, &logged)
	took := time.Since(began)
	if err != nil {
		t.Fatalf("Prepare with the route's host refusing: %v (logged %q, waited %v)", err, logged, clock.waits)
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
	if want := pastLines(frontHost, "git ls-remote", "git fetch", "jj git fetch"); !slices.Equal(slices.Sorted(slices.Values(logged)), slices.Sorted(slices.Values(want))) {
		t.Fatalf("Prepare logged %q, want %q: a line for each transfer it ran again past the route, and no retry", logged, want)
	}
	if got := strings.TrimSpace(s.f.git("ls-remote", "origin", "refs/heads/"+nextBranch)); !strings.HasPrefix(got, tip+"\t") {
		t.Fatalf("origin's %s is %q after Prepare, want main's head %s", nextBranch, got, tip)
	}
	t.Logf("the start went past the refused route to GitHub; Prepare took %s", took)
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
