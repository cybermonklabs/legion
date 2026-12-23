package main

import (
	"archive/tar"
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/repocache"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testport"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const winitRepo = "acme/widgets"

// provisionToken is the provisioning token the issue volume's token file holds (newIssueVolume).
// holdsNoToken seeks it under the volume and fails first when the file holds another, and the tests
// that follow where the token went compare with it.
const provisionToken = "ghs_test"

// winitHelper is the credential helper every provisioned clone gets; a test function's local
// `workspace` path shadows the package where the clone is checked.
const winitHelper = workspace.GitHubCredentialHelper

// fakeJJ is the jj first on the issue volume's PATH. It records every invocation with a leading
// space, without the runner's --config pin, and runs the real jj with that pin and with
// WINIT_GIT_STARTER=jj, which each git that jj starts records (fakeGit). With WINIT_CUT_CHECKOUT
// set, `jj sparse reset` runs that stand-in script instead of the real jj, to simulate a checkout
// that was cut short. With WINIT_FAIL_FSMONITOR set, the jj that sets the file monitor writes it
// to stderr and exits 1 instead. Both variables are empty for every other case.
const fakeJJ = `#!/bin/sh
pin=
case "$1" in --config=*) pin=$1; shift ;; esac
printf ' %s\n' "$*" >> "$WINIT_JJ_LOG"
if [ -n "$WINIT_CUT_CHECKOUT" ] && [ "$1 $2" = "sparse reset" ]; then
	exec "$WINIT_CUT_CHECKOUT" "$@"
fi
if [ -n "$WINIT_FAIL_FSMONITOR" ] && [ "$1 $2 $3 $4" = "config set --repo fsmonitor.backend" ]; then
	printf '%s\n' "$WINIT_FAIL_FSMONITOR" >&2
	exit 1
fi
PATH="${PATH#*:}" WINIT_GIT_STARTER=jj exec "$WINIT_REAL_JJ" ${pin:+"$pin"} "$@"
`

// fakeGit maps GitHub to the fixture remote while recording the one-shot provisioning credential:
// a fetch from github.com/acme/widgets into a repository — an issue pod's fill's, or the repository
// cache's first fill's and refresh's — and a read of its HEAD (`ls-remote --symref`) each reach the
// local bare remote instead, whose file transport joins the https the runner allows, after
// appending the token file's path and what it held to WINIT_CREDENTIAL_LOG. A fetch first sleeps
// WINIT_FETCH_SLEEP seconds when that is set. With WINIT_FETCH_FAILURES set (failFetches), a fetch
// then counts itself in that directory's `attempts`, and an attempt whose number names a file there
// fails as git does: it writes the file to stderr with @TOKEN@ replaced by the token it was handed,
// and exits with the status the directory's `status` file holds. Every other invocation, a fetch
// from a git cache among them, is the real git's. With WINIT_GIT_CONFIG_LOG set, every invocation
// first appends one line to that file, in
// one write: who started it (WINIT_GIT_STARTER, "jj" for fakeJJ's children, else workspace-init),
// GIT_CONFIG_COUNT, each GIT_CONFIG_KEY_<i>=GIT_CONFIG_VALUE_<i> pair in order, and its argv,
// separated by tabs (gitConfigCalls). jj's own git children reach this git too: the runner hands jj
// --config=git.executable-path=<this git>, and fakeJJ passes that flag on.
const fakeGit = `#!/bin/sh
if [ -n "$WINIT_GIT_CONFIG_LOG" ]; then
	tab=$(printf '\t')
	line="${WINIT_GIT_STARTER:-workspace-init}$tab${GIT_CONFIG_COUNT-unset}"
	i=0
	while [ "$i" -lt "${GIT_CONFIG_COUNT:-0}" ]; do
		eval "line=\"\$line\$tab\${GIT_CONFIG_KEY_$i-}=\${GIT_CONFIG_VALUE_$i-}\""
		i=$((i + 1))
	done
	printf '%s\t%s\n' "$line" "$*" >> "$WINIT_GIT_CONFIG_LOG"
fi
while [ "$1" = "-c" ]; do
	shift 2
done
github=
for arg in "$@"; do
	[ "$arg" != https://github.com/acme/widgets ] || github=1
done
if [ "$2" = fetch ] && [ -n "$github" ]; then
	printf '%s %s\n' "$LEGION_PROVISIONING_TOKEN_FILE" "$(cat "$LEGION_PROVISIONING_TOKEN_FILE")" >> "$WINIT_CREDENTIAL_LOG"
	if [ -n "$WINIT_FETCH_SLEEP" ]; then
		sleep "$WINIT_FETCH_SLEEP"
	fi
	if [ -n "$WINIT_FETCH_FAILURES" ]; then
		attempt=$(( $(cat "$WINIT_FETCH_FAILURES/attempts" 2>/dev/null || echo 0) + 1 ))
		echo "$attempt" > "$WINIT_FETCH_FAILURES/attempts"
		if [ -f "$WINIT_FETCH_FAILURES/$attempt" ]; then
			sed "s/@TOKEN@/$(cat "$LEGION_PROVISIONING_TOKEN_FILE")/g" "$WINIT_FETCH_FAILURES/$attempt" >&2
			exit "$(cat "$WINIT_FETCH_FAILURES/status")"
		fi
	fi
	first="$1"
	shift 2
	while [ "$1" = "--no-tags" ] || [ "$1" = "--prune" ] || [ "$1" = "--quiet" ]; do
		shift
	done
	shift
	GIT_ALLOW_PROTOCOL="$GIT_ALLOW_PROTOCOL:file" exec "$WINIT_REAL_GIT" "$first" fetch --no-tags --prune --quiet "$WINIT_REMOTE" "$@"
fi
if [ "$2 $3 $4 $5" = "ls-remote --symref https://github.com/acme/widgets HEAD" ]; then
	printf '%s %s\n' "$LEGION_PROVISIONING_TOKEN_FILE" "$(cat "$LEGION_PROVISIONING_TOKEN_FILE")" >> "$WINIT_CREDENTIAL_LOG"
	first="$1"
	shift 5
	GIT_ALLOW_PROTOCOL="$GIT_ALLOW_PROTOCOL:file" exec "$WINIT_REAL_GIT" "$first" ls-remote --symref "$WINIT_REMOTE" HEAD "$@"
fi
exec "$WINIT_REAL_GIT" "$@"
`

// fakeCodegraph is a recording `codegraph` stub first on the issue volume's PATH: it never does
// anything but log its own argv, so workspace-init calling it at all is the regression this
// guards, caught at once rather than by a timeout. Every real codegraph invocation runs with
// codegraphEnvironment()'s minimal environment (PATH/HOME/TMPDIR/DO_NOT_TRACK only), so the log
// path can't come from the test's own environment the way the jj/git stubs' do: it is derived
// from the stub's own invocation path ($0 is "<dir>/bin/codegraph"; stripping "/bin/codegraph"
// leaves "<dir>", matching v.codegraphLog).
const fakeCodegraph = `#!/bin/sh
printf '%s\n' "$*" >> "${0%/bin/codegraph}/codegraph.log"
`

// issueVolume is one issue pod's volume and environment: a PATH whose git maps fixture GitHub to
// a local bare remote, its mounted provisioning token, a private TMPDIR for one-shot credentials,
// and an empty Jujutsu config home. env is the environment each run of the command reads over
// proc's (process); proc is the rest of what a run inside this test process reads instead of the
// process's own (workspaceProcess: the clock, the fill's bound, the runner), which a test sets on
// it. A run takes them from the volume, never from the process, so the tests that run the command
// run beside each other.
type issueVolume struct {
	root, token, jjLog, credentialLog, codegraphLog, realJJ, tmp, bin string
	defaultBranch                                                     string
	env                                                               map[string]string
	proc                                                              workspaceProcess
}

func newIssueVolume(t *testing.T) *issueVolume {
	t.Helper()
	realJJ := fixturegit.CompiledJJ(t)
	realGit, err := exec.LookPath("git")
	if err != nil {
		t.Fatalf("workspace-init's tests drive a real git: %v", err)
	}
	dir := t.TempDir()
	bin := filepath.Join(dir, "bin")
	tmp := filepath.Join(dir, "tmp")
	for _, made := range []string{bin, tmp} {
		if err := os.Mkdir(made, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	for name, script := range map[string]string{"jj": fakeJJ, "git": fakeGit, "codegraph": fakeCodegraph} {
		if err := execfile.Write(filepath.Join(bin, name), []byte(script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	token := filepath.Join(dir, "provision-token")
	if err := os.WriteFile(token, []byte(provisionToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(dir, "legion")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	v := &issueVolume{
		root: root, token: token, jjLog: filepath.Join(dir, "jj.log"),
		credentialLog: filepath.Join(dir, "credential.log"), codegraphLog: filepath.Join(dir, "codegraph.log"),
		realJJ: realJJ, tmp: tmp, bin: bin, defaultBranch: "main", proc: processWorkspace(),
	}
	// The standard logger stays the process's own: the tests beside this one write it too.
	v.proc.standardLog = false
	v.env = map[string]string{
		"PATH":                 bin + string(filepath.ListSeparator) + os.Getenv("PATH"),
		"TMPDIR":               tmp,
		"WINIT_REAL_JJ":        realJJ,
		"WINIT_REAL_GIT":       realGit,
		"WINIT_REMOTE":         filepath.Join(dir, "no-remote.git"),
		"WINIT_JJ_LOG":         v.jjLog,
		"WINIT_CREDENTIAL_LOG": v.credentialLog,
		"WINIT_FETCH_FAILURES": "",
		"WINIT_FETCH_SLEEP":    "",
		"WINIT_CUT_CHECKOUT":   "",
		"WINIT_FAIL_FSMONITOR": "",
		"WINIT_GIT_CONFIG_LOG": "",
		"WINIT_GIT_STARTER":    "",
		// A socket nothing serves: a case that provisions one volume twice keeps its config home, so
		// the second provision's jj reads the file monitor the first one set, and with no socket
		// named jj's watchman client would start the machine's own watchman, or reach it.
		"WATCHMAN_SOCK":   filepath.Join(dir, "no-watchman.sock"),
		"JJ_USER":         "Legion test",
		"JJ_EMAIL":        "legion-test@example.invalid",
		"XDG_CONFIG_HOME": filepath.Join(dir, "config"),
		"JJ_CONFIG":       filepath.Join(dir, "no-user-config.toml"),
	}
	return v
}

// failFetches has the volume's git fail its first fetches from github.com/acme/widgets, one per
// entry of stderr, in order, each exiting status (fakeGit), and returns the file that counts every
// fetch attempt.
func (v *issueVolume) failFetches(t *testing.T, status int, stderr ...string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "status"), []byte(strconv.Itoa(status)), 0o600); err != nil {
		t.Fatal(err)
	}
	for attempt, text := range stderr {
		if err := os.WriteFile(filepath.Join(dir, strconv.Itoa(attempt+1)), []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	v.env["WINIT_FETCH_FAILURES"] = dir
	return filepath.Join(dir, "attempts")
}

// fetchAttempts is how many fetches from github.com/acme/widgets the volume's git counted in
// attempts, the file failFetches returned.
func fetchAttempts(t *testing.T, attempts string) int {
	t.Helper()
	body, err := os.ReadFile(attempts)
	if err != nil {
		t.Fatalf("git ran no fetch from GitHub: %v", err)
	}
	count, err := strconv.Atoi(strings.TrimSpace(string(body)))
	if err != nil {
		t.Fatal(err)
	}
	return count
}

func printedBytes(t *testing.T, value string) int64 {
	t.Helper()
	if !regexp.MustCompile(`^[0-9]{1,3}(,[0-9]{3})*$`).MatchString(value) {
		t.Fatalf("%q is not a grouped byte count", value)
	}
	n, err := strconv.ParseInt(strings.ReplaceAll(value, ",", ""), 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return n
}

// narrowedCacheTarServer serves the default-branch-only tar a current repository cache publishes.
func (v *issueVolume) narrowedCacheTarServer(t *testing.T) (string, int) {
	return v.cacheTarServer(t, cacheFault{})
}

// cacheFault is what a test's repository cache does wrong, nothing when it is zero.
// afterFirstHealth runs as the first /healthz is asked, which answers ready without
// defaultBranchOnly, as an earlier release's cache does. notReady answers every /healthz 503, as a
// cache with no clone yet does. damagedPack flips one byte in the middle of the tar's pack, so the
// pack fails its checksum. fullPack puts a symbolic link to /dev/full at the path of the tar's pack
// in the git directory of the clone provision is filling, once the /tar request's token is checked
// and before the tar streams: the open of the pack follows the link, so the write of the pack to
// the volume fails inside its copy.
type cacheFault struct {
	afterFirstHealth                func()
	notReady, damagedPack, fullPack bool
}

// cacheTarServer serves, as the repository cache's GET /healthz and GET /tar, a ready cache of the
// volume's remote's default branch, with fault, and returns its address and the tar's length. Any
// other path, /packs among them, is the mux's plain 404 naming no repository, as a cache with no
// bucket answers it.
func (v *issueVolume) cacheTarServer(t *testing.T, fault cacheFault) (string, int) {
	t.Helper()
	cache := filepath.Join(t.TempDir(), "widgets.git")
	if output, err := v.runner(t).Try(filepath.Dir(cache), v.env["WINIT_REAL_GIT"], "clone", "--bare", "--single-branch", "--no-tags", "--quiet", "--no-local", v.env["WINIT_REMOTE"], cache); err != nil {
		t.Fatalf("clone cache: %v\n%s", err, output)
	}
	pack := ""
	var stream bytes.Buffer
	archive := tar.NewWriter(&stream)
	err := filepath.WalkDir(cache, func(path string, entry os.DirEntry, err error) error {
		if err != nil || path == cache {
			return err
		}
		relative, err := filepath.Rel(cache, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if !workspace.CacheEntry(name, entry.IsDir()) {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		header, err := tar.FileInfoHeader(info, "")
		if err != nil {
			return err
		}
		header.Name = name
		if entry.IsDir() {
			header.Name += "/"
			return archive.WriteHeader(header)
		}
		body, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		if strings.HasSuffix(name, ".pack") {
			pack = name
			if fault.damagedPack {
				body[len(body)/2] ^= 0xff
			}
		}
		if err := archive.WriteHeader(header); err != nil {
			return err
		}
		_, err = archive.Write(body)
		return err
	})
	if err == nil {
		err = archive.Close()
	}
	if err != nil {
		t.Fatal(err)
	}
	if pack == "" {
		t.Fatalf("the cache %s holds no pack", cache)
	}
	body := stream.Bytes()
	waited := false
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set(workspace.CacheRepositoryHeader, winitRepo)
		switch r.URL.Path {
		case "/healthz":
			if fault.notReady {
				http.Error(w, "the repository cache holds no clone yet", http.StatusServiceUnavailable)
				return
			}
			if !waited && fault.afterFirstHealth != nil {
				waited = true
				fault.afterFirstHealth()
				_, _ = w.Write([]byte(`{"ready":true}`))
				return
			}
			_, _ = w.Write([]byte(`{"ready":true,"defaultBranchOnly":true}`))
		case "/tar":
			if r.Header.Get("Authorization") != "Bearer "+cmdCacheToken {
				w.Header().Del(workspace.CacheRepositoryHeader)
				http.Error(w, "the repository cache token is required", http.StatusUnauthorized)
				return
			}
			if fault.fullPack {
				if err := v.linkToDevFull(pack); err != nil {
					t.Errorf("put /dev/full at the clone's pack: %v", err)
					http.Error(w, err.Error(), http.StatusInternalServerError)
					return
				}
			}
			_, _ = w.Write(body)
		default:
			w.Header().Del(workspace.CacheRepositoryHeader)
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	return server.URL, len(body)
}

// linkToDevFull puts a symbolic link to /dev/full at entry, a path inside the git directory of the
// one temporary sibling of the volume's clone provision is filling (<clone>.clone-*).
func (v *issueVolume) linkToDevFull(entry string) error {
	parent := filepath.Dir(v.clone())
	entries, err := os.ReadDir(parent)
	if err != nil {
		return err
	}
	var staging []string
	prefix := filepath.Base(v.clone()) + ".clone-"
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), prefix) {
			staging = append(staging, filepath.Join(parent, entry.Name()))
		}
	}
	if len(staging) != 1 {
		return fmt.Errorf("the clone's directory holds %d temporary siblings %q, want provision's one", len(staging), staging)
	}
	link := filepath.Join(staging[0], ".git", filepath.FromSlash(entry))
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		return err
	}
	return os.Symlink("/dev/full", link)
}

// runner runs one of the volume's own fixture commands — a git or jj that builds its remote or
// reads one of its repositories, never the command under test. Every such command wants the same
// environment, which is this one: fixtureenv.Isolated of a home of its own, so it reaches no
// workspace, repository, remote, credential or configuration of whoever runs the tests.
func (v *issueVolume) runner(t *testing.T) fixturegit.Runner {
	t.Helper()
	return fixturegit.Isolated(t, t.TempDir())
}

// withRemote gives the volume's git a real repository to clone: a bare remote whose default branch,
// defaultBranch, holds one commit, as github.com/acme/widgets would.
func (v *issueVolume) withRemote(t *testing.T, defaultBranch string) *issueVolume {
	t.Helper()
	dir := t.TempDir()
	remote := filepath.Join(dir, "remote.git")
	seed := filepath.Join(dir, "seed")
	for _, argv := range [][]string{
		fixturegit.InitBare(remote, defaultBranch),
		append([]string{v.realJJ}, fixturegit.JJInit(seed, true)[1:]...),
		{v.realJJ, "describe", "-m", "seed", "-R", seed},
		{v.realJJ, "bookmark", "set", defaultBranch, "-r", "@", "-R", seed},
		{v.realJJ, "git", "remote", "add", "origin", remote, "-R", seed},
		{v.realJJ, "git", "push", "--remote", "origin", "--bookmark", defaultBranch, "-R", seed},
	} {
		v.runner(t).Run(dir, argv...)
	}
	v.env["WINIT_REMOTE"] = remote
	v.defaultBranch = defaultBranch
	return v
}

func (v *issueVolume) clone() string {
	return filepath.Join(v.root, "repos", "github.com", "acme", "widgets")
}

func (v *issueVolume) workspace(issue string) string {
	return filepath.Join(v.root, "workspaces", "acme", "widgets", strings.ToLower(issue))
}

func (v *issueVolume) args(issue string) []string {
	return []string{"provision", "--issue", issue, "--repo", winitRepo, "--root", v.root, "--credential-helper", winitHelper, "--default-branch", v.defaultBranch}
}

// runtimeOptionalEnv are the variables a runtime sets on an init container, or on a cache's
// container, only for some launches; no run in these tests inherits them from whoever runs the
// tests.
var runtimeOptionalEnv = []string{"LEGION_PROVISION_TOKEN_FILE", "LEGION_REPOSITORY_CACHE_URL", "LEGION_REPOSITORY_CACHE_TOKEN_FILE", "LEGION_REPOSITORY_CACHE_BUCKET"}

// process is what a run of the command inside this test process reads instead of the process's
// own (runIn): proc, with its environment less runtimeOptionalEnv and with the volume's env over it
// (a test sets a variable by writing env, and unsets one of runtimeOptionalEnv by deleting it).
func (v *issueVolume) process() workspaceProcess {
	p := v.proc
	p.environ = make([]string, 0, len(v.proc.environ)+len(v.env))
	for _, entry := range v.proc.environ {
		name, _, _ := strings.Cut(entry, "=")
		if _, set := v.env[name]; !set && !slices.Contains(runtimeOptionalEnv, name) {
			p.environ = append(p.environ, entry)
		}
	}
	for name, value := range v.env {
		p.environ = append(p.environ, name+"="+value)
	}
	return p
}

// provisionEnv points the one init container at the mounted provisioning token.
func (v *issueVolume) provisionEnv() {
	v.env[provisionTokenFileEnv] = v.token
}

// run runs `legion workspace-init args…` inside this test process on the volume's process.
func (v *issueVolume) run(args []string) (code int, stdout, stderr string) {
	var out, errs bytes.Buffer
	code = v.runContext(context.Background(), args, &out, &errs)
	return code, out.String(), errs.String()
}

// runContext is run under ctx, writing to stdout and stderr as the command goes: a cache test
// reads the cache's lines while it serves.
func (v *issueVolume) runContext(ctx context.Context, args []string, stdout, stderr io.Writer) int {
	return runIn(ctx, append([]string{"legion", "workspace-init"}, args...), stdout, stderr, v.process())
}

// answered is run waited for with testwait.Receive: a run whose stand-in never answers fails the
// case by name, where the call alone would hang the package to its -timeout.
func (v *issueVolume) answered(t *testing.T, what string, args []string) (code int, stdout, stderr string) {
	t.Helper()
	type answer struct {
		code           int
		stdout, stderr string
	}
	answered := make(chan answer, 1)
	go func() {
		var a answer
		a.code, a.stdout, a.stderr = v.run(args)
		answered <- a
	}()
	a := testwait.Receive(t, what, answered)
	return a.code, a.stdout, a.stderr
}

// instantClock is provision's clock in a test: each wait passes at once, recorded, and moves the
// clock on by its length. atFirstWait, when set, runs as the first wait starts: what changes while
// provision waits.
type instantClock struct {
	now         time.Time
	waits       []time.Duration
	atFirstWait func()
}

func (c *instantClock) Now() time.Time { return c.now }

func (c *instantClock) Sleep(ctx context.Context, d time.Duration) error {
	if len(c.waits) == 0 && c.atFirstWait != nil {
		c.atFirstWait()
	}
	c.waits = append(c.waits, d)
	c.now = c.now.Add(d)
	return ctx.Err()
}

// instantClock makes an instantClock the clock of the volume's provisions (issueVolume.proc).
func (v *issueVolume) instantClock() *instantClock {
	clock := &instantClock{now: time.Date(2026, 10, 13, 17, 49, 23, 0, time.UTC)}
	v.proc.clock = clock
	return clock
}

// logLines is every invocation one of the volume's PATH stubs recorded to path, one call per
// line; nil when the stub was never run.
func logLines(t *testing.T, path string) []string {
	t.Helper()
	body, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	return strings.Split(strings.TrimSuffix(string(body), "\n"), "\n")
}

// jjCalls is every jj invocation the volume's PATH saw, with a leading space on each line.
func (v *issueVolume) jjCalls(t *testing.T) []string { return logLines(t, v.jjLog) }

// codegraphCalls is every codegraph invocation the volume's PATH saw, one argv per line; nil
// when the stub was never run.
func (v *issueVolume) codegraphCalls(t *testing.T) []string { return logLines(t, v.codegraphLog) }

func (v *issueVolume) jj(t *testing.T, args ...string) string {
	t.Helper()
	// Every call names the repository it reads with -R, so the helper runs in the volume's root,
	// which holds them all: jj searches upward from the directory it runs in for the closest .jj,
	// so a command with no Dir would open the workspace the test process stands in, which in a
	// Legion issue pod is a real one.
	return strings.TrimSpace(v.runner(t).Out(v.root, append([]string{v.realJJ}, args...)...))
}

func (v *issueVolume) git(t *testing.T, args ...string) string {
	t.Helper()
	return v.gitInput(t, "", args...)
}

// gitInput is v.git with input on the command's standard input, which the plumbing that writes a
// tree reads its entries from (git mktree).
func (v *issueVolume) gitInput(t *testing.T, input string, args ...string) string {
	t.Helper()
	command := exec.Command(v.env["WINIT_REAL_GIT"], args...)
	// Every call names the repository it works on with --git-dir, which is not a working
	// directory: the helper runs in the volume's root rather than wherever the test process
	// stands.
	command.Dir = v.root
	// The command carries its own standard input, which a fixturegit.Runner does not take, so it
	// is built here and takes that runner's environment alone (v.runner).
	command.Env = v.runner(t).Env
	command.Stdin = strings.NewReader(input)
	output, err := command.Output()
	if err != nil {
		t.Fatalf("git %s: %v", strings.Join(args, " "), err)
	}
	return strings.TrimSpace(string(output))
}

// commitAddingAFile commits name, holding content, onto parent's tree in the repository whose git
// directory is gitDir, and points ref at that commit. It runs git plumbing alone and writes no
// working copy: an issue pod's clone has its sparse patterns cleared (workspace.issuePodClone), so
// it has no working tree to write a file into and a jj snapshot of it would record none.
func (v *issueVolume) commitAddingAFile(t *testing.T, gitDir, parent, ref, name, content string) {
	t.Helper()
	dir := "--git-dir=" + gitDir
	file := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(file, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	entries := v.git(t, dir, "ls-tree", parent)
	if entries != "" {
		entries += "\n"
	}
	blob := v.git(t, dir, "hash-object", "-w", file)
	tree := v.gitInput(t, entries+"100644 blob "+blob+"\t"+name+"\n", dir, "mktree")
	v.git(t, dir, "update-ref", ref, v.git(t, dir, "commit-tree", tree, "-p", parent, "-m", "adds "+name))
}

// If this test fails because it is brittle, delete it.
// Every refusal `provision` makes happens before anything touches the volume or runs a tool: no
// one-shot credential is left in its TMPDIR and no git reached GitHub. A refusal of its input exits
// 3, a cause outside the issue's volume, and a usage error exits 2.
func TestWorkspaceInitRefusesBeforeTouchingTheVolume(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		args func(v *issueVolume) []string
		env  func(t *testing.T, v *issueVolume)
		code int
		says func(v *issueVolume) string
	}{
		{
			name: "no subcommand",
			args: func(*issueVolume) []string { return nil },
			code: 2,
			says: func(*issueVolume) string { return "Usage:\n  legion workspace-init [flags]\n" },
		},
		{
			name: "an unknown subcommand",
			args: func(v *issueVolume) []string { return append([]string{"init"}, v.args("LEGION-42")[1:]...) },
			code: 2,
			says: func(*issueVolume) string { return `unknown command "init" for "legion workspace-init"` },
		},
		{
			name: "the one-container invocation, with no subcommand",
			args: func(v *issueVolume) []string { return v.args("LEGION-42")[1:] },
			code: 2,
			says: func(*issueVolume) string { return `unknown flag: --issue` },
		},
		{
			name: "no --issue",
			args: func(v *issueVolume) []string { return append([]string{"provision"}, v.args("LEGION-42")[3:]...) },
			code: 3,
			says: func(*issueVolume) string { return `--issue must be a Dispatch issue key like LEGION-1 (got "")` },
		},
		{
			name: "an --issue that is not an issue key",
			args: func(v *issueVolume) []string { return v.args("nope") },
			code: 3,
			says: func(*issueVolume) string { return `--issue must be a Dispatch issue key like LEGION-1 (got "nope")` },
		},
		{
			name: "a --repo that is not owner/name",
			args: func(v *issueVolume) []string {
				return []string{"provision", "--issue", "LEGION-42", "--repo", "acme", "--root", v.root, "--credential-helper", "x"}
			},
			code: 3,
			says: func(*issueVolume) string { return `--repo must be "owner/name" (got "acme")` },
		},
		{
			name: "a --repo with a .. segment",
			args: func(v *issueVolume) []string {
				return []string{"provision", "--issue", "LEGION-42", "--repo", "../x", "--root", v.root, "--credential-helper", "x"}
			},
			code: 3,
			says: func(*issueVolume) string { return `--repo "../x" has a ".." segment` },
		},
		{
			name: "a --repo holding whitespace",
			args: func(v *issueVolume) []string {
				return []string{"provision", "--issue", "LEGION-42", "--repo", "acme/wid gets", "--root", v.root, "--credential-helper", "x"}
			},
			code: 3,
			says: func(*issueVolume) string { return `--repo "acme/wid gets" holds whitespace` },
		},
		{
			// --repo is read first: every other input here is wrong too.
			name: "a bad --repo, before every other input",
			args: func(*issueVolume) []string {
				return []string{"provision", "--issue", "nope", "--repo", "../..", "--root", "legion-root"}
			},
			env:  func(t *testing.T, v *issueVolume) { delete(v.env, "LEGION_PROVISION_TOKEN_FILE") },
			code: 3,
			says: func(*issueVolume) string { return `--repo "../.." has a ".." segment` },
		},
		{
			name: "no --credential-helper",
			args: func(v *issueVolume) []string { return v.args("LEGION-42")[:7] },
			code: 3,
			says: func(*issueVolume) string { return "--credential-helper is required" },
		},
		{
			name: "a relative --root",
			args: func(v *issueVolume) []string {
				return []string{"provision", "--issue", "LEGION-42", "--repo", winitRepo, "--root", "legion-root", "--credential-helper", "x"}
			},
			code: 3,
			says: func(*issueVolume) string { return `--root must be an absolute path (got "legion-root")` },
		},
		{
			name: "no --default-branch",
			args: func(v *issueVolume) []string { return v.args("LEGION-42")[:9] },
			code: 3,
			says: func(*issueVolume) string { return "--default-branch is required" },
		},
		{
			name: "a provisioning token file that is absent",
			env:  func(t *testing.T, v *issueVolume) { v.env["LEGION_PROVISION_TOKEN_FILE"] = v.token + ".absent" },
			code: 3,
			// The refusal names no path: a path can hold a credential, so the rule of
			// 2026-11-21 (daemon refusals print no credential) leaves it out.
			says: func(*issueVolume) string {
				return "LEGION_PROVISION_TOKEN_FILE names a file that could not be read: it does not exist"
			},
		},
		{
			name: "a provisioning token file that is blank",
			env: func(t *testing.T, v *issueVolume) {
				if err := os.WriteFile(v.token, []byte(" \n"), 0o600); err != nil {
					t.Fatal(err)
				}
			},
			code: 3,
			says: func(v *issueVolume) string {
				return "LEGION_PROVISION_TOKEN_FILE names " + v.token + ", which is empty"
			},
		},
		{
			name: "a LEGION_REPOSITORY_CACHE_URL that is not an http URL",
			env:  func(t *testing.T, v *issueVolume) { v.env[cacheURLEnv] = "10.0.0.5:8418" },
			code: 3,
			says: func(*issueVolume) string {
				return `LEGION_REPOSITORY_CACHE_URL must be an http:// URL (got "10.0.0.5:8418")`
			},
		},
		{
			name: "a LEGION_REPOSITORY_CACHE_URL with no LEGION_REPOSITORY_CACHE_TOKEN_FILE",
			env:  func(t *testing.T, v *issueVolume) { v.env[cacheURLEnv] = "http://10.0.0.5:8418" },
			code: 3,
			says: func(*issueVolume) string {
				return "LEGION_REPOSITORY_CACHE_TOKEN_FILE is not set: a repository cache needs its token"
			},
		},
		{
			name: "a cache token file that is blank",
			env: func(t *testing.T, v *issueVolume) {
				v.env[cacheURLEnv] = "http://10.0.0.5:8418"
				v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, "\n")
			},
			code: 3,
			says: func(*issueVolume) string { return "LEGION_REPOSITORY_CACHE_TOKEN_FILE names " },
		},
		{
			name: "no git on PATH",
			env:  func(t *testing.T, v *issueVolume) { v.env["PATH"] = t.TempDir() },
			code: 3,
			says: func(*issueVolume) string { return "git is not on PATH" },
		},
		{
			name: "--virtual with a LEGION_REPOSITORY_CACHE_URL",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env:  func(t *testing.T, v *issueVolume) { v.env[cacheURLEnv] = "http://10.0.0.5:8418" },
			code: 3,
			says: func(*issueVolume) string {
				return "LEGION_REPOSITORY_CACHE_URL is set: a virtual workspace reads the git cache (LEGION_GIT_CACHE_URL), and no repository cache"
			},
		},
		{
			name: "--virtual with no LEGION_GIT_CACHE_URL",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			code: 3,
			says: func(*issueVolume) string {
				return "LEGION_GIT_CACHE_URL is not set: a virtual workspace reads the git cache"
			},
		},
		{
			name: "--virtual with an http git cache address",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "http://git-cache.example/acme/widgets"
			},
			code: 3,
			says: func(*issueVolume) string {
				return `LEGION_GIT_CACHE_URL "http://git-cache.example/acme/widgets" is not the address of acme/widgets on a git cache: https://HOST[/PATH]/acme/widgets`
			},
		},
		{
			name: "--virtual with a git cache address of another repository",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/acme/gadgets"
			},
			code: 3,
			says: func(*issueVolume) string {
				return `LEGION_GIT_CACHE_URL "https://git-cache.example/acme/gadgets" is not the address of acme/widgets on a git cache`
			},
		},
		{
			name: "--virtual with a git cache address ending in /",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/acme/widgets/"
			},
			code: 3,
			says: func(*issueVolume) string {
				return `LEGION_GIT_CACHE_URL "https://git-cache.example/acme/widgets/" is not the address of acme/widgets on a git cache`
			},
		},
		{
			name: "--virtual with a git cache address in another case",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/Acme/Widgets"
			},
			code: 3,
			says: func(*issueVolume) string {
				return `LEGION_GIT_CACHE_URL "https://git-cache.example/Acme/Widgets" is not the address of acme/widgets on a git cache`
			},
		},
		{
			// The refusal quotes the address with its query withheld (redact.URLCredentials): the
			// quote closes right after the path, so a shown ?token=planted fails the row.
			name: "--virtual with a git cache address that carries a query",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/acme/widgets?token=planted"
			},
			code: 3,
			says: func(*issueVolume) string {
				return `LEGION_GIT_CACHE_URL "https://git-cache.example/acme/widgets" is not the address of acme/widgets on a git cache`
			},
		},
		{
			// config.GitCacheAddress, the rule the loader holds the virtual block's git_cache to.
			name: "--virtual with a git cache address whose path holds an escape",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/%6dirror/acme/widgets"
			},
			code: 3,
			says: func(*issueVolume) string {
				return `LEGION_GIT_CACHE_URL "https://git-cache.example/%6dirror/acme/widgets" is not the address of acme/widgets on a git cache`
			},
		},
		{
			name: "--virtual with a git cache address ending in an empty fragment",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/acme/widgets#"
			},
			code: 3,
			says: func(*issueVolume) string {
				return `is not the address of acme/widgets on a git cache`
			},
		},
		{
			name: "--virtual with a git cache and no LEGION_GIT_CACHE_CA_FILE",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/acme/widgets"
			},
			code: 3,
			says: func(*issueVolume) string {
				return "LEGION_GIT_CACHE_CA_FILE is not set: a git cache needs the CA its certificate chains to"
			},
		},
		{
			name: "--virtual with a git cache CA file that holds no CA certificate",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/acme/widgets"
				v.env[workspace.GitCacheCAFileVariable] = writeCacheToken(t, "not a certificate\n")
			},
			code: 3,
			says: func(*issueVolume) string { return "the git cache's CA is not one PEM certificate" },
		},
		{
			name: "no jj on PATH",
			env: func(t *testing.T, v *issueVolume) {
				git, err := exec.LookPath("git")
				if err != nil {
					t.Fatal(err)
				}
				bin := t.TempDir()
				if err := os.Symlink(git, filepath.Join(bin, "git")); err != nil {
					t.Fatal(err)
				}
				v.env["PATH"] = bin
			},
			code: 3,
			says: func(*issueVolume) string { return "jj is not on PATH" },
		},
		{
			name: "an unknown flag",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--bogus") },
			code: 2,
			says: func(*issueVolume) string { return "-bogus" },
		},
		{
			name: "a --listing that is neither whole nor lazy",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--virtual", "--listing", "half") },
			env: func(t *testing.T, v *issueVolume) {
				v.env[workspace.GitCacheURLVariable] = "https://git-cache.example/acme/widgets"
				v.env[workspace.GitCacheCAFileVariable] = writeGitCacheCA(t)
			},
			code: 3,
			says: func(*issueVolume) string { return `--listing must be whole or lazy (got "half")` },
		},
		{
			name: "a --listing without --virtual",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "--listing", "lazy") },
			code: 3,
			says: func(*issueVolume) string { return "--listing is --virtual's alone" },
		},
		{
			name: "a positional argument",
			args: func(v *issueVolume) []string { return append(v.args("LEGION-42"), "extra") },
			code: 2,
			says: func(*issueVolume) string { return `unexpected argument "extra"` },
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t)
			v.provisionEnv()
			if tc.env != nil {
				tc.env(t, v)
			}
			args := v.args("LEGION-42")
			if tc.args != nil {
				args = tc.args(v)
			}
			code, stdout, stderr := v.run(args)
			if code != tc.code || !strings.Contains(stderr, tc.says(v)) {
				t.Fatalf("exit %d, stderr %q; want %d naming %q", code, stderr, tc.code, tc.says(v))
			}
			if stdout != "" {
				t.Fatalf("stdout %q, want nothing", stdout)
			}
			if entries, err := os.ReadDir(v.root); err != nil || len(entries) != 0 {
				t.Fatalf("the issue volume holds %v (%v), want it untouched", entries, err)
			}
			if _, err := os.Stat("legion-root"); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("a relative --root was created: %v", err)
			}
			if calls := v.jjCalls(t); calls != nil {
				t.Fatalf("jj ran %q before the refusal", calls)
			}
			if entries, err := os.ReadDir(v.tmp); err != nil || len(entries) != 0 {
				t.Fatalf("TMPDIR holds %v (%v), want no credential left behind", entries, err)
			}
			if _, err := os.Stat(v.credentialLog); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("git reached GitHub before the refusal (%v)", err)
			}
		})
	}
}

