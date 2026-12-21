// packages/envoy/cmd/cipher/gh_test.go
//
// agent-secrets gh, the one step between an agent session's gh and cipher, run as the built binary
// against ghStandIn (gh_standin_test.go), a broker that grants each request at once and releases
// each grant behind the airlock, with a fake gh (newFakeGh) that records how it was run. This file
// holds that harness and the tests of how a call is taken apart and of gh's environment; the held
// grant's tests are gh_held_test.go's, running gh's are gh_process_test.go's, and the two-replica
// proxy's are gh_tunnel_test.go's. Nothing here holds a credential: each placeholder is the
// stand-in's own, and every proxy URL is built from its parts, since the push leak check refuses
// a URL literal that carries a credential.
package main

import (
	"crypto/sha256"
	"encoding/hex"
	"maps"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"golang.org/x/net/http/httpproxy"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/testexec"
)

// ghTestSession is the agent session every call here runs for (OMP_SESSION_ID).
const ghTestSession = "00000000-0000-4000-8000-000000000001"

// ghTestProfiles are the two routed profiles each call here holds one grant of, as
// CIPHER_GH_PROFILES names them on an agent machine, in an order that is not sorted.
var ghTestProfiles = []string{"GITHUB_ROUTED_TEST", "GITHUB_PUBLIC_TEST"}

// ghHeldFileOf is the file the held release of ghTestProfiles is kept in under the key dir for a
// session of enrollment: the sorted names joined by "+", and the first 6 bytes of the
// enrollment's SHA-256, as holdGhGrant names it.
func ghHeldFileOf(enrollment string) string {
	session := sha256.Sum256([]byte(enrollment))
	return "held/GITHUB_PUBLIC_TEST+GITHUB_ROUTED_TEST." + hex.EncodeToString(session[:6]) + ".json"
}

// ghTestHeldFile is that file for the enrollment newKeyDir writes.
var ghTestHeldFile = ghHeldFileOf(testEnrollmentID)

// fakeGh is a gh that records each run of it: a directory under dir per run, holding the run's
// arguments and environment, NUL-separated, and its pid, and the run's directory as one line of
// dir/log, in the order the runs started. It answers `auth token` and `auth git-credential` as gh
// does under GH_TOKEN or GITHUB_TOKEN, printing that token, and runs FAKE_GH_MODE's behaviour
// (fakeGhScript).
type fakeGh struct {
	path, dir string
}