// If this test fails because it is brittle, delete it.
// A fresh issue volume is provisioned by filling the issue's clone directly from GitHub or the
// repository cache: its origin is still GitHub's and marked as gh's default repository
// (`remote.origin.gh-resolved base`), and its jj workspace is on its bookmark. The clone has the
// named credential helper, no gh shim and no tmux pane's `legion` launcher on the volume (a pod's
// PATH names the image's gh and legion, and its credential is the gh files its role Secret
// projects), the fill's log line, one log line naming the workspace, and no sessions directory: no
// container of the pod mounts one, every session being a row in the database the deployment names
// (INFRA-80). The permanent guard on the pod path: a recording `codegraph` stub is first on PATH
// throughout, and this container must never call it (#1647) — only a synchronous warm-up regressing
// back onto the init container's launch path would. The provisioning runs as a process of its own
// (start), as an init container does, so the stub is first on that process's PATH, where the
// warm-up looks for codegraph (exec.LookPath); a run inside this test process would hand the stub's
// PATH to the command's children alone.
func TestWorkspaceInitProvisionsTheIssueWorkspace(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")

	p := v.start(t, "LEGION-42")
	code, printed := p.wait(t)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, p.stderr.String())
	}
	workspace := v.workspace("LEGION-42")
	const fill = "workspace-init: no repository cache named: fetched the default branch of acme/widgets from GitHub ("
	lines := slices.DeleteFunc(slices.Clone(printed), stepLine.MatchString)
	if want := "workspace-init: " + workspace + " on legion/LEGION-42 from main"; len(lines) != 2 || !strings.HasPrefix(lines[0], fill) || lines[1] != want {
		t.Fatalf("stdout %q, want the fill line then %q, besides the step lines", printed, want)
	}
	if listed := v.jj(t, "workspace", "list", "-R", v.clone()); !strings.Contains(listed, "legion-42:") {
		t.Fatalf("the clone's workspaces are %q, want legion-42 among them", listed)
	}
	if parent := v.jj(t, "log", "-r", "@-", "--no-graph", "-T", "description.first_line()", "--ignore-working-copy", "-R", workspace); parent != "seed" {
		t.Fatalf("the workspace sits on %q, want the remote's main", parent)
	}
	if origin := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "remote", "get-url", "origin"); origin != "https://github.com/acme/widgets" {
		t.Fatalf("the clone's origin is %q, want GitHub's", origin)
	}
	if markers := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "config", "--get-regexp", `^remote\..*\.gh-resolved$`); markers != "remote.origin.gh-resolved base" {
		t.Fatalf("the clone's gh-resolved lines are %q, want the one marking origin as gh's default repository, remote.origin.gh-resolved base", markers)
	}
	// -z, because v.git trims its output and the first of the clone's two values is the empty
	// reset: with newline separators that value is a leading newline, which the trim takes away.
	// NUL separators keep it, so the pair reads whole, the reset first and the named helper last.
	if helpers := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "config", "-z", "--get-all", "credential.helper"); helpers != "\x00"+winitHelper+"\x00" {
		t.Fatalf("the clone's credential helpers are %q, want the empty reset and then %q", helpers, winitHelper)
	}

	for _, dir := range []string{"worker-bin", "bin", "gh"} {
		if _, err := os.Stat(filepath.Join(v.root, dir)); !errors.Is(err, os.ErrNotExist) {
			t.Fatalf("the issue volume holds %s (%v), want no shim, launcher or gh directory of the daemon's", dir, err)
		}
	}
	if _, err := os.Stat(filepath.Join(v.root, "sessions")); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("the issue volume holds a sessions directory (%v), want none: nothing mounts or reads one", err)
	}
	if calls := v.codegraphCalls(t); calls != nil {
		t.Fatalf("workspace-init called codegraph %q, want it to build no index on the pod's registration path", calls)
	}
	v.holdsNoToken(t, "after provisioning")
}