// fakeGhScript is the fake gh. Its modes:
//   - proxyconnect, proxyreset: the first run fails as gh does when the proxy refuses or resets
//     its connection, writing nothing to stdout; a later run prints a repository.
//   - written-then-proxyconnect: as proxyconnect, but the first run writes to stdout first.
//   - other-failure: every run fails with an answer of GitHub's, not a proxy's refusal.
//   - sleep: records that it started, and sleeps on as gh itself, ending as a signal ends it.
//   - leftover-sleep, leftover-write: exits 3 while a child still holds its output open. The
//     latter keeps stderr busy so a signal, not the idle deadline, must end the wait.
//   - trap: records that it started, and on SIGTERM records the signal and exits 7.
//   - git-credential: runs git's credential fill with gh's own helper, `"$GH_PATH" auth
//     git-credential`, as gh does for the git it starts, and git's read of the proxy git sends
//     github.com's requests through, recording each one's output and exit.
//   - git-reads: the git reads gh makes of the checked-out branch, and one git call the jj step's
//     git wrapper passes through, each one's output recorded.
const fakeGhScript = `#!/bin/sh
run=$(mktemp -d "$FAKE_GH_DIR/run.XXXXXX") || exit 99
printf '%s\n' "$$" > "$run/pid"
for arg in "$@"; do printf '%s\0' "$arg"; done > "$run/args"
env -0 > "$run/env"
printf '%s\n' "$run" >> "$FAKE_GH_DIR/log"
n=$(wc -l < "$FAKE_GH_DIR/log")
case "$1 $2" in
'auth token') printf '%s\n' "${GH_TOKEN:-$GITHUB_TOKEN}"; exit 0 ;;
'auth git-credential') cat > /dev/null; printf 'protocol=https\nhost=github.com\nusername=x-access-token\npassword=%s\n' "${GH_TOKEN:-$GITHUB_TOKEN}"; exit 0 ;;
esac
case "$FAKE_GH_MODE" in
proxyconnect|proxyreset)
	if [ "$n" -eq 1 ]; then
		if [ "$FAKE_GH_MODE" = proxyreset ]; then
			echo 'Get "https://api.github.com/repos/acme/a": proxyconnect tcp: read tcp 127.0.0.1:2->127.0.0.1:1: read: connection reset by peer' >&2
		else
			echo 'Get "https://api.github.com/repos/acme/a": proxyconnect tcp: dial tcp 127.0.0.1:1: connect: connection refused' >&2
		fi
		exit 1
	fi
	echo '{"full_name":"acme/a"}' ;;
written-then-proxyconnect)
	if [ "$n" -eq 1 ]; then
		echo partial
		echo 'Get "https://api.github.com/repos/acme/a": proxyconnect tcp: read tcp 127.0.0.1:2->127.0.0.1:1: read: connection reset by peer' >&2
		exit 1
	fi
	echo second ;;
other-failure)
	echo 'HTTP 502: Bad Gateway (https://api.github.com/repos/acme/a)' >&2
	exit 1 ;;
sleep)
	echo started >> "$FAKE_GH_DIR/signals"
	exec sleep 300 ;;
leftover-sleep|leftover-write)
	if [ "$FAKE_GH_MODE" = leftover-sleep ]; then
		sleep 30 &
	else
		(i=0; while [ "$i" -lt 600 ]; do echo still-running >&2; sleep 0.05; i=$((i+1)); done) &
	fi
	printf '%s\n' "$!" > "$FAKE_GH_DIR/leftover"
	echo x
	exit 3 ;;
trap)
	trap 'kill "$child" 2>/dev/null; echo term >> "$FAKE_GH_DIR/signals"; exit 7' TERM
	sleep 300 &
	child=$!
	echo started >> "$FAKE_GH_DIR/signals"
	wait ;;
git-credential)
	printf 'protocol=https\nhost=github.com\n\n' | git -c credential.helper= -c 'credential.helper=!"$GH_PATH" auth git-credential' credential fill > "$FAKE_GH_DIR/git-credential.out" 2> "$FAKE_GH_DIR/git-credential.err"
	echo "$?" > "$FAKE_GH_DIR/git-credential.exit"
	git config --get-urlmatch http.proxy https://github.com/ > "$FAKE_GH_DIR/git-proxy.out" 2> "$FAKE_GH_DIR/git-proxy.err"
	echo "$?" > "$FAKE_GH_DIR/git-proxy.exit" ;;
git-reads)
	for read in 'symbolic-ref HEAD' 'symbolic-ref --short HEAD' 'rev-parse --abbrev-ref HEAD' 'branch --show-current' 'rev-parse --is-inside-work-tree'; do
		printf '%s=%s\n' "$read" "$(git $read 2>&1)" >> "$FAKE_GH_DIR/git-reads"
	done ;;
esac
exit 0
`

func newFakeGh(t *testing.T) *fakeGh {
	t.Helper()
	f := &fakeGh{path: filepath.Join(t.TempDir(), "gh"), dir: t.TempDir()}
	if err := testexec.WriteFile(f.path, []byte(fakeGhScript), 0o755); err != nil {
		t.Fatal(err)
	}
	return f
}

// ghRun is one run of the fake gh.
type ghRun struct {
	args []string
	env  map[string]string
	pid  int
}

// runs is each run of the fake gh so far, in the order they started.
func (f *fakeGh) runs(t *testing.T) []ghRun {
	t.Helper()
	log, err := os.ReadFile(filepath.Join(f.dir, "log"))
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []ghRun
	for dir := range strings.Lines(string(log)) {
		dir = strings.TrimSuffix(dir, "\n")
		args, _ := os.ReadFile(filepath.Join(dir, "args"))
		env, _ := os.ReadFile(filepath.Join(dir, "env"))
		pid, _ := os.ReadFile(filepath.Join(dir, "pid"))
		run := ghRun{env: map[string]string{}}
		if len(args) > 0 {
			run.args = strings.Split(strings.TrimSuffix(string(args), "\x00"), "\x00")
		}
		for entry := range strings.SplitSeq(string(env), "\x00") {
			if key, value, ok := strings.Cut(entry, "="); ok {
				run.env[key] = value
			}
		}
		run.pid, _ = strconv.Atoi(strings.TrimSpace(string(pid)))
		runs = append(runs, run)
	}
	return runs
}

// file is the text the fake gh wrote to name under its directory, "" where it wrote none.
func (f *fakeGh) file(name string) string {
	data, _ := os.ReadFile(filepath.Join(f.dir, name))
	return string(data)
}

// ghStepArgs is `agent-secrets gh` with f as the real gh, ghPath as --gh-path and profiles as
// --profiles where any are given, running gh with words.
func ghStepArgs(f *fakeGh, ghPath string, profiles []string, words ...string) []string {
	args := []string{"gh"}
	if len(profiles) > 0 {
		args = append(args, "--profiles", strings.Join(profiles, ","))
	}
	return append(append(args, "--real-gh", f.path, "--gh-path", ghPath, "--"), words...)
}