// A repository whose default branch is not main, and holds a slash, provisions at that branch: the
// init log names it, the workspace's parent is its remote head, and no issue bookmark exists yet.
func TestWorkspaceInitProvisionsAtADefaultBranchWithASlash(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "release/v7.1")
	v.provisionEnv()

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	workspace := v.workspace("LEGION-42")
	if want, logged := "workspace-init: "+workspace+" on legion/LEGION-42 from release/v7.1\n", withoutStepLines(stdout); !strings.HasSuffix(logged, want) || !strings.HasPrefix(logged, "workspace-init: no repository cache named: fetched the default branch of acme/widgets from GitHub (") {
		t.Fatalf("stdout %q, want the fill line then %q", stdout, want)
	}
	head := v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "rev-parse", "refs/heads/release/v7.1")
	if parent := v.jj(t, "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", workspace); parent != head {
		t.Fatalf("the workspace's @- is %s, want release/v7.1's %s", parent, head)
	}
	if bookmark := v.jj(t, "log", "-r", `bookmarks(exact:"legion/LEGION-42")`, "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", workspace); bookmark != "" {
		t.Fatalf("legion/LEGION-42 is on %s, want no bookmark while origin has no issue branch", bookmark)
	}
}

// If this test fails because it is brittle, delete it.
// The issue's checkout (`jj sparse reset`) writes every file of the repository's tree, so it runs
// under workspace.CheckoutTimeout rather than the runner's slow-command budget (workspace.Provision,
// Request.CheckoutBound; workspace.CommandTimeout names which commands carry a bound of their
// own): a pod whose checkout outlasts that budget provisions all the same, rather than exiting 1
// on a killed checkout and spending one of the claim's launches (INFRA-1265). The case reads the
// bound each command of the provisioning was given (issueVolume.proc's runner): the checkout's is
// CheckoutTimeout, and every other command's is the runner's budget or, for a step of the shared
// clone's own clone, what remains of the shared clone's bound (workspace.CloneBound, read through
// programbound). The budget is testwait.Remaining's, so no command a loaded machine makes slow is
// stopped by it.
func TestWorkspaceInitGivesTheCheckoutABoundOfItsOwn(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	// The checkout is what puts the tree in the workspace, so the remote's default branch carries
	// a file for it to write there.
	v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/main", "tree.txt", "tree\n")
	v.provisionEnv()
	budget := testwait.Remaining(t)
	if budget == workspace.CheckoutTimeout || budget == workspace.CommandTimeout {
		// A budget equal to the checkout's bound, or to the slow-command budget production gives
		// every other command (workspace.CommandTimeout), could not tell the two apart.
		budget--
	}
	// `provision` runs in this process on the volume's runner, production's wrapped to record each
	// command and the bound it was given.
	var commands []workspace.Command
	next := v.proc.newRunner
	v.proc.newRunner = func(environ []string, _ time.Duration, tools map[string]string) workspace.Runner {
		return commandLog{Runner: next(environ, budget, tools), commands: &commands}
	}

	// The shared clone's steps share one bound, read through programbound when the clone starts:
	// in this binary testwait.DefaultSpan, or what is left of its deadline where that comes first,
	// so it is read here first, no less than the clone's own.
	cloneBound := programbound.Of(&workspace.CloneBound)
	started := time.Now()
	code, stdout, stderr := v.answered(t, "the provisioning of LEGION-42", v.args("LEGION-42"))
	elapsed := time.Since(started)
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	provisionedWorkspace := v.workspace("LEGION-42")
	if want, logged := "workspace-init: "+provisionedWorkspace+" on legion/LEGION-42 from main\n", withoutStepLines(stdout); !strings.HasSuffix(logged, want) || !strings.HasPrefix(logged, "workspace-init: no repository cache named: fetched the default branch of acme/widgets from GitHub (") {
		t.Fatalf("stdout %q, want the fill line then %q", stdout, want)
	}
	if _, err := os.Stat(filepath.Join(provisionedWorkspace, "tree.txt")); err != nil {
		t.Fatalf("the workspace after provisioning: %v, want the tree the checkout writes", err)
	}
	checkouts, budgeted := 0, 0
	for _, command := range commands {
		argv := strings.Join(command.Argv, " ")
		switch {
		case strings.HasPrefix(argv, "jj sparse reset"):
			checkouts++
			if command.Timeout != workspace.CheckoutTimeout {
				t.Errorf("the checkout %q ran under %s, want workspace.CheckoutTimeout's %s", argv, command.Timeout, workspace.CheckoutTimeout)
			}
		case command.Timeout == budget:
			budgeted++
		case command.Timeout <= workspace.FetchTimeout && command.Timeout >= workspace.FetchTimeout-elapsed:
			// The fill's GitHub ref read and delta each have their own network bound.
		case command.Timeout > cloneBound || command.Timeout < cloneBound-elapsed:
			t.Errorf("%q ran under %s, want the runner's budget %s, FetchTimeout, or what remains of the shared clone's %s", argv, command.Timeout, budget, cloneBound)
		}
	}
	if checkouts != 1 || budgeted == 0 {
		t.Fatalf("the provisioning ran %d checkouts and %d commands under the runner's budget of its %d, want 1 and at least 1", checkouts, budgeted, len(commands))
	}
}

// commandLog is a provisioning runner that records each command it is handed, with the bound the
// command was given, before it runs it.
type commandLog struct {
	workspace.Runner
	commands *[]workspace.Command
}

func (r commandLog) Run(ctx context.Context, command workspace.Command) (workspace.Result, error) {
	*r.commands = append(*r.commands, command)
	return r.Runner.Run(ctx, command)
}

// staleLock leaves a git lock file at path, last written age ago, as a git or jj process killed or
// interrupted mid-write leaves one beside the file it was writing.
func staleLock(t *testing.T, path string, age time.Duration) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	when := time.Now().Add(-age)
	if err := os.Chtimes(path, when, when); err != nil {
		t.Fatal(err)
	}
}

// removedLine matches provision's log line for the stale lock it removed at path, last written
// about age ago (whole minutes; the seconds are the test's own run time).
func removedLine(path string, age time.Duration) *regexp.Regexp {
	return regexp.MustCompile(`(?m)^workspace-init: removed the stale git lock ` + regexp.QuoteMeta(path) +
		`, last written ` + regexp.QuoteMeta(strings.TrimSuffix(age.String(), "0s")) + `\d+s ago`)
}

// provisioned runs provision for issue on the volume and fails the test unless it succeeds.
func (v *issueVolume) provisioned(t *testing.T, issue string) string {
	t.Helper()
	code, stdout, stderr := v.run(v.args(issue))
	if code != 0 {
		t.Fatalf("provision %s: exit %d, stdout %q, stderr %q", issue, code, stdout, stderr)
	}
	return stdout
}

// A git or jj process interrupted mid-write leaves its lock beside the file it was writing, and
// every later git or jj write to that file fails on it until someone deletes it (LEGION-731: a
// worktree's index.lock failed every provisioning of an issue's pods with "Could not acquire lock
// for index file"). provision runs before the issue pod's launcher container starts, on a
// volume no other pod mounts, so nothing can hold a lock there: it removes the workspace's stale
// index.lock, logging its path and age, and the update-stale that failed on it succeeds.
func TestWorkspaceInitRemovesTheWorkspacesStaleIndexLock(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()
	v.provisioned(t, "LEGION-42")
	// The working copy is rebased from outside the workspace onto a commit carrying a file, so the
	// next provisioning's update-stale checks out a new tree, which rewrites the worktree's index.
	v.commitAddingAFile(t, filepath.Join(v.clone(), ".git"), "HEAD", "refs/heads/added", "added.txt", "added\n")
	// jj reaches that commit only once it has imported the ref git wrote: a rebase onto `added`
	// before the import fails with "Revision `added` doesn't exist".
	v.jj(t, "git", "import", "-R", v.clone())
	v.jj(t, "rebase", "-r", "legion-42@", "-d", "added", "--ignore-working-copy", "-R", v.clone())
	lock := filepath.Join(v.clone(), ".git", "worktrees", "legion-42", "index.lock")
	staleLock(t, lock, 31*time.Minute)

	stdout := v.provisioned(t, "LEGION-42")
	if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("%s after provisioning: %v, want it removed", lock, err)
	}
	if want := removedLine(lock, 31*time.Minute); !want.MatchString(stdout) {
		t.Fatalf("stdout %q, want a line matching %q", stdout, want)
	}
	if _, err := os.Stat(filepath.Join(v.workspace("LEGION-42"), "added.txt")); err != nil {
		t.Fatalf("the workspace after provisioning: %v, want the rebased tree update-stale checks out", err)
	}
}

// provision removes the issue's own locks and no other: another workspace's git worktree entry in
// the clone — an issue's that shared it, or a worktree an agent added — keeps its lock as it was,
// however old.
func TestWorkspaceInitLeavesAnotherWorkspacesLockAlone(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()
	v.provisioned(t, "LEGION-42")
	v.provisioned(t, "LEGION-43")
	other := filepath.Join(v.clone(), ".git", "worktrees", "legion-43", "index.lock")
	staleLock(t, other, 31*time.Minute)
	before, err := os.Lstat(other)
	if err != nil {
		t.Fatal(err)
	}

	stdout := v.provisioned(t, "LEGION-42")
	after, err := os.Lstat(other)
	if err != nil || !after.ModTime().Equal(before.ModTime()) {
		t.Fatalf("LEGION-43's %s after LEGION-42's provisioning: %v (%v), want it left as it was", other, after, err)
	}
	if strings.Contains(stdout, other) {
		t.Fatalf("stdout %q names LEGION-43's lock", stdout)
	}
}

// The clone's own git directory holds locks beside what git and jj write there — its default
// workspace's index, packed-refs, a ref — and the clone is as much the issue's alone as its
// workspace: one per issue volume, which no other pod mounts. provision removes each stale one,
// logging it, and provisions.
func TestWorkspaceInitRemovesTheClonesStaleLocks(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()
	v.provisioned(t, "LEGION-42")
	git := filepath.Join(v.clone(), ".git")
	locks := []string{
		filepath.Join(git, "index.lock"),
		filepath.Join(git, "packed-refs.lock"),
		filepath.Join(git, "refs", "heads", "legion", "LEGION-42.lock"),
	}
	for _, lock := range locks {
		staleLock(t, lock, 2*time.Hour)
	}

	stdout := v.provisioned(t, "LEGION-42")
	for _, lock := range locks {
		if _, err := os.Lstat(lock); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s after provisioning: %v, want it removed", lock, err)
		}
		if want := removedLine(lock, 2*time.Hour); !want.MatchString(stdout) {
			t.Errorf("stdout %q, want a line matching %q", stdout, want)
		}
	}
}

// A stale lock provision cannot remove fails it, naming the file, before any git or jj runs on
// the clone: it would fail the provisioning anyway, on a message that names the lock alone.
func TestWorkspaceInitFailsOnALockItCannotRemove(t *testing.T) {
	t.Parallel()
	if os.Geteuid() == 0 {
		t.Skip("root removes a file from a directory it cannot write")
	}
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()
	v.provisioned(t, "LEGION-42")
	entry := filepath.Join(v.clone(), ".git", "worktrees", "legion-42")
	lock := filepath.Join(entry, "index.lock")
	staleLock(t, lock, 31*time.Minute)
	if err := os.Chmod(entry, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(entry, 0o755) })
	calls := len(v.jjCalls(t))

	code, _, stderr := v.run(v.args("LEGION-42"))
	if code != 1 || !strings.Contains(stderr, "remove the stale git lock "+lock) {
		t.Fatalf("exit %d, stderr %q, want exit 1 naming %s", code, stderr, lock)
	}
	if ran := v.jjCalls(t)[calls:]; len(ran) != 0 {
		t.Fatalf("jj ran %q after the lock could not be removed, want nothing run", ran)
	}
}