// ghStepEnv is the environment every call here adds: the fake gh's directory and mode, the session
// it runs for, and none of the variables a step reads from the machine running the tests, which a
// row sets where it needs one.
func ghStepEnv(f *fakeGh, mode string, extra ...string) []string {
	return append([]string{
		"FAKE_GH_DIR=" + f.dir, "FAKE_GH_MODE=" + mode,
		"OMP_SESSION_ID=" + ghTestSession, "ENVOY_SESSION_ID=", "CLAUDE_CODE_SESSION_ID=", "CODEX_THREAD_ID=",
		"GH_TOKEN=", "GITHUB_TOKEN=", "CIPHER_GH_PROFILES=", "CIPHER_GH_TARGETS=",
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0",
	}, extra...)
}

// ghShellOwn are the variables the comparison below leaves out: those a shell sets for itself,
// which the fake gh's record holds whatever the step gave it, and the step's own depth count,
// which every call adds to the gh it runs and which each test that cares asserts by name
// (requireGhDepth).
var ghShellOwn = map[string]bool{"PWD": true, "OLDPWD": true, "SHLVL": true, "_": true, ghDepthVar: true}

// requireGhDepth fails t unless the run was told it is depth deep.
func requireGhDepth(t *testing.T, run ghRun, depth string) {
	t.Helper()
	if got := run.env[ghDepthVar]; got != depth {
		t.Errorf("gh was told %s=%q, want %q", ghDepthVar, got, depth)
	}
}

// shellName is the shape of a variable's name a shell keeps in the environment it hands on. The
// fake gh, a shell script, records no other: Bazel's test environment exports a bash function as
// BASH_FUNC_rlocation%%, which reaches gh but never the fake gh's record.
var shellName = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// envOf is the environment a process started with env holds: the last entry of each name wins, as
// execve's reading does.
func envOf(env []string) map[string]string {
	held := map[string]string{}
	for _, entry := range env {
		if key, value, ok := strings.Cut(entry, "="); ok {
			held[key] = value
		}
	}
	return held
}

// envChanges is each variable whose value differs between given, the environment the step was
// started with, and got, gh's, or that one of them lacks, as "NAME: given -> got", with "unset"
// for a variable one lacks; the shell's own are left out.
func envChanges(given []string, got map[string]string) []string {
	want := envOf(given)
	var changes []string
	keys := map[string]bool{}
	for key := range want {
		keys[key] = true
	}
	for key := range got {
		keys[key] = true
	}
	for _, key := range slices.Sorted(maps.Keys(keys)) {
		if ghShellOwn[key] || !shellName.MatchString(key) {
			continue
		}
		before, had := want[key]
		after, has := got[key]
		if had == has && before == after {
			continue
		}
		show := func(value string, set bool) string {
			if !set {
				return "unset"
			}
			return strconv.Quote(value)
		}
		changes = append(changes, key+": "+show(before, had)+" -> "+show(after, has))
	}
	return changes
}

// airlockProxyOf is a proxy URL to the stand-in's proxy whose user is user and whose password is
// password.
func airlockProxyOf(user, password string) string {
	return (&url.URL{Scheme: "http", Host: ghTestProxyHost, User: url.UserPassword(user, password)}).String()
}

// invocationShape is the invocation part of a proxy user the step writes: 16 lowercase hex.
var invocationShape = regexp.MustCompile(`^[0-9a-f]{16}$`)

// requireStepProxyUser fails t unless proxy names the stand-in's proxy with password and the user
// the step writes for this session and machine, and answers its invocation part.
func requireStepProxyUser(t *testing.T, proxy, password string) string {
	t.Helper()
	parsed, err := url.Parse(proxy)
	if err != nil || parsed.User == nil {
		t.Fatalf("the proxy %q is no URL with a credential: %v", proxy, err)
	}
	host, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	got, _ := parsed.User.Password()
	parts := strings.Split(parsed.User.Username(), "+")
	if parsed.Host != ghTestProxyHost || got != password || len(parts) != 4 || parts[0] != cipheraddr.AirlockProxyUser ||
		parts[1] != ghTestSession || parts[2] != host || !invocationShape.MatchString(parts[3]) {
		t.Fatalf("the proxy's host is %q, its user %q and its password the right one: %v; want %s, %s+%s+%s+<16 hex> and the grant's placeholder",
			parsed.Host, parsed.User.Username(), got == password, ghTestProxyHost, cipheraddr.AirlockProxyUser, ghTestSession, host)
	}
	return parts[3]
}