// The clone's .git and its worktrees directory are real directories, as git creates them, and both
// are on the volume every agent of the issue writes. Either one replaced with a symlink would take
// the sweep, and the worktree writes after it, to whatever directory it names: there an entry
// whose gitdir names the issue's workspace counts as the workspace's own. provision refuses it,
// naming the symlink, before it removes anything or runs jj.
func TestWorkspaceInitRefusesASymlinkedGitDirectory(t *testing.T) {
	t.Parallel()
	for _, linked := range []string{".git", filepath.Join(".git", "worktrees")} {
		t.Run(linked, func(t *testing.T) {
			v := newIssueVolume(t).withRemote(t, "main")
			v.provisionEnv()
			v.provisioned(t, "LEGION-42")
			path := filepath.Join(v.clone(), linked)
			elsewhere := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.Rename(path, elsewhere); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(elsewhere, path); err != nil {
				t.Fatal(err)
			}
			evil := filepath.Join(v.clone(), ".git", "worktrees", "evil")
			if err := os.MkdirAll(evil, 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(evil, "gitdir"), []byte(filepath.Join(v.workspace("LEGION-42"), ".git")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			victim := filepath.Join(evil, "victim.lock")
			staleLock(t, victim, 31*time.Minute)
			calls := len(v.jjCalls(t))

			code, stdout, stderr := v.run(v.args("LEGION-42"))
			if want := "refusing the git worktrees of " + filepath.Join(v.clone(), ".git") + ": " + path + " is a symlink"; code != 1 || !strings.Contains(stderr, want) {
				t.Fatalf("exit %d, stdout %q, stderr %q, want exit 1 with %q", code, stdout, stderr, want)
			}
			if _, err := os.Lstat(victim); err != nil {
				t.Fatalf("%s after the refusal: %v, want it left where the symlink points", victim, err)
			}
			if ran := v.jjCalls(t)[calls:]; len(ran) != 0 {
				t.Fatalf("jj ran %q after the refusal, want nothing run", ran)
			}
		})
	}
}

// A provisioning whose mounted token is unavailable exits 3: replacing the issue volume cannot
// repair a credential outside it.
func TestWorkspaceInitReportsAnUnavailableProvisioningToken(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t)

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != workspace.InitExitOutsideVolume || !strings.Contains(stderr, provisionTokenFileEnv+" is not set") || stdout != "" {
		t.Fatalf("exit %d, stdout %q, stderr %q; want exit %d naming the missing token", code, stdout, stderr, workspace.InitExitOutsideVolume)
	}
}

// initProcess is one workspace-init running as its own process, as a pod's init container does.
type initProcess struct {
	cmd    *exec.Cmd
	lines  chan string
	stderr lockedBuffer
	waited bool
}

// lockedBuffer is a process's stderr, readable while the process still writes it.
type lockedBuffer = testlog.Buffer

// start runs workspace-init for issue as a separate process in its own process group so a test
// can kill it with whatever it spawned.
func (v *issueVolume) start(t *testing.T, issue string) *initProcess {
	t.Helper()
	p := &initProcess{lines: make(chan string, 16)}
	p.cmd = exec.Command(legionCopy(t), append([]string{"workspace-init"}, v.args(issue)...)...)
	overrides := maps.Clone(v.env)
	overrides[testMainEnv] = "1"
	overrides[provisionTokenFileEnv] = v.token
	// The process under test runs the real git and jj, so it starts from fixtureenv.Isolated, as
	// the test's own fixtures do, and the volume's overrides come after and win.
	p.cmd.Env = fixtureenv.Isolated(t.TempDir())
	for name, value := range overrides {
		p.cmd.Env = append(p.cmd.Env, name+"="+value)
	}
	p.cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	p.cmd.Stderr = &p.stderr
	stdout, err := p.cmd.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := p.cmd.Start(); err != nil {
		t.Fatalf("start workspace-init %s: %v", issue, err)
	}
	go func() {
		scanner := bufio.NewScanner(stdout)
		for scanner.Scan() {
			p.lines <- scanner.Text()
		}
		close(p.lines)
	}()
	t.Cleanup(func() {
		_ = syscall.Kill(-p.cmd.Process.Pid, syscall.SIGKILL)
		if !p.waited {
			// The kill closes the process's stdout. The drain waits for that with testwait.Receive,
			// so a stdout that never closes fails the test by name rather than hanging it to its
			// -timeout.
			drained := make(chan struct{})
			go func() {
				for range p.lines {
				}
				close(drained)
			}()
			testwait.Receive(t, "workspace-init's stdout to close once it was killed", drained)
			_ = p.cmd.Wait()
		}
	})
	return p
}

// wait is the process's exit status and the rest of its stdout, once it exits, waited for with
// testwait.Receive.
func (p *initProcess) wait(t *testing.T) (code int, rest []string) {
	t.Helper()
	closed := make(chan []string, 1)
	go func() {
		var lines []string
		for line := range p.lines {
			lines = append(lines, line)
		}
		closed <- lines
	}()
	rest = testwait.Receive(t, "workspace-init to exit", closed)
	p.waited = true
	err := p.cmd.Wait()
	var exited *exec.ExitError
	if err != nil && !errors.As(err, &exited) {
		t.Fatalf("wait for workspace-init: %v", err)
	}
	return p.cmd.ProcessState.ExitCode(), rest
}

// holdsNoToken fails when any file under the volume's root contains the provisioning token
// (tokenWalk), and first when the volume's token file holds any token but provisionToken, the one
// the walk seeks: a walk for a token the fixture no longer writes would pass on a volume that holds
// the one it does. It walks the root again while a walk passes over an entry that was gone when it
// came to read it, as a file renamed after the walk listed its directory would be
// (walkUntilComplete), and fails on the last walk's failure.
func (v *issueVolume) holdsNoToken(t *testing.T, when string) {
	t.Helper()
	if held, err := os.ReadFile(v.token); err != nil || strings.TrimSpace(string(held)) != provisionToken {
		t.Fatalf("%s, the volume's token file %s holds %q (%v), not %q, the token the walk seeks", when, v.token, held, err, provisionToken)
	}
	walk := walkUntilComplete(testwait.Remaining(t), func() *tokenWalk {
		w := &tokenWalk{dir: v.root}
		w.err = filepath.WalkDir(v.root, w.visit)
		return w
	})
	for _, path := range walk.found {
		t.Errorf("%s, %s holds the provisioning token", when, path)
	}
	if failure := walk.failure(when); failure != "" {
		t.Fatal(failure)
	}
}

// walkUntilComplete takes walks (walkOnce) until one ends with an error, finds the token or passes
// over nothing, asking at testwait.Poll's pace and once more when bound has passed. It answers the
// last walk, with the number of walks taken and whether that one ended the wait.
func walkUntilComplete(bound time.Duration, walkOnce func() *tokenWalk) *tokenWalk {
	var last *tokenWalk
	walks := 0
	complete := testwait.Holds(bound, testwait.Poll, func() bool {
		last, walks = walkOnce(), walks+1
		return last.err != nil || len(last.found) > 0 || len(last.gone) == 0
	})
	last.walks, last.complete = walks, complete
	return last
}

// tokenWalk is one walk of dir by holdsNoToken: the number of files it read, each file that holds
// the provisioning token, each entry it passed over, and the error that ended it; walkUntilComplete
// adds how many walks it took and whether this one ended its wait. The process under test may still
// be writing dir while the walk reads it: a serving cache makes the directory of each history check
// beside its clone (repocache's streamedRepository) and removes it once the check ends
// (historyChecked), git makes, renames and removes files of its own in that directory and in the
// clone, and a walk passes only on what it read.
type tokenWalk struct {
	dir         string
	read        int
	found, gone []string
	err         error
	walks       int
	complete    bool
}

// failure is why the walk fails holdsNoToken beside each token it found, or "" when it passes: an
// error that ended it, an entry passed over on every walk until the bound passed, or no file read,
// which would show nothing.
func (w *tokenWalk) failure(when string) string {
	switch {
	case w.err != nil:
		return fmt.Sprintf("%s, walk %s: %v", when, w.dir, w.err)
	case !w.complete:
		return fmt.Sprintf("%s, each of %d walks of %s passed over an entry that was gone when it came to read it until its testwait bound expired; the last passed over %q, so no walk shows the token is absent", when, w.walks, w.dir, w.gone)
	case w.read == 0:
		return fmt.Sprintf("%s, the walk of %s read no file, so it shows nothing about the token", when, w.dir)
	}
	return ""
}

// visit is the walk's filepath.WalkDirFunc. An entry below dir that is gone when the walk comes to
// read it is passed over and kept in gone; dir itself must exist, and any other error ends the
// walk.
func (w *tokenWalk) visit(path string, entry os.DirEntry, err error) error {
	if err == nil && entry.Type().IsRegular() {
		var body []byte
		if body, err = os.ReadFile(path); err == nil {
			w.read++
			if bytes.Contains(body, []byte(provisionToken)) {
				w.found = append(w.found, path)
			}
		}
	}
	if path != w.dir && errors.Is(err, os.ErrNotExist) {
		w.gone = append(w.gone, path)
		return nil
	}
	return err
}

// holdsNoToken's walk passes over an entry it listed that the process under test then removed, and
// keeps it as passed over: a file, as git removes the probe file it makes in a history check's new
// repository (CI run 50618330370 failed on one), and a directory, as the cache removes the check's
// own. The same walk still reports a file at the root and a file in a sibling of the removed
// directory that hold the token, and a walk still ends on a root that is not there and on any other
// error. Each listing is taken before the removal, as filepath.WalkDir takes each directory's.
func TestHoldsNoTokenPassesOverWhatIsRemovedMidWalk(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	check := filepath.Join(dir, ".legion-history-check-1")
	probe := filepath.Join(check, "repo.git", "tDnT5lw")
	inSibling, atRoot := filepath.Join(dir, "acme", "widgets.git", "config"), filepath.Join(dir, "planted")
	for path, body := range map[string]string{probe: "", inSibling: "token = " + provisionToken + "\n", atRoot: provisionToken + "\n"} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	listed := func(path string) os.DirEntry {
		entries, err := os.ReadDir(filepath.Dir(path))
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.Name() == filepath.Base(path) {
				return entry
			}
		}
		t.Fatalf("%s is not listed", path)
		return nil
	}
	steps := []struct {
		what, path string
		entry      os.DirEntry
		err        error
	}{
		{"git's probe file, listed and then removed", probe, listed(probe), nil},
		{"the check's directory, listed and then removed", check, listed(check), nil},
		{"the token in a sibling of the check's directory", inSibling, listed(inSibling), nil},
		{"the token at the root", atRoot, listed(atRoot), nil},
	}
	if err := os.RemoveAll(check); err != nil {
		t.Fatal(err)
	}
	_, steps[1].err = os.ReadDir(check)
	walk := &tokenWalk{dir: dir}
	for _, step := range steps {
		if err := walk.visit(step.path, step.entry, step.err); err != nil {
			t.Errorf("%s: the walk ended with %v, want it to go on", step.what, err)
		}
	}
	if want := []string{inSibling, atRoot}; !slices.Equal(walk.gone, []string{probe, check}) || !slices.Equal(walk.found, want) || walk.read != 2 {
		t.Errorf("the walk passed over %q, found the token in %q and read %d files; want %q passed over and the token found in %q", walk.gone, walk.found, walk.read, []string{probe, check}, want)
	}
	missing := filepath.Join(t.TempDir(), "gone")
	if err := filepath.WalkDir(missing, (&tokenWalk{dir: missing}).visit); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the walk of a root that is not there ended with %v, want it to fail", err)
	}
	if err := walk.visit(filepath.Dir(inSibling), listed(filepath.Dir(inSibling)), os.ErrPermission); !errors.Is(err, os.ErrPermission) {
		t.Errorf("a refused read ended the walk with %v, want the refusal", err)
	}
}

// holdsNoToken walks again while a walk passes over an entry, so a token renamed during a walk is
// found by the next: it stops at a walk that passed over nothing, found the token or ended with an
// error, and fails when every walk passed over an entry until its bound, on an error, and on a walk
// that read no file.
func TestHoldsNoTokenWalksAgainUntilAWalkReadAllItListed(t *testing.T) {
	t.Parallel()
	passedOver := tokenWalk{dir: "root", read: 1, gone: []string{"root/config.lock"}}
	whole := tokenWalk{dir: "root", read: 2}
	renamed := tokenWalk{dir: "root", read: 2, found: []string{"root/config"}}
	for _, tc := range []struct {
		name      string
		bound     time.Duration
		walks     []tokenWalk
		wantWalks int
		wantFound []string
		failure   string
	}{
		{"a walk that passed over an entry, then a whole one", time.Minute, []tokenWalk{passedOver, whole}, 2, nil, ""},
		{"a walk that passed over a token renamed during it, then one that finds it", time.Minute, []tokenWalk{passedOver, renamed}, 2, []string{"root/config"}, ""},
		{"walks that pass over an entry until the bound", 0, []tokenWalk{passedOver}, 1, nil, `each of 1 walks of root passed over an entry`},
		{"a whole walk that read no file", time.Minute, []tokenWalk{{dir: "root"}}, 1, nil, "read no file"},
		{"a walk that ended with an error", time.Minute, []tokenWalk{{dir: "root", err: os.ErrPermission}}, 1, nil, "walk root: permission denied"},
	} {
		next := 0
		walk := walkUntilComplete(tc.bound, func() *tokenWalk {
			w := tc.walks[min(next, len(tc.walks)-1)]
			next++
			return &w
		})
		failure := walk.failure("when")
		if walk.walks != tc.wantWalks || !slices.Equal(walk.found, tc.wantFound) || (tc.failure == "") != (failure == "") || !strings.Contains(failure, tc.failure) {
			t.Errorf("%s: %d walks, found %q, failure %q; want %d walks, found %q, failure holding %q", tc.name, walk.walks, walk.found, failure, tc.wantWalks, tc.wantFound, tc.failure)
		}
	}
}

// The issue pod's only init container provisions its clone directly: it receives the provisioning
// token, makes the one-shot credential under its TMPDIR, and removes it once GitHub has answered.
// Keeping the earlier two-container path makes this fail because provision refuses that token.
func TestWorkspaceInitProvisionUsesTheProvisioningToken(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()

	code, _, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if _, err := os.Stat(v.clone()); err != nil {
		t.Fatalf("provision did not make the clone: %v", err)
	}
	if credential, err := os.ReadFile(v.credentialLog); err != nil || !strings.Contains(string(credential), " "+provisionToken) {
		t.Fatalf("GitHub credential log %q (%v), want the provisioning token", credential, err)
	}
	if entries, err := os.ReadDir(v.tmp); err != nil || len(entries) != 0 {
		t.Fatalf("TMPDIR holds %v (%v), want the one-shot credential removed", entries, err)
	}
}

// The clone stores the automatic-maintenance settings itself, so git and Jujutsu a role starts
// after provisioning cannot begin maintenance when the one-shot provisioning environment is gone.
func TestWorkspaceInitWritesCloneMaintenanceConfiguration(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()

	code, _, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	gitDir := "--git-dir=" + filepath.Join(v.clone(), ".git")
	for key, want := range map[string]string{"gc.auto": "0", "maintenance.auto": "false"} {
		if got := v.git(t, gitDir, "config", "--get", key); got != want {
			t.Errorf("clone %s = %q, want %q", key, got, want)
		}
	}
}

// The issue clone takes the default branch and this issue's branches, then persists only the
// refspecs a role may fetch without naming another branch.
func TestWorkspaceInitProvisionKeepsOnlyTheIssueRefs(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	main := "refs/heads/main"
	for _, branch := range []string{
		"legion/LEGION-42", "legion/LEGION-42.task", "legion/LEGION-420",
		"legion/LEGION-421", "legion/OTHER-1", "cold/x",
	} {
		v.commitAddingAFile(t, remote, main, "refs/heads/"+branch, strings.ReplaceAll(branch, "/", "-")+".txt", branch+"\n")
	}
	v.git(t, "--git-dir="+remote, "tag", "-a", "v1", "-m", "version", "refs/heads/cold/x")
	cold := v.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/cold/x")
	tag := v.git(t, "--git-dir="+remote, "rev-parse", "v1^{tag}")
	v.provisionEnv()

	code, _, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	gitDir := "--git-dir=" + filepath.Join(v.clone(), ".git")
	var refs []string
	for _, ref := range strings.Split(v.git(t, gitDir, "for-each-ref", "--format=%(refname)"), "\n") {
		if !strings.HasPrefix(ref, "refs/jj/") {
			refs = append(refs, ref)
		}
	}
	if want := []string{
		"refs/heads/legion/LEGION-42", "refs/heads/main",
		"refs/remotes/origin/HEAD",
		"refs/remotes/origin/legion/LEGION-42", "refs/remotes/origin/legion/LEGION-42.task",
		"refs/remotes/origin/main",
	}; !slices.Equal(refs, want) {
		t.Fatalf("clone refs %q, want %q", refs, want)
	}
	wantFetch := []string{
		"+refs/heads/main:refs/remotes/origin/main",
		"+refs/heads/legion/LEGION-42*:refs/remotes/origin/legion/LEGION-42*",
		"^refs/heads/legion/LEGION-420*", "^refs/heads/legion/LEGION-421*",
		"^refs/heads/legion/LEGION-422*", "^refs/heads/legion/LEGION-423*",
		"^refs/heads/legion/LEGION-424*", "^refs/heads/legion/LEGION-425*",
		"^refs/heads/legion/LEGION-426*", "^refs/heads/legion/LEGION-427*",
		"^refs/heads/legion/LEGION-428*", "^refs/heads/legion/LEGION-429*",
	}
	if got, want := strings.Split(v.git(t, gitDir, "config", "--get-all", "remote.origin.fetch"), "\n"), wantFetch; !slices.Equal(got, want) {
		t.Fatalf("remote.origin.fetch = %q, want %q", got, want)
	}
	if got := v.git(t, gitDir, "config", "--get", "remote.origin.tagopt"); got != "--no-tags" {
		t.Fatalf("remote.origin.tagopt = %q, want --no-tags", got)
	}
	command := exec.Command(v.realJJ, "config", "get", "remotes.origin.fetch-tags", "-R", v.clone())
	command.Dir = v.root
	command.Env = fixtureenv.Isolated(t.TempDir())
	for name, value := range v.env {
		command.Env = append(command.Env, name+"="+value)
	}
	output, err := command.Output()
	if err != nil {
		t.Fatalf("jj config get remotes.origin.fetch-tags: %v", err)
	}
	if got := strings.TrimSpace(string(output)); got != "~*" {
		t.Fatalf("remotes.origin.fetch-tags = %q, want ~*", got)
	}
	for _, object := range []string{cold, tag} {
		cmd := exec.Command(v.env["WINIT_REAL_GIT"], "--git-dir="+filepath.Join(v.clone(), ".git"), "cat-file", "-e", object)
		cmd.Env = v.runner(t).Env
		if err := cmd.Run(); err == nil {
			t.Errorf("clone retains object %s outside the default and issue refs", object)
		}
	}
}

// The configured wildcard refspecs match an absent issue branch and a branch GitHub deleted after
// provisioning, so a role's plain fetch never turns either normal lifecycle state into a failure.
func TestWorkspaceInitPlainFetchesTolerateAbsentIssueBranches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		branch bool
		delete bool
	}{
		{name: "not pushed"},
		{name: "deleted after provision", branch: true, delete: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t).withRemote(t, "main")
			if tc.branch {
				v.commitAddingAFile(t, v.env["WINIT_REMOTE"], "refs/heads/main", "refs/heads/legion/LEGION-42", "issue.txt", "issue\n")
			}
			v.provisionEnv()
			code, _, stderr := v.run(v.args("LEGION-42"))
			if code != 0 {
				t.Fatalf("provision exit %d, stderr %q", code, stderr)
			}
			if tc.delete {
				v.git(t, "--git-dir="+v.env["WINIT_REMOTE"], "update-ref", "-d", "refs/heads/legion/LEGION-42")
			}
			// The fixture remote replaces GitHub only for these role commands. Their persisted
			// refspecs stay exactly as provisioning wrote them.
			v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "config", "remote.origin.url", v.env["WINIT_REMOTE"])
			environment := fixtureenv.Isolated(t.TempDir())
			for name, value := range v.env {
				environment = append(environment, name+"="+value)
			}
			git := exec.Command(v.env["WINIT_REAL_GIT"], "--git-dir="+filepath.Join(v.clone(), ".git"), "fetch")
			git.Dir, git.Env = v.root, environment
			if output, err := git.CombinedOutput(); err != nil {
				t.Fatalf("plain git fetch: %v\n%s", err, output)
			}
			jj := exec.Command(v.realJJ, "--config=git.executable-path="+v.env["WINIT_REAL_GIT"], "git", "fetch", "-R", v.clone())
			jj.Dir, jj.Env = v.root, environment
			if output, err := jj.CombinedOutput(); err != nil {
				t.Fatalf("plain jj git fetch: %v\n%s", err, output)
			}
			remoteIssue := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "for-each-ref", "--format=%(refname)", "refs/remotes/origin/legion/LEGION-42")
			if remoteIssue != "" {
				t.Fatalf("plain fetch added issue remote ref %q", remoteIssue)
			}
		})
	}
}

// A current cache streams its default branch into the clone's .git directory; GitHub then supplies
// only this issue's branch. No object unique to an unrelated branch or tag reaches the pod. The
// summary line follows the line that says /tar was the source because this cache serves no /packs.
func TestWorkspaceInitProvisionStreamsANarrowedRepositoryCache(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	cache, length := v.narrowedCacheTarServer(t)
	remote := v.env["WINIT_REMOTE"]
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/legion/LEGION-42", "issue.txt", "issue\n")
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/cold/x", "cold.txt", "cold\n")
	v.git(t, "--git-dir="+remote, "tag", "-a", "v1", "-m", "version", "refs/heads/cold/x")
	cold := v.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/cold/x")
	tag := v.git(t, "--git-dir="+remote, "rev-parse", "v1^{tag}")
	v.provisionEnv()
	v.env[cacheURLEnv] = cache
	v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken)

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	line := regexp.MustCompile(`(?m)^` + regexp.QuoteMeta(notServedLine) + `workspace-init: ([0-9,]+) bytes from the repository cache ` + regexp.QuoteMeta(cache) + ` in .+, its history verified in .+; [0-9,]+ bytes from GitHub for the delta \([0-9]+ refs\)$`)
	match := line.FindStringSubmatch(withoutStepLines(stdout))
	if match == nil {
		t.Fatalf("stdout %q, want /tar as the source, then the cache stream and GitHub delta", stdout)
	}
	if got := printedBytes(t, match[1]); got != int64(length) {
		t.Fatalf("cache bytes %d, want tar length %d", got, length)
	}
	gitDir := "--git-dir=" + filepath.Join(v.clone(), ".git")
	if got := v.git(t, gitDir, "rev-parse", "refs/remotes/origin/legion/LEGION-42"); got == "" {
		t.Fatal("the clone has no remote issue branch fetched after the cache stream")
	}
	for _, object := range []string{cold, tag} {
		command := exec.Command(v.env["WINIT_REAL_GIT"], gitDir, "cat-file", "-e", object)
		command.Env = v.runner(t).Env
		if err := command.Run(); err == nil {
			t.Errorf("clone retains object %s outside the cache default and issue delta", object)
		}
	}
}

// A cache wait must not leave the GitHub transfer holding the token that provision read before the
// wait. The first health answer is intentionally from an earlier cache release, without its narrow
// capability; it rewrites the mounted token before the next ready answer. The fill's read of the
// repository's object format, before the wait, presents the token as it stood then.
func TestWorkspaceInitProvisionRenewsTheTokenAfterWaitingForTheCache(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	const (
		oldToken = "ghs_before_cache_wait"
		newToken = "ghs_after_cache_wait"
	)
	if err := os.WriteFile(v.token, []byte(oldToken+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cache, _ := v.cacheTarServer(t, cacheFault{afterFirstHealth: func() {
		if err := os.WriteFile(v.token, []byte(newToken+"\n"), 0o600); err != nil {
			panic(err)
		}
	}})
	v.provisionEnv()
	v.env[cacheURLEnv] = cache
	v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken)

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q", code, stdout, stderr)
	}
	credential, err := os.ReadFile(v.credentialLog)
	if err != nil {
		t.Fatal(err)
	}
	// The first line is the read of the object format; every transfer from GitHub after the wait
	// presents the renewed token alone.
	lines := strings.Split(strings.TrimSpace(string(credential)), "\n")
	if len(lines) < 2 || !strings.HasSuffix(lines[0], " "+oldToken) || slices.ContainsFunc(lines[1:], func(line string) bool { return !strings.HasSuffix(line, " "+newToken) }) {
		t.Fatalf("GitHub credentials %q, want the token read before the cache wait on the format read alone, and only the token minted after the wait from then on", credential)
	}
	if strings.Contains(stdout+stderr, oldToken) {
		t.Fatalf("output exposed the token read before the cache wait: stdout %q stderr %q", stdout, stderr)
	}
}

// Admission may record a default branch after GitHub changed its HEAD. When both branches remain,
// the issue starts at its recorded default and Jujutsu tracks that remote bookmark as well as the
// current default.
func TestWorkspaceInitProvisionTracksTheRecordedDefaultAfterGitHubChangesHead(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	remote := v.env["WINIT_REMOTE"]
	v.commitAddingAFile(t, remote, "refs/heads/main", "refs/heads/release", "release.txt", "release\n")
	release := v.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/release")
	v.provisionEnv()

	args := v.args("LEGION-42")
	for index, value := range args {
		if value == v.defaultBranch {
			args[index] = "release"
		}
	}
	code, _, stderr := v.run(args)
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	workspaceDir := v.workspace("LEGION-42")
	if parent := v.jj(t, "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", workspaceDir); parent != release {
		t.Fatalf("workspace parent %s, want recorded release default %s", parent, release)
	}
	if tracked := v.jj(t, "bookmark", "list", "--tracked", "exact:release", "-T", `name ++ "@" ++ remote ++ "\n"`, "--ignore-working-copy", "-R", v.clone()); !strings.Contains(tracked, "release@origin") {
		t.Fatalf("tracked release bookmarks %q, want release@origin", tracked)
	}
}

// A clone the fill makes leaves origin/HEAD naming GitHub's default branch, as a clone from GitHub
// does, so jj's trunk() resolves to that branch's tip when it is named neither main nor master nor
// trunk. Without origin/HEAD, `jj git init --colocate` sets no trunk() alias and trunk() is the
// root commit.
func TestWorkspaceInitProvisionSetsTrunkToTheDefaultBranch(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "develop")
	remote := v.env["WINIT_REMOTE"]
	develop := v.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/develop")
	v.provisionEnv()

	code, _, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if head := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "symbolic-ref", "refs/remotes/origin/HEAD"); head != "refs/remotes/origin/develop" {
		t.Fatalf("origin/HEAD names %q, want refs/remotes/origin/develop", head)
	}
	// jj keeps the repository's own configuration, the trunk() alias its init writes among it, in
	// the config home the provision ran with, so the read takes the provision's environment.
	command := exec.Command(v.realJJ, "log", "-r", "trunk()", "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", v.clone())
	command.Dir = v.root
	command.Env = fixtureenv.Isolated(t.TempDir())
	for name, value := range v.env {
		command.Env = append(command.Env, name+"="+value)
	}
	output, err := command.Output()
	if err != nil {
		t.Fatalf("jj log -r trunk(): %v", err)
	}
	if trunk := strings.TrimSpace(string(output)); trunk != develop {
		t.Fatalf("trunk() is %s, want develop's tip %s", trunk, develop)
	}
}