// runGhStep runs `agent-secrets gh` with args against broker from keyDir, failing t unless it
// exits want, and answers its stdout and stderr.
func runGhStep(t *testing.T, binary, broker, keyDir string, env []string, want int, args ...string) (string, string) {
	t.Helper()
	stdout, stderr, exit := runAgentSecrets(t, binary, broker, keyDir, env, args...)
	if exit != want {
		t.Fatalf("agent-secrets %q: exit %d, stdout %q, stderr %q; want exit %d", args, exit, stdout, stderr, want)
	}
	return stdout, stderr
}

// TestAuthVerbsRunUntouched: gh's auth verbs run with the caller's environment as it is, with no
// token and no proxy added, and the broker is asked nothing.
func TestAuthVerbsRunUntouched(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, words := range [][]string{{"auth", "token"}, {"auth", "status"}, {"auth", "git-credential", "get"}} {
		gh := newFakeGh(t)
		c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, words...)...)
		if exit := c.end(t); exit != 0 {
			t.Fatalf("%q: exit %d, stderr %q; want 0", words, exit, c.stderr.String())
		}
		runs := gh.runs(t)
		if len(runs) != 1 || !slices.Equal(runs[0].args, words) {
			var args [][]string
			for _, run := range runs {
				args = append(args, run.args)
			}
			t.Fatalf("%q: gh ran with %q; want once with the same words", words, args)
		}
		if changes := envChanges(c.cmd.Env, runs[0].env); len(changes) != 0 {
			t.Errorf("%q: gh's environment differs from the caller's: %q", words, changes)
		}
		requireGhDepth(t, runs[0], "1")
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the auth verbs asked the broker %q, want nothing", calls)
	}
}