// workspace-init's lines and its failures pass the URL rule. A repository cache that cannot be
// reached is logged on stdout while `provision` waits for it, and named on stderr in the failure the
// wait ends in, each time with the error of the ask (workspace's askCache), which quotes
// LEGION_REPOSITORY_CACHE_URL with its user name and its query. The product writes each line
// through redact.Writer; the expectation is redact.URLCredentials of the same text, read from the
// rule and never written out here, and neither the user name nor the query reaches the init log.
// A cache that is never ready is a cause outside the issue's volume, so `provision` exits
// workspace.InitExitOutsideVolume. The wait reads and sleeps on the clock of the volume's process
// (issueVolume.proc), whose waits pass at once: on the process's own clock it would last
// workspace.CacheWaitTimeout.
func TestWorkspaceInitProvisionWritesNoURLCredentials(t *testing.T) {
	t.Parallel()
	// A remote, whose listing gives the clone its object format before the fill waits on the cache.
	v := newIssueVolume(t).withRemote(t, "main")
	// An address nothing listens on, so every ask of the cache fails at its dial.
	cache := testport.Refused(t)
	v.provisionEnv()
	v.env[cacheURLEnv] = "http://legion-reader@" + cache + "/widgets?token=planted-query-token-7"
	v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, cmdCacheToken)
	clock := v.instantClock()

	code, stdout, stderr := v.answered(t, "the provisioning of LEGION-42", v.args("LEGION-42"))
	cacheURL := v.env[cacheURLEnv]
	shown := redact.URLCredentials(cacheURL)
	// The ask is GET <cache>/healthz (internal/workspace's cacheNotReady), and Go's error quotes
	// that URL, so the rule is given the line as the product writes it, the route included.
	if want := redact.URLCredentials("workspace-init: waiting for the repository cache " + cacheURL + " to be ready: Get \"" + cacheURL + "/healthz\": "); !strings.HasPrefix(withoutStepLines(stdout), want) {
		t.Errorf("stdout %q, want the wait logged as %q", stdout, want)
	}
	if want := "the repository cache " + shown + " was not ready within " + workspace.CacheWaitTimeout.String(); code != workspace.InitExitOutsideVolume || !strings.Contains(stderr, want) {
		t.Errorf("exit %d, stderr %q; want %d naming %q", code, stderr, workspace.InitExitOutsideVolume, want)
	}
	for _, credential := range []string{"legion-reader", "planted-query-token-7"} {
		if strings.Contains(stdout+stderr, credential) {
			t.Errorf("workspace-init provision wrote stdout %q and stderr %q, which hold %q", stdout, stderr, credential)
		}
	}
	if len(clock.waits) == 0 {
		t.Errorf("the wait for the cache slept on no wait of the volume's clock")
	}
}

// The two transient failures a production fetch met from GitHub, as git prints them: an HTTP/2
// stream GitHub cancelled mid-pack, and a 408 on the pack request.
const (
	curl92Failure = "error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8)\n" +
		"fatal: early EOF\n" +
		"fatal: fetch-pack: invalid index-pack output\n"
	http408Failure = "error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408\n" +
		"fatal: expected 'packfile'\n"
)

// A fetch from GitHub that fails transiently is run again after a backoff wait on the clock of the
// volume's process (issueVolume.proc), each failure logged on stdout as one line, until one
// succeeds and fills the clone.
func TestWorkspaceInitProvisionRetriesATransientFetchFailure(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	attempts := v.failFetches(t, 128, curl92Failure, http408Failure)
	clock := v.instantClock()
	v.provisionEnv()

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q, stdout %q", code, stderr, stdout)
	}
	want := "workspace-init: fetch attempt 1 failed; retrying in 5s: error: RPC failed; curl 92 HTTP/2 stream 7 was not closed cleanly: CANCEL (err 8) | fatal: early EOF | fatal: fetch-pack: invalid index-pack output\n" +
		"workspace-init: fetch attempt 2 failed; retrying in 15s: error: RPC failed; HTTP 408 curl 22 The requested URL returned error: 408 | fatal: expected 'packfile'\n"
	rest, retried := strings.CutPrefix(withoutStepLines(stdout), want)
	if !retried || !strings.HasPrefix(rest, "workspace-init: no repository cache named: fetched the default branch of acme/widgets from GitHub (") {
		t.Fatalf("stdout %q, want %q then the fill from GitHub", stdout, want)
	}
	if stderr != "" {
		t.Fatalf("stderr %q, want nothing", stderr)
	}
	if got := fetchAttempts(t, attempts); got != 3 {
		t.Fatalf("git fetched %d times, want 3", got)
	}
	if waits := clock.waits; !slices.Equal(waits, []time.Duration{5 * time.Second, 15 * time.Second}) {
		t.Fatalf("provision waited %v, want 5s then 15s", waits)
	}
	if main := v.git(t, "--git-dir="+filepath.Join(v.clone(), ".git"), "log", "-1", "--format=%s", "refs/heads/main"); main != "seed" {
		t.Fatalf("the clone's main is %q, want the remote's", main)
	}
	if entries, err := os.ReadDir(v.tmp); err != nil || len(entries) != 0 {
		t.Fatalf("TMPDIR holds %v (%v) after provision returned, want its credential gone", entries, err)
	}
}

// Neither a retried attempt's log line nor the final failure carries the provisioning token, even
// where git echoes it: internal/workspace writes the token as *** wherever git echoed it, and the
// product then writes the line through redact.Writer, which removes a URL's userinfo whole. The
// expectation is redact.URLCredentials of the scrubbed line, read from the rule and never written
// out here.
func TestWorkspaceInitProvisionLogsNoToken(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	const (
		unreachable = "fatal: unable to access 'https://x-access-token:@TOKEN@@github.com/acme/widgets/': Failed to connect to github.com port 443 after 127010 ms: Couldn't connect to server\n"
		invalid     = "remote: Invalid username or token @TOKEN@."
		refused     = "fatal: Authentication failed for 'https://x-access-token:@TOKEN@@github.com/acme/widgets/'"
	)
	v.failFetches(t, 128, unreachable, invalid+"\n"+refused+"\n")
	// scrubbed is a line the fake git writes (the token it was handed in place of @TOKEN@) as
	// internal/workspace hands it on: the token as ***, its scrub (remote.scrub,
	// fetchCredential.scrub), which the package exports nothing to read from.
	scrubbed := func(line string) string { return strings.ReplaceAll(line, "@TOKEN@", "***") }
	v.instantClock()
	v.provisionEnv()

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != workspace.InitExitOutsideVolume {
		t.Fatalf("exit %d, stderr %q; want %d", code, stderr, workspace.InitExitOutsideVolume)
	}
	if strings.Contains(stdout+stderr, provisionToken) {
		t.Fatalf("provision logged the provisioning token:\nstdout %q\nstderr %q", stdout, stderr)
	}
	// The user name git's URL carries, which the rule removes with the token.
	if strings.Contains(stdout+stderr, "x-access-token") {
		t.Fatalf("provision logged the URL's user name:\nstdout %q\nstderr %q", stdout, stderr)
	}
	if want := redact.URLCredentials("workspace-init: fetch attempt 1 failed; retrying in 5s: " + scrubbed(unreachable)); withoutStepLines(stdout) != want {
		t.Fatalf("stdout %q, want %q besides the step lines", stdout, want)
	}
	for _, says := range []string{scrubbed(invalid), redact.URLCredentials(scrubbed(refused))} {
		if !strings.Contains(stderr, says) {
			t.Fatalf("stderr %q, want it to name %q", stderr, says)
		}
	}
}

// `provision` exits 3 (workspace.InitExitOutsideVolume) for a cause outside the issue's volume,
// which a new volume does not cure, and 1 for every other failure: the runtime keeps a kept volume
// for the first and replaces it for the second. Each failing git prints git's own output, the
// lines internal/workspace reads in gitFailures.
//
// The fill's fetch from GitHub exits 3 when it fails with an HTTP status, a host that did not
// resolve, a pack stream cut with no cause line, a credential GitHub refused or a repository GitHub
// did not find, when a read of the provisioning token before a retry fails, and when it runs past
// the bound of its stage, the bound of the volume's process (issueVolume.proc's fetchBound;
// workspace.FetchTimeout in production). It exits 1 for curl 23, a write to the volume that
// failed, and for a bad object in the clone. A repository cache that is never ready, or that
// refuses the /tar request, exits 3. A cache tar whose write to the volume fails inside the copy,
// or whose pack fails its checksum, exits 1. The refusals before the volume, a bad flag among them,
// are TestWorkspaceInitRefusesBeforeTouchingTheVolume's.
func TestWorkspaceInitProvisionExitsThreeForAFailureOutsideTheVolume(t *testing.T) {
	t.Parallel()
	const access = "fatal: unable to access 'https://github.com/acme/widgets/': "
	// failing has every fetch from GitHub fail with stderr and status.
	failing := func(status int, stderr string) func(*testing.T, *issueVolume, *instantClock) {
		return func(t *testing.T, v *issueVolume, _ *instantClock) {
			v.failFetches(t, status, slices.Repeat([]string{stderr}, 6)...)
		}
	}
	// fromCache is a fill from a repository cache of the volume's remote with fault, to which the
	// fill presents token for the tar.
	fromCache := func(fault cacheFault, token string) func(*testing.T, *issueVolume, *instantClock) {
		return func(t *testing.T, v *issueVolume, _ *instantClock) {
			cache, _ := v.cacheTarServer(t, fault)
			v.env[cacheURLEnv] = cache
			v.env[repocache.CacheTokenFileEnv] = writeCacheToken(t, token)
		}
	}
	// timedOut is how the error of a transfer that ran out of its time begins: its git command,
	// whose first flags are the four pack settings (workspace.PackWindowConfig) as `-c` pairs.
	timedOut := "command timed out: git"
	for _, pair := range workspace.PackWindowConfig() {
		timedOut += " -c " + pair[0] + "=" + pair[1]
	}
	timedOut += " --git-dir="
	for _, tc := range []struct {
		name string
		// prepare sets up the volume's git, its cache, the clock and the bound.
		prepare func(t *testing.T, v *issueVolume, clock *instantClock)
		code    int
		says    string
		// then, when set, checks what provision left.
		then func(t *testing.T, v *issueVolume)
	}{
		{name: "a 403", prepare: failing(128, "remote: Write access to repository not granted.\n"+access+"The requested URL returned error: 403\n"),
			code: 3, says: "The requested URL returned error: 403"},
		{name: "a host that did not resolve", prepare: failing(128, access+"Could not resolve host: github.com\n"),
			code: 3, says: "fetch attempt 5 failed, and the fetch retries a fetch at most 4 times"},
		{name: "a pack stream cut with no cause line", prepare: failing(128, "fetch-pack: unexpected disconnect while reading sideband packet\nfatal: early EOF\nfatal: fetch-pack: invalid index-pack output\n"),
			code: 3, says: "fatal: early EOF"},
		{name: "a credential GitHub refused", prepare: failing(128, "remote: Invalid username or token. Password authentication is not supported for Git operations.\nfatal: Authentication failed for 'https://github.com/acme/widgets/'\n"),
			code: 3, says: "fatal: Authentication failed for 'https://github.com/acme/widgets/'"},
		{name: "a repository GitHub did not find", prepare: failing(128, "remote: Repository not found.\nfatal: repository 'https://github.com/acme/widgets/' not found\n"),
			code: 3, says: "remote: Repository not found."},
		{name: "a write of received data that failed", prepare: failing(128, "error: RPC failed; curl 23 Failed writing received data to disk/application\n"),
			code: 1, says: "curl 23 Failed writing received data to disk/application"},
		{name: "a bad object in the clone", prepare: func(t *testing.T, v *issueVolume, clock *instantClock) {
			failing(1, "fatal: bad object refs/jj/keep/1111111111111111111111111111111111111111\nerror: file://"+v.env["WINIT_REMOTE"]+" did not send all necessary objects\n")(t, v, clock)
		}, code: 1, says: "fatal: bad object refs/jj/keep/1111111111111111111111111111111111111111"},
		{name: "an attempt that runs out of its time", prepare: func(t *testing.T, v *issueVolume, _ *instantClock) {
			// The fetch from GitHub sleeps past any test binary's deadline, so only the bound's
			// stop ends it: a stop a loaded machine makes late still comes before the sleep ends.
			v.env["WINIT_FETCH_SLEEP"] = "86400"
			v.proc.fetchBound = time.Second
		}, code: 3, says: timedOut},
		{name: "a read of the provisioning token before a retry that fails", prepare: func(t *testing.T, v *issueVolume, clock *instantClock) {
			failing(128, http408Failure)(t, v, clock)
			clock.atFirstWait = func() {
				if err := os.Remove(v.token); err != nil {
					t.Error(err)
				}
			}
		}, code: 3, says: "fetch attempt 2: read the provisioning token: "},
		{name: "a repository cache that is never ready", prepare: fromCache(cacheFault{notReady: true}, cmdCacheToken),
			code: 3, says: "was not ready within " + workspace.CacheWaitTimeout.String()},
		{name: "a repository cache that refuses the tar", prepare: fromCache(cacheFault{}, "another-cache's-token"),
			code: 3, says: "/tar answered 401 Unauthorized"},
		{name: "a cache entry whose write fails inside the copy", prepare: func(t *testing.T, v *issueVolume, clock *instantClock) {
			if info, err := os.Stat("/dev/full"); err != nil || info.Mode()&os.ModeCharDevice == 0 {
				t.Skipf("this case writes a cache entry to Linux's /dev/full, which this system does not have (%v)", err)
			}
			fromCache(cacheFault{fullPack: true}, cmdCacheToken)(t, v, clock)
		}, code: 1, says: "no space left on device", then: func(t *testing.T, v *issueVolume) {
			if info, err := os.Stat("/dev/full"); err != nil || info.Mode()&os.ModeCharDevice == 0 {
				t.Errorf("/dev/full is %v (%v) after provision, want the device the link named", info, err)
			}
			parent := filepath.Dir(v.clone())
			entries, err := os.ReadDir(parent)
			var staging []string
			prefix := filepath.Base(v.clone()) + ".clone-"
			for _, entry := range entries {
				if strings.HasPrefix(entry.Name(), prefix) {
					staging = append(staging, filepath.Join(parent, entry.Name()))
				}
			}
			if err != nil || len(staging) != 0 {
				t.Errorf("provision left %q (%v) beside the clone", staging, err)
			}
		}},
		{name: "a pack that fails its checksum", prepare: fromCache(cacheFault{damagedPack: true}, cmdCacheToken),
			code: 1, says: "which does not verify"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			v := newIssueVolume(t).withRemote(t, "main")
			clock := v.instantClock()
			tc.prepare(t, v, clock)
			v.provisionEnv()
			code, stdout, stderr := v.answered(t, "workspace-init provision ("+tc.name+")", v.args("LEGION-42"))
			if code != tc.code || !strings.Contains(stderr, tc.says) {
				t.Fatalf("exit %d, stderr %q, stdout %q; want %d naming %q", code, stderr, stdout, tc.code, tc.says)
			}
			if _, err := os.Stat(filepath.Join(v.clone(), ".jj")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the failed provision left a clone in place (%v)", err)
			}
			if tc.then != nil {
				tc.then(t, v)
			}
		})
	}
}