// TestCallersPlaceholderIsKept: a caller inside its own agent-secrets run, whose GH_TOKEN is that
// run's placeholder and whose HTTPS_PROXY names the airlock with it as password, keeps its token,
// its grant and its proxy: gh gets the same token and proxy password, with the proxy's user naming
// the session, the machine and the invocation, and nothing else of the environment changes. The
// broker is asked nothing.
func TestCallersPlaceholderIsKept(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "callers-own-run"
	proxy := airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder)
	c := startAgentSecrets(t, binary, broker.URL(), keyDir,
		ghStepEnv(gh, "", "GH_TOKEN="+placeholder, "HTTPS_PROXY="+proxy, "https_proxy="+proxy, "GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.callers", "GIT_CONFIG_VALUE_0=own"),
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", exit, c.stderr.String())
	}
	runs := gh.runs(t)
	if len(runs) != 1 {
		t.Fatalf("gh ran %d times, want once", len(runs))
	}
	env := runs[0].env
	if env["GH_TOKEN"] != placeholder {
		t.Errorf("gh's GH_TOKEN is not the caller's placeholder")
	}
	upper := requireStepProxyUser(t, env["HTTPS_PROXY"], placeholder)
	if lower := requireStepProxyUser(t, env["https_proxy"], placeholder); lower != upper {
		t.Errorf("HTTPS_PROXY's invocation %s and https_proxy's %s differ, want one invocation", upper, lower)
	}
	var others []string
	for _, change := range envChanges(c.cmd.Env, env) {
		if !strings.HasPrefix(change, "HTTPS_PROXY:") && !strings.HasPrefix(change, "https_proxy:") {
			others = append(others, change)
		}
	}
	if len(others) != 0 {
		t.Errorf("gh's environment changed beyond the proxy's user: %q", others)
	}
	requireGhDepth(t, runs[0], "1")
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestCallersRealTokenIsLeftAlone: a caller whose GH_TOKEN is a GitHub token of its own runs gh
// with its environment as it is, and the broker is asked nothing.
func TestCallersRealTokenIsLeftAlone(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	for _, token := range []string{"ghs_callersOwnInstallationToken", "ghp_callersOwnToken", "gho_callersOwnToken", "ghu_callersOwnToken", "github_pat_callersOwnToken"} {
		gh := newFakeGh(t)
		c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "GH_TOKEN="+token), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
		if exit := c.end(t); exit != 0 {
			t.Fatalf("%s…: exit %d, stderr %q; want 0", token[:4], exit, c.stderr.String())
		}
		runs := gh.runs(t)
		if len(runs) != 1 {
			t.Fatalf("%s…: gh ran %d times, want once", token[:4], len(runs))
		}
		if changes := envChanges(c.cmd.Env, runs[0].env); len(changes) != 0 {
			t.Errorf("%s…: gh's environment differs from the caller's: %q", token[:4], changes)
		}
		requireGhDepth(t, runs[0], "1")
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestCallersGitHubTokenIsKept: a caller whose GITHUB_TOKEN is a GitHub token of its own, with no
// GH_TOKEN, runs gh with that token and its environment as it is, and the broker is asked nothing.
func TestCallersGitHubTokenIsKept(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	const token = "ghs_callersOwnGitHubToken"
	c := startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "GITHUB_TOKEN="+token), ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "auth", "token")...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", exit, c.stderr.String())
	}
	if got := c.stdout.String(); got != token+"\n" {
		t.Errorf("gh auth token printed %d bytes, want the caller's GITHUB_TOKEN", len(got))
	}
	gh2 := newFakeGh(t)
	c = startAgentSecrets(t, binary, broker.URL(), keyDir, ghStepEnv(gh2, "", "GITHUB_TOKEN="+token), ghStepArgs(gh2, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if exit := c.end(t); exit != 0 {
		t.Fatalf("exit %d, stderr %q; want 0", exit, c.stderr.String())
	}
	runs := gh2.runs(t)
	if len(runs) != 1 || runs[0].env["GITHUB_TOKEN"] != token {
		t.Fatalf("gh ran %d times, the first with the caller's GITHUB_TOKEN: %v; want once, with it", len(runs), len(runs) > 0 && runs[0].env["GITHUB_TOKEN"] == token)
	}
	if changes := envChanges(c.cmd.Env, runs[0].env); len(changes) != 0 {
		t.Errorf("gh's environment differs from the caller's: %q", changes)
	}
	requireGhDepth(t, runs[0], "1")
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestCallersUnknownTokenIsRefused: a GH_TOKEN or GITHUB_TOKEN that is neither the placeholder of
// the airlock proxy HTTPS_PROXY names nor a token of GitHub's shape says no identity the step can
// run gh as, so the step refuses it by its variable's name, exit 2, runs no gh and asks the broker
// nothing: a placeholder with no airlock proxy, one beside another grant's proxy, and a word of no
// shape at all.
func TestCallersUnknownTokenIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "callers-own-run"
	for _, row := range []struct {
		name, variable string
		env            []string
	}{
		{"a placeholder with no airlock proxy", ghTokenVar, []string{ghTokenVar + "=" + placeholder}},
		{"a placeholder beside another grant's proxy", ghTokenVar, []string{ghTokenVar + "=" + placeholder, "HTTPS_PROXY=" + airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder+"-other")}},
		{"a word of no token's shape", "GITHUB_TOKEN", []string{"GITHUB_TOKEN" + "=" + "not-a-token"}},
	} {
		gh := newFakeGh(t)
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", row.env...), exitUsageError, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
		if !strings.Contains(stderr, "agent-secrets gh: "+row.variable+" holds neither") || strings.Contains(stderr, placeholder) {
			t.Errorf("%s: stderr %q; want the refusal naming %s, and never the token", row.name, stderr, row.variable)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("%s: gh ran %d times, want never", row.name, len(runs))
		}
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}
}

// TestGhStartedGitNeverSendsThePlaceholder: git that gh starts asks its credential of gh's own
// helper, `"$GH_PATH" auth git-credential get`, with gh's environment, whose GH_TOKEN is the
// step's placeholder and whose HTTPS_PROXY names the airlock with it. Where --gh-path leads back
// to the step, the step answers quit=1 and exits non-zero, so git gets no password and the real
// gh is never asked. The control: the same helper call with a token of the caller's own is run.
func TestGhStartedGitNeverSendsThePlaceholder(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	shim := filepath.Join(t.TempDir(), "gh-shim")
	script := "#!/bin/sh\nexec " + shellword.Word(binary) + " gh --real-gh " + shellword.Word(gh.path) + ` --gh-path "$0" -- "$@"` + "\n"
	if err := testexec.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "git-credential"), 0, ghStepArgs(gh, shim, ghTestProfiles, "repo", "clone", "acme/a")...)
	if out := gh.file("git-credential.out"); strings.Contains(out, "password=") || gh.file("git-credential.exit") == "0\n" {
		t.Errorf("git's credential fill exited %q and printed a password: %v; want a failure and no password", gh.file("git-credential.exit"), strings.Contains(out, "password="))
	}
	if runs := gh.runs(t); len(runs) != 1 {
		t.Errorf("the real gh ran %d times, want once: the git-credential call must not reach it", len(runs))
	}

	// The control: a token of the caller's own is no placeholder, and its helper call runs.
	control := newFakeGh(t)
	stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(control, "", ghTokenVar+"="+callersOwnToken), 0,
		ghStepArgs(control, shim, nil, "auth", "git-credential", "get")...)
	if !strings.Contains(stdout, "password="+callersOwnToken) {
		t.Errorf("the helper call under the caller's own token printed %q, want its password line", stdout)
	}
}

// TestGitCredentialAnswersNoPlaceholderWhateverTheProxy: `gh auth git-credential get` under a
// GH_TOKEN or GITHUB_TOKEN in the broker's placeholder shape answers quit=1 and exits 1 also where
// no airlock proxy is set, or another grant's is: git would send that placeholder, a grant's proxy
// password, to github.com. The real gh is never run.
func TestGitCredentialAnswersNoPlaceholderWhateverTheProxy(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "some-grant-of-another-run"
	for name, env := range map[string][]string{
		"no proxy":            {ghTokenVar + "=" + placeholder},
		"another grant proxy": {ghTokenVar + "=" + placeholder, "HTTPS_PROXY=" + airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder+"-other")},
		"GITHUB_TOKEN":        {"GITHUB_TOKEN" + "=" + placeholder},
	} {
		gh := newFakeGh(t)
		stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", env...), 1, ghStepArgs(gh, "/invented/gh-shim", nil, "auth", "git-credential", "get")...)
		if stdout != "quit=1\n" {
			t.Errorf("%s: the helper call printed %q, want quit=1 alone", name, stdout)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("%s: the real gh ran %d times, want never", name, len(runs))
		}
	}
}

// ghTokenVar and callersOwnToken are a caller's own GitHub token and the variable it sets it in,
// written apart: the push leak check reads a token variable's assignment written whole as a
// credential.
const (
	ghTokenVar      = "GH_TOKEN"
	callersOwnToken = "ghs_callersOwn"
)

// TestAuthTokenUnderACallersGrantPrintsItsPlaceholder: `gh auth token` inside an explicit
// agent-secrets run prints that run's placeholder and exits 0: its caller already holds it.
func TestAuthTokenUnderACallersGrantPrintsItsPlaceholder(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	const placeholder = cipheraddr.PlaceholderPrefix + "callers-run-for-curl"
	proxy := airlockProxyOf(cipheraddr.AirlockProxyUser, placeholder)
	stdout, _ := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "GH_TOKEN="+placeholder, "HTTPS_PROXY="+proxy, "https_proxy="+proxy), 0,
		ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "auth", "token")...)
	if stdout != placeholder+"\n" {
		t.Errorf("gh auth token printed %d bytes, want the run's placeholder", len(stdout))
	}
}

// TestGhPathThatIsTheRealGhIsRefused: a --gh-path that is the real gh, by the same path or by a
// link to it, is refused (exit 2) and nothing runs: git that gh starts asks --gh-path for its
// credential, and the real gh would answer this call's placeholder, which git sends to github.com.
// The control: a --gh-path that is another file runs.
func TestGhPathThatIsTheRealGhIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	link := filepath.Join(t.TempDir(), "gh")
	if err := os.Symlink(gh.path, link); err != nil {
		t.Fatal(err)
	}
	for _, ghPath := range []string{gh.path, link} {
		_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), exitUsageError, ghStepArgs(gh, ghPath, ghTestProfiles, "api", "repos/acme/a")...)
		if !strings.Contains(stderr, "--gh-path and --real-gh name one file") {
			t.Errorf("--gh-path %q: stderr %q; want the refusal of one file as both", ghPath, stderr)
		}
		if runs := gh.runs(t); len(runs) != 0 {
			t.Errorf("--gh-path %q: gh ran %d times, want never", ghPath, len(runs))
		}
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if runs := gh.runs(t); len(runs) != 1 {
		t.Errorf("under a --gh-path of its own gh ran %d times, want once", len(runs))
	}
}

// TestAStepThatKeepsReEnteringIsRefused: each call tells the gh it runs how deep it is
// (CIPHER_GH_DEPTH), and a call already 8 deep is refused (exit 2) with nothing run and nothing
// asked: a --real-gh that runs the machine's gh again re-enters the step without end. The
// control: one step below that runs, and gh is told the next depth.
func TestAStepThatKeepsReEnteringIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "CIPHER_GH_DEPTH=8"), exitUsageError, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	if !strings.Contains(stderr, "steps deep") || len(gh.runs(t)) != 0 {
		t.Errorf("at depth 8: stderr %q, gh ran %d times; want the refusal and no run", stderr, len(gh.runs(t)))
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the refused call asked the broker %q, want nothing", calls)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "CIPHER_GH_DEPTH=7"), 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	runs := gh.runs(t)
	if len(runs) != 1 || runs[0].env["CIPHER_GH_DEPTH"] != "8" {
		t.Errorf("at depth 7: gh ran %d times, told depth %q; want once, told 8", len(runs), runs[0].env["CIPHER_GH_DEPTH"])
	}
}