func TestWorkspaceInitProvisionGoesThroughTheOperatorsFrontAndNeverAroundIt(t *testing.T) {
	t.Parallel()
	refused := newIssueVolume(t).withRemote(t, "main")
	remote := refused.env["WINIT_REMOTE"]
	gitHub := fixturegit.NewGitHubStandIn(t, remote, false, provisionToken)
	front := newGitFront(t, gitHub)
	route, asked := front.route(t)
	standInCA, err := os.ReadFile(envValue(gitHub.Env, "GIT_SSL_CAINFO"))
	if err != nil {
		t.Fatal(err)
	}
	bundle := filepath.Join(t.TempDir(), "trusted.pem")
	if err := os.WriteFile(bundle, slices.Concat(standInCA, front.CA), 0o600); err != nil {
		t.Fatal(err)
	}

	refused.routedThrough(t, gitHub, route, bundle)
	refusedClock := refused.instantClock()
	code, stdout, stderr := refused.answered(t, "the provisioning behind a front that does not forward", refused.args("LEGION-42"))
	if code != workspace.InitExitOutsideVolume ||
		!strings.Contains(stderr, "unable to access '"+front.URL+"/acme/widgets/': The requested URL returned error: 503") ||
		!strings.Contains(stderr, "remote: "+frontBackendSays) {
		t.Fatalf("exit %d, stderr %q, stdout %q; want %d naming the front's 503 and its serving backend's %q", code, stderr, stdout, workspace.InitExitOutsideVolume, frontBackendSays)
	}
	answers, failures := front.since(0)
	if failures != "" {
		t.Errorf("the front failed: %s", failures)
	}
	if len(answers) == 0 || len(answers) != len(refusedClock.waits)+1 {
		t.Errorf("the front answered %d requests over the provision's %d retries, want one for each attempt", len(answers), len(refusedClock.waits))
	}
	for _, answer := range answers {
		if answer != (frontAnswer{backend: http.StatusServiceUnavailable, status: http.StatusServiceUnavailable}) {
			t.Errorf("with forwarding off the front answered %+v, want its serving backend's 503, unforwarded, to a request carrying no credential", answer)
		}
	}
	if served := front.served.Load(); served != int64(len(answers)) {
		t.Errorf("the serving backend answered %d requests and the front %d, want the backend asked for each", served, len(answers))
	}
	if attempts, presented := gitHub.AttemptCount(), gitHub.Presented(); attempts != 0 || len(presented) != 0 {
		t.Errorf("GitHub took %d transfers and %d credentials with forwarding off, want none: the provision went around the front", attempts, len(presented))
	}
	if calls := logLines(t, asked); calls != nil {
		t.Errorf("the front's credential helper was asked for %q, want nothing: no answer challenged git", calls)
	}
	if _, err := os.Stat(filepath.Join(refused.clone(), ".jj")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the refused provision left a clone in place (%v)", err)
	}

	front.forward.Store(true)
	before, servedBefore := len(answers), front.served.Load()
	filled := newIssueVolume(t).routedThrough(t, gitHub, route, bundle)
	clock := filled.instantClock()
	code, stdout, stderr = filled.answered(t, "the provisioning behind a front that forwards", filled.args("LEGION-42"))
	dir := filled.workspace("LEGION-42")
	logged := withoutStepLines(stdout)
	if code != 0 || !strings.HasPrefix(logged, "workspace-init: no repository cache named: fetched the default branch of acme/widgets from GitHub (") ||
		!strings.HasSuffix(logged, "workspace-init: "+dir+" on legion/LEGION-42 from main\n") {
		t.Fatalf("exit %d, stderr %q, stdout %q; want the fill from GitHub first, then %s on legion/LEGION-42", code, stderr, stdout, dir)
	}
	if len(clock.waits) != 0 {
		t.Errorf("provision waited %v, want no retry: the front answered its backend's miss itself", clock.waits)
	}
	head := filled.git(t, "--git-dir="+remote, "rev-parse", "refs/heads/main")
	if parent := filled.jj(t, "log", "-r", "@-", "--no-graph", "-T", "commit_id", "--ignore-working-copy", "-R", dir); parent != head {
		t.Errorf("the workspace's @- is %s, want the remote's main %s", parent, head)
	}
	answers, failures = front.since(before)
	if failures != "" {
		t.Errorf("the front failed: %s", failures)
	}
	if len(answers) == 0 {
		t.Fatal("the front answered no request, want every transfer of the provision")
	}
	credentials, challenged := 0, false
	for _, answer := range answers {
		if answer.backend != http.StatusServiceUnavailable || !answer.forwarded {
			t.Errorf("with forwarding on the front answered %+v, want each request forwarded after its serving backend's 503", answer)
		}
		if answer.password == "" {
			challenged = challenged || answer.status == http.StatusUnauthorized
			continue
		}
		credentials++
		if answer.password != provisionToken || answer.status != http.StatusOK {
			t.Errorf("the front forwarded %+v, want the provisioning token, answered 200", answer)
		}
	}
	if !challenged {
		t.Errorf("GitHub challenged none of the requests the front forwarded %+v, want git asked for a credential by GitHub's 401", answers)
	}
	if calls := logLines(t, asked); len(calls) == 0 {
		t.Error("the front's credential helper was never asked, want it to answer GitHub's challenge")
	}
	if served := front.served.Load() - servedBefore; served != int64(len(answers)) {
		t.Errorf("the serving backend answered %d requests and the front %d, want the backend asked for each first", served, len(answers))
	}
	// GitHub records every credential it is sent, so one the front did not forward is a transfer
	// that went around it.
	if presented := gitHub.Presented(); len(presented) != credentials {
		t.Errorf("GitHub took %d credentials and the front forwarded %d, want the same", len(presented), credentials)
	}
	gitHub.TokensPresented(t, provisionToken)
}

const frontBackendSays = "the serving backend holds no copy of acme/widgets"

type gitFront struct {
	// URL is the front's https base URL.
	URL string
	// CA is the PEM certificate the front's TLS presents.
	CA      []byte
	forward atomic.Bool
	served  atomic.Int64

	backend  string
	client   *http.Client
	gitHub   *httputil.ReverseProxy
	failures testlog.Buffer
	mu       sync.Mutex
	answers  []frontAnswer
}

type frontAnswer struct {
	backend   int
	forwarded bool
	password  string
	status    int
}

type frontAnswerKey struct{}

func newGitFront(t *testing.T, gitHub *fixturegit.GitHubStandIn) *gitFront {
	t.Helper()
	f := &gitFront{}
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		f.served.Add(1)
		http.Error(w, frontBackendSays, http.StatusServiceUnavailable)
	}))
	t.Cleanup(backend.Close)
	f.backend = backend.URL
	f.client = &http.Client{Transport: &http.Transport{}}
	t.Cleanup(f.client.CloseIdleConnections)
	proxy, err := url.Parse(envValue(gitHub.Env, "https_proxy"))
	if err != nil {
		t.Fatal(err)
	}
	ca, err := os.ReadFile(envValue(gitHub.Env, "GIT_SSL_CAINFO"))
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	if !roots.AppendCertsFromPEM(ca) {
		t.Fatalf("the GitHub stand-in's CA %q holds no certificate", ca)
	}
	toGitHub := &http.Transport{Proxy: http.ProxyURL(proxy), TLSClientConfig: &tls.Config{RootCAs: roots}}
	t.Cleanup(toGitHub.CloseIdleConnections)
	f.gitHub = &httputil.ReverseProxy{
		Rewrite:   func(r *httputil.ProxyRequest) { r.SetURL(&url.URL{Scheme: "https", Host: "github.com"}) },
		Transport: toGitHub,
		// GitHub's status is recorded before the front writes it, so the record is whole by the
		// time git reads the answer and the provision returns.
		ModifyResponse: func(answer *http.Response) error {
			f.answeredByGitHub(answer.Request, answer.StatusCode, nil)
			return nil
		},
		ErrorHandler: func(w http.ResponseWriter, r *http.Request, err error) {
			f.answeredByGitHub(r, http.StatusBadGateway, err)
			http.Error(w, err.Error(), http.StatusBadGateway)
		},
		ErrorLog: log.New(&f.failures, "", 0),
	}
	server := httptest.NewTLSServer(f)
	t.Cleanup(server.Close)
	f.URL = server.URL
	f.CA = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})
	return f
}

func (f *gitFront) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	_, password, _ := r.BasicAuth()
	// The front reads the whole body before it asks anyone, so it asks neither to approve the body
	// before it is sent.
	r.Header.Del("Expect")
	body, err := io.ReadAll(r.Body)
	var fromBackend *http.Response
	if err == nil {
		fromBackend, err = f.askBackend(r, body)
	}
	if err != nil {
		f.record(frontAnswer{password: password, status: http.StatusBadGateway}, err)
		http.Error(w, err.Error(), http.StatusBadGateway)
		return
	}
	defer fromBackend.Body.Close()
	if fromBackend.StatusCode != http.StatusServiceUnavailable || !f.forward.Load() {
		f.record(frontAnswer{backend: fromBackend.StatusCode, password: password, status: fromBackend.StatusCode}, nil)
		maps.Copy(w.Header(), fromBackend.Header)
		w.WriteHeader(fromBackend.StatusCode)
		_, _ = io.Copy(w, fromBackend.Body)
		return
	}
	index := f.record(frontAnswer{backend: fromBackend.StatusCode, forwarded: true, password: password}, nil)
	r.Body, r.ContentLength, r.TransferEncoding = io.NopCloser(bytes.NewReader(body)), int64(len(body)), nil
	f.gitHub.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), frontAnswerKey{}, index)))
}

func (f *gitFront) askBackend(r *http.Request, body []byte) (*http.Response, error) {
	ask, err := http.NewRequestWithContext(r.Context(), r.Method, f.backend+r.URL.RequestURI(), bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	ask.Header = r.Header.Clone()
	return f.client.Do(ask)
}

func (f *gitFront) record(answer frontAnswer, failure error) int {
	if failure != nil {
		fmt.Fprintln(&f.failures, failure)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers = append(f.answers, answer)
	return len(f.answers) - 1
}

func (f *gitFront) answeredByGitHub(r *http.Request, status int, failure error) {
	if failure != nil {
		fmt.Fprintln(&f.failures, failure)
	}
	index, ok := r.Context().Value(frontAnswerKey{}).(int)
	if !ok {
		fmt.Fprintf(&f.failures, "GitHub answered %s %s, which the front did not record\n", r.Method, r.URL)
		return
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.answers[index].status = status
}

func (f *gitFront) since(n int) ([]frontAnswer, string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.answers[n:]), f.failures.String()
}

func (f *gitFront) route(t *testing.T) (route, asked string) {
	t.Helper()
	dir := t.TempDir()
	route, asked = filepath.Join(dir, "route"), filepath.Join(dir, "asked")
	helper := filepath.Join(dir, "credential")
	script := `#!/bin/sh
[ "$1" = get ] || exit 0
path=
while IFS= read -r line && [ -n "$line" ]; do
	case "$line" in path=*) path=${line#path=} ;; esac
done
printf '%s\n' "$path" >> '` + asked + `'
printf 'protocol=https\nhost=github.com\npath=%s\n\n' "$path" | GIT_TERMINAL_PROMPT=0 git credential fill
`
	if err := execfile.Write(helper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	config := "[url \"" + f.URL + "/\"]\n\tinsteadOf = https://github.com/\n" +
		"[credential \"" + f.URL + "\"]\n\tuseHttpPath = true\n\thelper = " + helper + "\n"
	if err := os.WriteFile(route, []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	return route, asked
}

// The GitHub stand-in stays reachable without the front, so a bypass would make the control succeed.
func (v *issueVolume) routedThrough(t *testing.T, gitHub *fixturegit.GitHubStandIn, route, bundle string) *issueVolume {
	t.Helper()
	tools := filepath.Join(t.TempDir(), "bin")
	if err := os.Mkdir(tools, 0o700); err != nil {
		t.Fatal(err)
	}
	for name, target := range map[string]string{"git": v.env["WINIT_REAL_GIT"], "jj": v.realJJ} {
		if err := os.Symlink(target, filepath.Join(tools, name)); err != nil {
			t.Fatal(err)
		}
	}
	v.env["PATH"] = tools + string(filepath.ListSeparator) + os.Getenv("PATH")
	v.env["https_proxy"] = envValue(gitHub.Env, "https_proxy")
	// The stand-in's proxy tunnels every CONNECT to the stand-in, whatever host it names, so git
	// reaches the front without it.
	v.env["no_proxy"], v.env["NO_PROXY"] = "127.0.0.1", "127.0.0.1"
	// git takes GIT_SSL_CAINFO over any http.sslCAInfo an include sets, so this one store trusts
	// both the front and github.com.
	v.env["GIT_SSL_CAINFO"] = bundle
	v.env["GIT_CONFIG_COUNT"], v.env["GIT_CONFIG_KEY_0"], v.env["GIT_CONFIG_VALUE_0"] = "1", "include.path", route
	v.provisionEnv()
	return v
}