// TestRealGhThatIsTheShimIsRefused: a --real-gh whose first 512 bytes hold the gh shim's marker is
// refused, and nothing runs and nothing is asked; the control, the marker past byte 512, runs.
func TestRealGhThatIsTheShimIsRefused(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	dir := t.TempDir()
	ran := filepath.Join(dir, "ran")
	shim := filepath.Join(dir, "shim-gh")
	if err := testexec.WriteFile(shim, []byte("#!/bin/sh\n# knives-gh-shim\ntouch "+shellword.Word(ran)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args := ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")
	realGh := slices.Index(args, "--real-gh") + 1
	args[realGh] = shim
	_, stderr := runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), exitUsageError, args...)
	if _, err := os.Stat(ran); err == nil || !strings.Contains(stderr, "knives-gh-shim") {
		t.Errorf("the shim ran: %v, and the refusal named the marker: %v; want no run and the marker named", err == nil, strings.Contains(stderr, "knives-gh-shim"))
	}
	if _, calls := broker.recorded(); len(calls) != 0 {
		t.Errorf("the step asked the broker %q, want nothing", calls)
	}

	// A bare --real-gh is the first gh on PATH, which on an agent machine is the shim itself.
	onPath := t.TempDir()
	if err := os.Symlink(shim, filepath.Join(onPath, "gh")); err != nil {
		t.Fatal(err)
	}
	args[realGh] = "gh"
	_, stderr = runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "", "PATH="+onPath+":"+os.Getenv("PATH")), exitUsageError, args...)
	if _, err := os.Stat(ran); err == nil || !strings.Contains(stderr, "knives-gh-shim") {
		t.Errorf("--real-gh gh with the shim first on PATH: the shim ran: %v, and the refusal named the marker: %v; want no run and the marker named", err == nil, strings.Contains(stderr, "knives-gh-shim"))
	}

	late := filepath.Join(dir, "late-gh")
	if err := testexec.WriteFile(late, []byte("#!/bin/sh\n# "+strings.Repeat("x", 520)+"\n# knives-gh-shim\ntouch "+shellword.Word(ran)+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	args[realGh] = late
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, ""), 0, args...)
	if _, err := os.Stat(ran); err != nil {
		t.Errorf("a gh whose marker is past its first 512 bytes did not run: %v", err)
	}
}

// TestGhEnvironment: gh runs with the grant's placeholder as GH_TOKEN; the airlock as HTTPS_PROXY,
// its user naming the session, this machine and an invocation of 16 hex that differs per call;
// SSL_CERT_FILE a bundle that exists; GH_PATH the --gh-path; no GITHUB_TOKEN, GH_ENTERPRISE_TOKEN,
// GH_HOST or ALL_PROXY; a NO_PROXY with no github.com entry, under which Go's proxy choice sends
// api.github.com and uploads.github.com to the airlock and codeload.github.com direct; and git's
// pairs as the caller gave them, with github.com's proxy set empty at the next index.
func TestGhEnvironment(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	env := ghStepEnv(gh, "", "GH_ENTERPRISE_TOKEN"+"="+"enterprise-callers", "GH_HOST=ghes.example", "ALL_PROXY=socks5://127.0.0.1:1", "all_proxy=socks5://127.0.0.1:2",
		"NO_PROXY=github.com,.github.com,intranet.example", "no_proxy=github.com,.github.com,intranet.example",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=core.callers", "GIT_CONFIG_VALUE_0=own")
	for range 2 {
		runGhStep(t, binary, broker.URL(), keyDir, env, 0, ghStepArgs(gh, "/invented/gh-shim", ghTestProfiles, "api", "repos/acme/a")...)
	}
	runs := gh.runs(t)
	if len(runs) != 2 {
		t.Fatalf("gh ran %d times, want twice", len(runs))
	}
	placeholder := broker.passwordOf(t, "grant-1")
	var invocations []string
	for i, run := range runs {
		e := run.env
		if e["GH_TOKEN"] != placeholder {
			t.Errorf("run %d: GH_TOKEN is not the grant's placeholder", i+1)
		}
		invocation := requireStepProxyUser(t, e["HTTPS_PROXY"], placeholder)
		if e["https_proxy"] != e["HTTPS_PROXY"] {
			t.Errorf("run %d: https_proxy differs from HTTPS_PROXY", i+1)
		}
		invocations = append(invocations, invocation)
		if info, err := os.Stat(e["SSL_CERT_FILE"]); err != nil || !info.Mode().IsRegular() {
			t.Errorf("run %d: SSL_CERT_FILE %q: %v; want a bundle that exists", i+1, e["SSL_CERT_FILE"], err)
		}
		if e["GH_PATH"] != "/invented/gh-shim" {
			t.Errorf("run %d: GH_PATH %q, want the --gh-path", i+1, e["GH_PATH"])
		}
		for _, gone := range []string{"GITHUB_TOKEN", "GH_ENTERPRISE_TOKEN", "GH_HOST", "ALL_PROXY", "all_proxy"} {
			if value, set := e[gone]; set {
				t.Errorf("run %d: %s is set (%d bytes), want it unset", i+1, gone, len(value))
			}
		}
		for _, entry := range strings.Split(e["NO_PROXY"], ",") {
			if strings.EqualFold(strings.TrimPrefix(entry, "."), "github.com") {
				t.Errorf("run %d: NO_PROXY %q holds %q, which takes api.github.com past the airlock", i+1, e["NO_PROXY"], entry)
			}
		}
		if e["no_proxy"] != e["NO_PROXY"] || !slices.Contains(strings.Split(e["NO_PROXY"], ","), "intranet.example") {
			t.Errorf("run %d: NO_PROXY %q and no_proxy %q; want one list that keeps the caller's other entries", i+1, e["NO_PROXY"], e["no_proxy"])
		}
		choose := (&httpproxy.Config{HTTPSProxy: e["HTTPS_PROXY"], NoProxy: e["NO_PROXY"]}).ProxyFunc()
		for host, proxied := range map[string]bool{"api.github.com": true, "uploads.github.com": true, "codeload.github.com": false, "objects.githubusercontent.com": false} {
			through, err := choose(&url.URL{Scheme: "https", Host: host, Path: "/"})
			if err != nil || (through != nil) != proxied || (through != nil && through.Host != ghTestProxyHost) {
				t.Errorf("run %d: Go sends https://%s/ through %v (%v), want the airlock: %v", i+1, host, through, err, proxied)
			}
		}
		if e["GIT_CONFIG_COUNT"] != "2" || e["GIT_CONFIG_KEY_0"] != "core.callers" || e["GIT_CONFIG_VALUE_0"] != "own" ||
			e["GIT_CONFIG_KEY_1"] != "http.https://github.com/.proxy" || e["GIT_CONFIG_VALUE_1"] != "" {
			t.Errorf("run %d: git's pairs: count %q, 0 %q=%q, 1 %q=%q; want the caller's pair kept and github.com's proxy empty at 1",
				i+1, e["GIT_CONFIG_COUNT"], e["GIT_CONFIG_KEY_0"], e["GIT_CONFIG_VALUE_0"], e["GIT_CONFIG_KEY_1"], e["GIT_CONFIG_VALUE_1"])
		}
	}
	if invocations[0] == invocations[1] {
		t.Errorf("both calls named invocation %s, want one each", invocations[0])
	}
}

// TestGhStartedGitUsesTheShimsHelper: git that gh starts asks its credential of the --gh-path
// helper, which answers it, and git's own proxy setting for github.com is empty under gh's
// environment, so git reaches github.com directly with the helper's token.
func TestGhStartedGitUsesTheShimsHelper(t *testing.T) {
	t.Parallel()
	binary, broker, keyDir, gh := buildAgentSecrets(t), newGhStandIn(t), newKeyDir(t), newFakeGh(t)
	shim := filepath.Join(t.TempDir(), "gh-shim")
	script := "#!/bin/sh\necho \"$*\" >> \"$FAKE_GH_DIR/shim-asked\"\ncat > /dev/null\nprintf 'username=x-access-token\\npassword=from-the-shims-helper\\n'\n"
	if err := testexec.WriteFile(shim, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	runGhStep(t, binary, broker.URL(), keyDir, ghStepEnv(gh, "git-credential"), 0, ghStepArgs(gh, shim, ghTestProfiles, "repo", "clone", "acme/a")...)
	if asked := gh.file("shim-asked"); asked != "auth git-credential get\n" {
		t.Errorf("the shim was asked %q, want `auth git-credential get` once", asked)
	}
	if out := gh.file("git-credential.out"); !strings.Contains(out, "password=from-the-shims-helper\n") {
		t.Errorf("git's credential fill printed %q (exit %q), want the shim's password", out, gh.file("git-credential.exit"))
	}
	if exit, out := gh.file("git-proxy.exit"), gh.file("git-proxy.out"); exit != "0\n" || out != "\n" {
		t.Errorf("git config --get-urlmatch http.proxy https://github.com/ exited %q and printed %q (%q); want 0 and an empty value", exit, out, gh.file("git-proxy.err"))
	}
}
