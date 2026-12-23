package workspace

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const testTimeout = 30 * time.Second

const workspaceTestParallelism = 8

func TestMain(m *testing.M) {
	if err := flag.Set("test.parallel", strconv.Itoa(workspaceTestParallelism)); err != nil {
		fmt.Fprintf(os.Stderr, "TestMain: set this package's default -parallel: %v\n", err)
		os.Exit(1)
	}
	fixtureenv.MustGuard()
	os.Exit(runUnderAHomeOfThePackagesOwn(m))
}

func TestRunnerBoundsPrivateStdout(t *testing.T) {
	t.Parallel()
	shell, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	run := NewRunnerIn(procgroup.NoReaper, []string{"LC_ALL=C"}, CommandTimeout, map[string]string{"sh": shell})
	command := func(script string, limit int64) (Result, error) {
		return run.Run(t.Context(), Command{
			Argv:        []string{"sh", "-c", script},
			Dir:         t.TempDir(),
			Timeout:     10 * time.Second,
			stdoutLimit: limit,
		})
	}
	t.Run("at its limit", func(t *testing.T) {
		result, err := command("printf read", int64(len("read")))
		if err != nil {
			t.Fatal(err)
		}
		if got := string(result.stdoutBytes); got != "read" {
			t.Fatalf("bounded stdout = %q, want the command's output", got)
		}
	})
	t.Run("past its limit", func(t *testing.T) {
		started := time.Now()
		result, err := command("printf read; sleep 4", int64(len("read")-1))
		if !errors.Is(err, errCommandStdoutTooLarge) {
			t.Fatalf("overflow = %v, want the stdout limit refusal", err)
		}
		if result.Stdout != "" || result.stdoutBytes != nil {
			t.Fatal("overflow retained partial stdout")
		}
		if time.Since(started) >= 2*time.Second {
			t.Fatal("stdout limit did not cancel the command")
		}
	})
}

func runUnderAHomeOfThePackagesOwn(m *testing.M) int {
	home, err := os.MkdirTemp("", "legion-test-home")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(home)
	templates, err := os.MkdirTemp("", "legion-test-remotes")
	if err != nil {
		fmt.Fprintln(os.Stderr, "TestMain:", err)
		return 1
	}
	defer os.RemoveAll(templates)
	seedTemplates.root = templates
	for _, entry := range fixtureenv.Home(home) {
		key, value, _ := strings.Cut(entry, "=")
		if err := os.Setenv(key, value); err != nil {
			fmt.Fprintln(os.Stderr, "TestMain:", err)
			return 1
		}
	}
	return testwait.Run(m)
}

func setupEnvironment() []string {
	return fixtureenv.Isolated(os.Getenv("HOME"))
}

type recordingRunner struct {
	t           *testing.T
	remote      string
	timeout     time.Duration
	tools       map[string]string
	othersBound time.Duration

	mu             sync.Mutex
	commands       []Command
	killClone      bool
	failReadTree   bool
	beforeLsRemote func()
}

func (r *recordingRunner) Timeout() time.Duration { return r.timeout }

func (r *recordingRunner) Run(ctx context.Context, command Command) (Result, error) {
	r.mu.Lock()
	r.commands = append(r.commands, Command{
		Argv:    append([]string(nil), command.Argv...),
		Env:     append([]string(nil), command.Env...),
		Dir:     command.Dir,
		Timeout: command.Timeout,
	})
	r.mu.Unlock()

	if r.killClone && isClone(command.Argv) {
		destination := command.Argv[len(command.Argv)-1]
		if err := os.MkdirAll(filepath.Join(destination, ".jj"), 0o755); err != nil {
			return Result{}, fmt.Errorf("create partial clone: %w", err)
		}
		return Result{ExitCode: 137, Stderr: "clone interrupted"}, nil
	}
	if r.failReadTree && command.Argv[0] == "git" && slices.Contains(command.Argv, "read-tree") {
		return Result{ExitCode: 1, Stderr: "forced read-tree failure for test"}, nil
	}
	if r.beforeLsRemote != nil && command.Argv[0] == "git" && slices.Contains(command.Argv, "ls-remote") {
		r.beforeLsRemote()
	}

	actual := command
	actual.Argv = append([]string(nil), command.Argv...)
	if r.othersBound > 0 && !isCheckout(actual.Argv) {
		actual.Timeout = r.othersBound
	}
	if isClone(actual.Argv) {
		actual.Argv[len(actual.Argv)-2] = r.remote
	}
	if len(actual.Argv) > 2 && actual.Argv[0] == "git" && (slices.Contains(actual.Argv, "fetch") || slices.Contains(actual.Argv, "ls-remote")) {
		for i, arg := range actual.Argv {
			if strings.HasPrefix(arg, "https://github.com/acme/") {
				actual.Argv[i] = "file://" + r.remote
			}
		}
	}
	return NewRunnerIn(procgroup.NoReaper, merge(os.Environ(), testIdentity), r.timeout, r.tools).Run(ctx, actual)
}

var testIdentity = []string{"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid"}

func (r *recordingRunner) Calls() []Command {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]Command(nil), r.commands...)
}

// isClone is whether argv is the shared clone's `jj git clone [<options>] <remote> <destination>`.
func isClone(argv []string) bool {
	return len(argv) >= 5 && argv[0] == "jj" && argv[1] == "git" && argv[2] == "clone"
}

func testTools(t *testing.T) map[string]string {
	t.Helper()
	tools := map[string]string{}
	dir := t.TempDir()
	for _, tool := range []string{"git", "jj"} {
		path, err := exec.LookPath(tool)
		if err != nil {
			t.Fatalf("provisioning's tests drive a real %s: %v", tool, err)
		}
		tools[tool] = fileTransportWrapper(t, dir, tool, path)
	}
	return tools
}

func fileTransportWrapper(t *testing.T, dir, name, path string) string {
	t.Helper()
	wrapper := filepath.Join(dir, name)
	script := "#!/bin/sh\n[ -z \"${GIT_ALLOW_PROTOCOL+set}\" ] || export GIT_ALLOW_PROTOCOL=\"$GIT_ALLOW_PROTOCOL:file\"\nexec " + shellprefix.Literal(path) + " \"$@\"\n"
	if err := execfile.Write(wrapper, []byte(script), 0o700); err != nil {
		t.Fatal(err)
	}
	return wrapper
}

func localBareRemote(t *testing.T) string {
	t.Helper()
	return seedRemote(t, t.TempDir(), "main")
}

func seedRemote(t *testing.T, root, defaultBranch string) string {
	t.Helper()
	remote := filepath.Join(root, "remote.git")
	runSetup(t, root, "cp", "-a", seedTemplate(t, defaultBranch), remote)
	return remote
}

var seedTemplates struct {
	sync.Mutex
	root    string
	remotes map[string]string
}

func seedTemplate(t *testing.T, defaultBranch string) string {
	t.Helper()
	seedTemplates.Lock()
	defer seedTemplates.Unlock()
	if remote, ok := seedTemplates.remotes[defaultBranch]; ok {
		return remote
	}
	if seedTemplates.root == "" {
		t.Fatal("TestMain made no directory for the seeded remotes' templates")
	}
	root, err := os.MkdirTemp(seedTemplates.root, "seed")
	if err != nil {
		t.Fatal(err)
	}
	remote := filepath.Join(root, "remote.git")
	runSetup(t, root, fixturegit.InitBare(remote, defaultBranch)...)

	seed := filepath.Join(root, "seed")
	runSetup(t, root, fixturegit.JJInit(seed, true)...)
	runSetup(t, root, "jj", "bookmark", "set", jjString(defaultBranch), "-R", seed)
	runSetup(t, root, "jj", "git", "remote", "add", "origin", remote, "-R", seed)
	runSetup(t, root, "jj", "git", "push", "--remote", "origin", "--bookmark", "exact:"+jjString(defaultBranch), "--allow-empty-description", "-R", seed)
	if seedTemplates.remotes == nil {
		seedTemplates.remotes = map[string]string{}
	}
	seedTemplates.remotes[defaultBranch] = remote
	return remote
}

func runSetup(t *testing.T, dir string, argv ...string) string {
	t.Helper()
	return runSetupWith(t, dir, nil, argv...)
}

func runSetupWith(t *testing.T, dir string, env []string, argv ...string) string {
	t.Helper()
	return fixturegit.Runner{TB: t, Env: setupEnvironment()}.
		With(env...).
		Raw(dir, argv...)
}

func fromOrigin(t *testing.T, run *recordingRunner, dir string, argv ...string) string {
	t.Helper()
	return runSetupWith(t, dir, []string{"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=url." + run.remote + ".insteadOf", "GIT_CONFIG_VALUE_0=https://github.com/acme/widgets"}, argv...)
}

func newLocalRunner(t *testing.T) *recordingRunner {
	t.Helper()
	return newLocalRunnerOnBranch(t, "main")
}

func newLocalRunnerOnBranch(t *testing.T, defaultBranch string) *recordingRunner {
	t.Helper()
	return &recordingRunner{t: t, remote: seedRemote(t, t.TempDir(), defaultBranch), timeout: testTimeout, tools: testTools(t)}
}

func provisionRequest(t *testing.T) Request {
	t.Helper()
	state := filepath.Join(t.TempDir(), "legion state")
	return Request{
		StateDir:         state,
		Repo:             ghrepo.MustParse("acme/widgets"),
		Issue:            "WIDGETS-42",
		DefaultBranch:    "main",
		CredentialHelper: GitHubCredentialHelper,
		Source:           FromGitHub(staticToken("test-installation-token"), state),
		Log:              func(line string) { t.Logf("provisioning logged: %s", line) },
	}
}

func TestProvisionStartsAtADefaultBranchWithASlash(t *testing.T) {
	t.Parallel()
	run := newLocalRunnerOnBranch(t, "release/v7.1")
	req := provisionRequest(t)
	req.DefaultBranch = "release/v7.1"
	working, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if working.DefaultBranch != "release/v7.1" {
		t.Errorf("the workspace's default branch is %q, want release/v7.1", working.DefaultBranch)
	}
	if parent, head := commitOf(t, working.Dir, "@-"), commitOf(t, working.Clone, "release/v7.1@origin"); parent != head {
		t.Errorf("the workspace's @- is %s, want release/v7.1's %s", parent, head)
	}
	if bookmark := commitOf(t, working.Clone, "present("+jjString(working.Bookmark)+")"); bookmark != "" {
		t.Errorf("the issue's bookmark is on %s, want no bookmark while origin has no issue branch", bookmark)
	}
	for _, call := range run.Calls() {
		for _, arg := range call.Argv {
			if arg == "main" || strings.Contains(arg, jjString("main")) || strings.HasPrefix(arg, "main@") || strings.HasSuffix(arg, ":main") {
				t.Errorf("a command named main: %q", call.Argv)
			}
		}
	}
}

func TestProvisionStartsAtADefaultBranchWhoseNameJJWouldParse(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ branch, decoy string }{
		{"release#stable", "release"},
		{"release%2Fstable", "release/stable"},
		{"release|stable", "release"},
		{`say"hi`, "say"},
	} {
		t.Run(tc.branch, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunnerOnBranch(t, tc.branch)
			decoy := pushRemoteBranch(t, run.remote, tc.decoy, "decoy.txt")
			provision := func(what string) Workspace {
				t.Helper()
				req := provisionRequest(t)
				req.StateDir = filepath.Join(filepath.Dir(run.remote), "legion state")
				req.Source = FromGitHub(staticToken("test-installation-token"), req.StateDir)
				req.DefaultBranch = tc.branch
				working, err := Provision(context.Background(), run, req)
				if err != nil {
					t.Fatalf("%s: Provision at %q: %v", what, tc.branch, err)
				}
				head := strings.TrimSpace(runSetup(t, filepath.Dir(run.remote), "git", "--git-dir="+run.remote, "rev-parse", "refs/heads/"+tc.branch))
				if parent := commitOf(t, working.Dir, "@-"); parent != head {
					t.Fatalf("%s: the workspace's @- is %s, want %q's head %s (the decoy %q is %s)", what, parent, tc.branch, head, tc.decoy, decoy)
				}
				return working
			}

			first := provision("first provisioning")
			runSetup(t, first.Clone, "jj", "workspace", "forget", filepath.Base(first.Dir), "--ignore-working-copy", "-R", first.Clone)
			if err := os.RemoveAll(first.Dir); err != nil {
				t.Fatal(err)
			}
			pushRemoteBranch(t, run.remote, tc.branch, "moved.txt")
			provision("provisioning after the workspace was lost")
		})
	}
}

func TestProvisionRequiresADefaultBranch(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	req.DefaultBranch = ""
	if _, err := Provision(context.Background(), run, req); err == nil || err.Error() != "workspace default branch is required" || len(run.Calls()) != 0 {
		t.Fatalf("Provision = %v after %d commands, want the refusal and none", err, len(run.Calls()))
	}
}

func TestProvisionRefusesARequestWithNoOneWayToTheRepository(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		edit func(*Request)
		want string
	}{
		{"a token and no credential directory", func(r *Request) { r.Source = FromGitHub(staticToken("test-installation-token"), "") }, "workspace credential directory is required"},
		{"no token", func(r *Request) { r.Source = FromGitHub(nil, r.StateDir) }, "workspace provisioning token is required"},
		{"no repository source", func(r *Request) { r.Source = nil }, "workspace request names no repository source"},
		{"no log", func(r *Request) { r.Log = nil }, "workspace request names no log"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			tc.edit(&req)
			if _, err := Provision(context.Background(), run, req); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Provision = %v, want a refusal naming %q", err, tc.want)
			}
			if calls := run.Calls(); len(calls) != 0 {
				t.Errorf("Provision ran %#v before refusing", calls)
			}
			if _, err := os.Stat(req.StateDir); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("Provision touched the state directory before refusing: %v", err)
			}
		})
	}
}

func TestEnsureRepoCloneDoesNotDisarmTheCallersWorkingDirectory(t *testing.T) {
	run := newLocalRunner(t)
	cwd := t.TempDir()
	t.Chdir(cwd)
	config := filepath.Join(cwd, "config.toml")
	if err := os.WriteFile(config, []byte("[user]\nname = \"caller\"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	clone := filepath.Join(t.TempDir(), "clone")

	if err := ensureRepoClone(context.Background(), run, clock.Real(), clone, run.remote, remote{}); err != nil {
		t.Fatalf("ensureRepoClone: %v", err)
	}
	if _, err := os.Stat(config); err != nil {
		t.Errorf("jj git clone removed %s from its caller's working directory: %v", config, err)
	}
	if _, err := os.Stat(filepath.Join(clone, ".jj")); err != nil {
		t.Errorf("ensureRepoClone did not complete %s: %v", clone, err)
	}
}

func TestCloneAndWorkspaceCommandBuildersRefuseAnEmptyDirectory(t *testing.T) {
	t.Parallel()
	if _, err := onClone("", "log", "-r", "@"); err == nil || !strings.Contains(err.Error(), "clone directory is required") {
		t.Errorf("onClone with an empty clone = %v, want a refusal", err)
	}
	run := newLocalRunner(t)
	if _, err := RunCheckedIn(context.Background(), run, Workspace{}, []string{"jj", "log", "-r", "@"}); err == nil || !strings.Contains(err.Error(), "workspace directory is required") {
		t.Errorf("RunCheckedIn with an empty workspace = %v, want a refusal", err)
	}
	if _, err := RunCheckedIn(context.Background(), run, Workspace{Dir: t.TempDir()}, []string{"jj", "log", "-r", "@"}); err == nil || !strings.Contains(err.Error(), "clone directory is required") {
		t.Errorf("RunCheckedIn with an empty clone = %v, want a refusal", err)
	}
	if calls := run.Calls(); len(calls) != 0 {
		t.Errorf("empty Location checks ran %#v", calls)
	}
}

func TestProvisionRefusesASymlinkedWorkspaceLayoutBeforeCreatingAnything(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	request.Issue = "WIDGETS-43"
	workspace, err := Location(request.StateDir, request.Repo, request.Issue)
	if err != nil {
		t.Fatal(err)
	}
	parent := filepath.Dir(workspace.Dir)
	if err := os.MkdirAll(filepath.Dir(parent), 0o755); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Symlink(outside, parent); err != nil {
		t.Fatal(err)
	}

	_, err = Provision(context.Background(), run, request)
	if err == nil || !strings.Contains(err.Error(), parent+" is a symlink") {
		t.Fatalf("Provision through a symlinked workspace layout = %v, want a refusal naming %s", err, parent)
	}
	if calls := run.Calls(); len(calls) != 0 {
		t.Errorf("Provision ran %#v before refusing the symlinked layout", calls)
	}
	if _, err := os.Stat(filepath.Join(outside, filepath.Base(workspace.Dir))); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("Provision created %s outside the layout: %v", workspace.Dir, err)
	}
}

func commandEnv(command Command, key string) string {
	prefix := key + "="
	for _, entry := range command.Env {
		if strings.HasPrefix(entry, prefix) {
			return strings.TrimPrefix(entry, prefix)
		}
	}
	return ""
}

func commandWith(argv []string, prefix ...string) bool {
	if len(prefix) > 0 && prefix[0] == "git" && len(argv) > 0 && argv[0] == "git" {
		for len(argv) > 2 && argv[1] == "-c" {
			argv = slices.Concat(argv[:1], argv[3:])
		}
	}
	if len(argv) < len(prefix) {
		return false
	}
	for index, value := range prefix {
		if argv[index] != value {
			return false
		}
	}
	return true
}

func findCall(t *testing.T, calls []Command, prefix ...string) Command {
	t.Helper()
	for _, call := range calls {
		if commandWith(call.Argv, prefix...) {
			return call
		}
	}
	t.Fatalf("no command begins %q in %#v", prefix, calls)
	return Command{}
}

func assertCredentialedEnvironment(t *testing.T, command Command) {
	t.Helper()
	assertCredentialedEnvironmentBounded(t, command, testTimeout)
}

func assertCredentialedEnvironmentBounded(t *testing.T, command Command, timeout time.Duration) {
	t.Helper()
	if commandEnv(command, "LEGION_PROVISIONING_TOKEN_FILE") == "" {
		t.Errorf("%q has no token file pointer", command.Argv)
	}
	for _, entry := range command.Env {
		if strings.Contains(entry, "test-installation-token") {
			t.Errorf("%q carries the token value in its environment: %s", command.Argv, entry)
		}
	}
	if command.Timeout != timeout {
		t.Errorf("command timeout = %s, want %s", command.Timeout, timeout)
	}
}

func requireCheckedOut(t *testing.T, working Workspace) {
	t.Helper()
	if listed := strings.TrimSpace(runSetup(t, working.Dir, "jj", "sparse", "list", "-R", working.Dir)); listed != "." {
		t.Errorf("the workspace's sparse patterns are %q, want the whole tree (.)", listed)
	}
	files := strings.Fields(runSetup(t, working.Dir, "jj", "file", "list", "-R", working.Dir))
	want := strings.Fields(runSetup(t, working.Clone, "jj", "file", "list", "-r", "main@origin", "--ignore-working-copy", "-R", working.Clone))
	if !slices.Equal(files, want) || len(want) == 0 {
		t.Errorf("the workspace holds %q, want the default branch's files %q", files, want)
	}
}

type tokenProbe struct {
	Runner
	dir string
	mu  sync.Mutex
	ran []string
}

func (p *tokenProbe) Run(ctx context.Context, command Command) (Result, error) {
	entries, err := os.ReadDir(p.dir)
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		return Result{}, err
	}
	tokenPresent := false
	for _, entry := range entries {
		if matched, _ := filepath.Match("provisioning-credential-*", entry.Name()); !matched {
			continue
		}
		if _, err := os.Stat(filepath.Join(p.dir, entry.Name(), "token")); err == nil {
			tokenPresent = true
		} else if !errors.Is(err, os.ErrNotExist) {
			return Result{}, err
		}
	}
	p.mu.Lock()
	p.ran = append(p.ran, fmt.Sprintf("%s token=%t", strings.Join(command.Argv, " "), tokenPresent))
	p.mu.Unlock()
	return p.Runner.Run(ctx, command)
}

func TestProvisionWritesTheTokenFileAfterUpdatingAStaleWorkspace(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("first provision: %v", err)
	}
	probe := &tokenProbe{Runner: run, dir: req.StateDir}
	if _, err := Provision(context.Background(), probe, req); err != nil {
		t.Fatalf("second provision: %v", err)
	}
	var updated, fetched bool
	for _, ran := range probe.ran {
		switch {
		case strings.HasPrefix(ran, "jj workspace update-stale "):
			updated = true
			if !strings.HasSuffix(ran, "token=false") {
				t.Errorf("%s: the token file already existed", ran)
			}
		case strings.HasPrefix(ran, "jj git fetch "):
			fetched = true
			if !strings.HasSuffix(ran, "token=true") {
				t.Errorf("%s: the fetch ran without its token file", ran)
			}
		}
	}
	if !updated || !fetched {
		t.Fatalf("the second provision ran no update-stale or no fetch: %q", probe.ran)
	}
}

func TestProvisionClonesThroughTemporarySiblingWithCredentialReset(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)

	workspace, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}

	clone := findCall(t, run.Calls(), "jj", "git", "clone")
	if got, want := clone.Argv[3], "https://github.com/acme/widgets"; got != want {
		t.Errorf("clone remote = %q, want %q", got, want)
	}
	if clone.Argv[4] == filepath.Join(req.StateDir, "repos", "github.com", "acme", "widgets") {
		t.Errorf("clone landed at final path %q instead of a temporary sibling", clone.Argv[4])
	}
	if !strings.HasPrefix(clone.Argv[4], filepath.Join(req.StateDir, "repos", "github.com", "acme", "widgets")+".clone-") {
		t.Errorf("clone target = %q, want temporary sibling", clone.Argv[4])
	}
	assertCredentialedEnvironmentBounded(t, clone, clone.Timeout)
	if clone.Timeout > CloneTimeout || clone.Timeout < CloneTimeout-time.Minute {
		t.Errorf("the clone was given %s, want what remained of one %s CloneTimeout from its start", clone.Timeout, CloneTimeout)
	}
	// The read of the remote's format before the clone runs in the clone's still-empty temporary
	// sibling, under the clone's credential and what remained of its CloneTimeout, with discovery
	// stopped at the clone's parent.
	read := findCall(t, run.Calls(), "git", "ls-remote", "--symref")
	if read.Dir != clone.Argv[4] || commandEnv(read, "GIT_CEILING_DIRECTORIES") != filepath.Dir(clone.Argv[4]) {
		t.Errorf("the format read ran in %s under GIT_CEILING_DIRECTORIES=%q, want the clone's temporary sibling %s under its parent", read.Dir, commandEnv(read, "GIT_CEILING_DIRECTORIES"), clone.Argv[4])
	}
	assertCredentialedEnvironmentBounded(t, read, read.Timeout)
	if read.Timeout > CloneTimeout || read.Timeout < CloneTimeout-time.Minute {
		t.Errorf("the format read was given %s, want what remained of one %s CloneTimeout", read.Timeout, CloneTimeout)
	}
	fetch := findCall(t, run.Calls(), "jj", "git", "fetch")
	assertCredentialedEnvironment(t, fetch)

	if want := filepath.Join(req.StateDir, "repos", "github.com", "acme", "widgets"); workspace.Dir == want {
		t.Errorf("workspace Dir = clone directory %q", workspace.Dir)
	}
	if _, err := os.Stat(filepath.Join(req.StateDir, "repos", "github.com", "acme", "widgets", ".jj")); err != nil {
		t.Fatalf("shared clone was not renamed into place: %v", err)
	}
	if _, err := os.Stat(workspace.Dir); err != nil {
		t.Fatalf("workspace was not created: %v", err)
	}
	if workspace.Bookmark != "legion/WIDGETS-42" {
		t.Errorf("bookmark = %q", workspace.Bookmark)
	}
	if tokenFile := commandEnv(clone, "LEGION_PROVISIONING_TOKEN_FILE"); tokenFile != "" {
		if _, err := os.Stat(tokenFile); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("provisioning token file remains after clone: %v", err)
		}
	}
	if bookmark := commitOf(t, workspace.Dir, "present("+jjString(workspace.Bookmark)+")"); bookmark != "" {
		t.Errorf("the new workspace has an issue bookmark at %s before origin has that branch", bookmark)
	}
}

func TestTheFormatReadOfACloneDiscoversNoRepositoryAboveIt(t *testing.T) {
	t.Parallel()
	for _, path := range []string{"tmux", "issue pod"} {
		t.Run(path, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			req := provisionRequest(t)
			if path == "issue pod" {
				req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			}
			located, err := Location(req.StateDir, req.Repo, req.Issue)
			if err != nil {
				t.Fatal(err)
			}
			beside := filepath.Dir(located.Clone)
			if err := os.MkdirAll(beside, 0o700); err != nil {
				t.Fatal(err)
			}
			runSetup(t, beside, "git", "init", "--quiet", beside)
			runSetup(t, beside, "git", "config", "url.file:///nowhere/.insteadOf", "file://")
			if out, err := (fixturegit.Runner{TB: t, Env: setupEnvironment()}).Try(beside, "git", "ls-remote", "--symref", "file://"+run.remote, "HEAD"); err == nil {
				t.Fatalf("control: a listing run beside the clone read %q, want the planted repository's configuration to send it nowhere", out)
			}
			if _, err := Provision(context.Background(), run, req); err != nil {
				t.Fatalf("Provision with a repository planted beside the clone: %v", err)
			}
		})
	}
}

func staticToken(token string) func() (string, error) {
	return func() (string, error) { return token, nil }
}

func TestProvisionKilledCloneLeavesNoFinalDirectory(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	run.killClone = true
	req := provisionRequest(t)

	if _, err := Provision(context.Background(), run, req); err == nil {
		t.Fatal("Provision succeeded after its clone was killed")
	}

	final := filepath.Join(req.StateDir, "repos", "github.com", "acme", "widgets")
	if _, err := os.Stat(final); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("interrupted clone left final directory: %v", err)
	}
	parent := filepath.Dir(final)
	entries, err := os.ReadDir(parent)
	if err != nil {
		t.Fatalf("read clone parent: %v", err)
	}
	for _, entry := range entries {
		if strings.HasPrefix(entry.Name(), "widgets.clone-") {
			t.Errorf("interrupted clone left temporary sibling %q", entry.Name())
		}
	}
}

func TestProvisionForgetsRegisteredMissingWorkspace(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("initial provision: %v", err)
	}
	if err := os.RemoveAll(workspace.Dir); err != nil {
		t.Fatalf("remove workspace directory: %v", err)
	}

	before := len(run.Calls())
	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("re-provision registered missing workspace: %v", err)
	}
	findCall(t, run.Calls()[before:], "jj", "workspace", "forget")
	if _, err := os.Stat(workspace.Dir); err != nil {
		t.Fatalf("missing workspace was not re-added: %v", err)
	}
}

func TestProvisionKeepsWorkspaceWhenFetchDeletesMergedBookmark(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("initial provision: %v", err)
	}
	clone := filepath.Join(req.StateDir, "repos", "github.com", "acme", "widgets")
	if err := os.WriteFile(filepath.Join(workspace.Dir, "feature.txt"), []byte("merged work\n"), 0o644); err != nil {
		t.Fatalf("write worker change: %v", err)
	}
	runSetup(t, workspace.Dir, "jj", "status")
	runSetup(t, workspace.Dir, "jj", "bookmark", "create", workspace.Bookmark, "-r", "@")
	commit := strings.TrimSpace(runSetup(t, workspace.Dir, "jj", "log", "-r", workspace.Bookmark, "--no-graph", "-T", "commit_id"))
	runSetup(t, clone, "jj", "git", "push", "--remote", "origin", "--bookmark", workspace.Bookmark, "--allow-empty-description")
	runSetup(t, req.StateDir, "git", "--git-dir="+run.remote, "branch", "-D", workspace.Bookmark)

	if _, err := Provision(context.Background(), run, req); err != nil {
		t.Fatalf("provision after remote branch deletion: %v", err)
	}
	reads, writes := 0, 0
	for _, call := range run.Calls() {
		if commandWith(call.Argv, "jj", "config", "get") && len(call.Argv) > 3 && call.Argv[3] == "git.abandon-unreachable-commits" {
			reads++
		}
		if commandWith(call.Argv, "jj", "config", "set") && len(call.Argv) > 4 && call.Argv[4] == "git.abandon-unreachable-commits" {
			writes++
		}
	}
	if reads != 2 || writes != 1 {
		t.Errorf("abandon-unreachable setting operations = %d reads, %d writes; want 2 reads and 1 write", reads, writes)
	}
	if _, err := os.Stat(filepath.Join(workspace.Dir, "feature.txt")); err != nil {
		t.Fatalf("fetch deleting bookmark lost working-copy content: %v", err)
	}
	if listed := strings.TrimSpace(runSetup(t, clone, "jj", "log", "-r", "bookmarks(exact:"+workspace.Bookmark+")", "--no-graph", "-T", "commit_id")); listed != "" {
		t.Errorf("bookmark remains after merged branch deletion: %s", listed)
	}
	ancestors := runSetup(t, workspace.Dir, "jj", "log", "-r", "ancestors(@)", "--no-graph", "-T", "commit_id")
	if !strings.Contains(ancestors, commit) {
		t.Errorf("working copy no longer descends from merged commit %s: %s", commit, ancestors)
	}
}

func TestRemoveForgetsTheWorkspace(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	workspace, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if err := Remove(context.Background(), run, workspace, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, err := os.Stat(workspace.Dir); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("workspace remains after Remove: %v", err)
	}
}

func TestRemoveAbandonsItsOwnCommitsNotARefNamedWithOne(t *testing.T) {
	t.Parallel()
	for _, ref := range []string{"bookmark", "tag"} {
		t.Run(ref, func(t *testing.T) {
			t.Parallel()
			run := newLocalRunner(t)
			otherRequest := provisionRequest(t)
			otherRequest.Issue = "WIDGETS-41"
			other, err := Provision(context.Background(), run, otherRequest)
			if err != nil {
				t.Fatalf("provision the other workspace: %v", err)
			}
			request := otherRequest
			request.Issue = "WIDGETS-42"
			closing, err := Provision(context.Background(), run, request)
			if err != nil {
				t.Fatalf("provision: %v", err)
			}
			runSetup(t, other.Dir, "jj", "commit", "-m", "the other workspace's work")
			runSetup(t, other.Dir, "jj", "bookmark", "set", other.Bookmark, "-r", "@-")
			kept := commitOf(t, other.Dir, "@-")
			runSetup(t, closing.Dir, "jj", "new", "-m", "the closing workspace's own work")
			own := commitOf(t, closing.Dir, "@")
			runSetup(t, closing.Clone, "jj", ref, "set", own, "-r", kept, "-R", closing.Clone)
			if got := commitOf(t, closing.Clone, own); got != kept {
				t.Fatalf("a bare %s reads as %q, want the %s's commit %s", own, got, ref, kept)
			}

			if err := Remove(context.Background(), run, closing, nil); err != nil {
				t.Fatalf("remove: %v", err)
			}
			if at := commitOf(t, other.Clone, `bookmarks(exact:"`+other.Bookmark+`")`); at != kept {
				t.Errorf("the other workspace's bookmark %s is at %q, want its commit %s", other.Bookmark, at, kept)
			}
			if parent := commitOf(t, other.Dir, "@-"); parent != kept {
				t.Errorf("the other workspace's @- is %s, want its commit %s", parent, kept)
			}
			if hidden := strings.TrimSpace(runSetup(t, other.Clone, "jj", "log", "-r", "commit_id("+own+")", "--no-graph", "-T", "hidden", "--ignore-working-copy")); hidden != "true" {
				t.Errorf("the closing workspace's own commit %s reads hidden %q, want true: Remove abandons it", own, hidden)
			}
		})
	}
}

func TestProvisioningAndRemovalTouchOnlyTheirOwnGitWorktree(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	otherRequest := provisionRequest(t)
	otherRequest.Issue = "WIDGETS-41"
	other, err := Provision(context.Background(), run, otherRequest)
	if err != nil {
		t.Fatalf("provision the other workspace: %v", err)
	}
	if locked := gitWorktreeLocks(t, other.Clone); !locked[other.Dir] {
		t.Errorf("provisioning left the new workspace's git worktree unlocked: %v", locked)
	}
	unlockGitWorktree(t, other.Clone, other.Dir)
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Rename(other.Dir, elsewhere); err != nil {
		t.Fatal(err)
	}

	request := otherRequest
	request.Issue = "WIDGETS-42"
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if err := os.RemoveAll(workspace.Dir); err != nil {
		t.Fatal(err)
	}
	before := len(run.Calls())
	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("re-provision the registered missing workspace: %v", err)
	}
	findCall(t, run.Calls()[before:], "jj", "workspace", "forget")
	if locked := gitWorktreeLocks(t, workspace.Clone); !locked[workspace.Dir] {
		t.Errorf("the re-added workspace's git worktree is unlocked: %v", locked)
	}
	if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "rev-parse", "--show-toplevel")); got != workspace.Dir {
		t.Errorf("git in the re-added workspace answers %q, want %q", got, workspace.Dir)
	}
	if err := Remove(context.Background(), run, workspace, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if locked, registered := gitWorktreeLocks(t, workspace.Clone)[workspace.Dir]; registered {
		t.Errorf("Remove left the removed workspace's git worktree registered (locked: %v)", locked)
	}

	if err := os.Rename(elsewhere, other.Dir); err != nil {
		t.Fatal(err)
	}
	if got := strings.TrimSpace(runSetup(t, other.Dir, "git", "rev-parse", "--show-toplevel")); got != other.Dir {
		t.Errorf("git in the other workspace answers %q, want %q", got, other.Dir)
	}
}

func TestProvisionLocksAnExistingUnlockedWorkspace(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	unlockGitWorktree(t, workspace.Clone, workspace.Dir)
	before := len(run.Calls())
	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision the existing workspace: %v", err)
	}
	if slices.ContainsFunc(run.Calls()[before:], func(call Command) bool { return commandWith(call.Argv, "jj", "workspace", "add") }) {
		t.Fatalf("provisioning an existing workspace added it again")
	}
	if locked := gitWorktreeLocks(t, workspace.Clone); !locked[workspace.Dir] {
		t.Errorf("provisioning left the existing workspace's git worktree unlocked: %v", locked)
	}
}

func TestProvisionRecordsWhenItCreatedTheWorkspace(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	started := time.Now()
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	created, ok, err := Created(workspace.Dir)
	if err != nil || !ok || created.Before(started.Truncate(time.Millisecond)) || created.After(time.Now()) {
		t.Fatalf("Created = %v, %t, %v; want a record between %v and now", created, ok, err, started)
	}
	if status := runSetup(t, workspace.Dir, "jj", "status"); !strings.Contains(status, "The working copy has no changes") {
		t.Errorf("jj status in the new workspace = %q, want no change: the record is not the working copy's", status)
	}

	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision the existing workspace: %v", err)
	}
	if again, _, err := Created(workspace.Dir); err != nil || !again.Equal(created) {
		t.Errorf("Created after provisioning the existing workspace = %v, %v; want %v unchanged", again, err, created)
	}

	if err := Remove(context.Background(), run, workspace, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok, err := Created(workspace.Dir); ok || err != nil {
		t.Fatalf("Created of the removed workspace = %t, %v; want no record", ok, err)
	}
	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision the removed workspace again: %v", err)
	}
	if recreated, ok, err := Created(workspace.Dir); err != nil || !ok || !recreated.After(created) {
		t.Errorf("Created of the workspace created again = %v, %t, %v; want a record after %v", recreated, ok, err, created)
	}
}

func TestCreatedRefusesARecordThatIsNotOneInstant(t *testing.T) {
	t.Parallel()
	for name, plant := range map[string]func(t *testing.T, path string){
		"a symlink": func(t *testing.T, path string) {
			target := filepath.Join(t.TempDir(), "elsewhere")
			if err := os.WriteFile(target, []byte("2026-10-09T00:00:00Z\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(target, path); err != nil {
				t.Fatal(err)
			}
		},
		"a FIFO": func(t *testing.T, path string) {
			if err := syscall.Mkfifo(path, 0o644); err != nil {
				t.Fatal(err)
			}
		},
		"text": func(t *testing.T, path string) {
			if err := os.WriteFile(path, []byte("yesterday\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			if err := os.Mkdir(filepath.Join(dir, ".jj"), 0o755); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join(dir, ".jj", createdFile)
			plant(t, path)
			if _, ok, err := Created(dir); ok || err == nil || !strings.Contains(err.Error(), path) {
				t.Errorf("Created = %t, %v; want a refusal naming %s", ok, err, path)
			}
		})
	}
}

func TestProvisionExcludesTheCodegraphDirectoryFromEveryWorkspaceOfTheClone(t *testing.T) {
	run := newLocalRunner(t)
	t.Setenv("HOME", t.TempDir())
	request := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	excludePath := filepath.Join(workspace.Clone, ".git", "info", "exclude")
	body, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("read %s: %v", excludePath, err)
	}
	if !slices.Contains(strings.Split(string(body), "\n"), ".codegraph/") {
		t.Fatalf("%s = %q, want a \".codegraph/\" line", excludePath, body)
	}

	second := request
	second.Issue = "WIDGETS-91"
	if _, err := Provision(context.Background(), run, second); err != nil {
		t.Fatalf("provision a second issue on the same clone: %v", err)
	}
	after, err := os.ReadFile(excludePath)
	if err != nil {
		t.Fatalf("read %s after the second provisioning: %v", excludePath, err)
	}
	if string(after) != string(body) {
		t.Fatalf("%s changed on a second provisioning: %q -> %q", excludePath, body, after)
	}

	for _, dir := range []string{workspace.Dir, filepath.Join(filepath.Dir(workspace.Dir), "widgets-91")} {
		if err := os.Mkdir(filepath.Join(dir, ".codegraph"), 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, ".codegraph", ".gitignore"), []byte("*\n!.gitignore\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		status := runSetup(t, dir, "jj", "status")
		if strings.Contains(status, "codegraph") {
			t.Fatalf("jj status in %s = %q, want no .codegraph path tracked", dir, status)
		}
	}
}

func TestGitWorktreeEntriesThroughASymlinkedClone(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	if err := os.MkdirAll(filepath.Dir(request.StateDir), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(t.TempDir(), request.StateDir); err != nil {
		t.Fatal(err)
	}
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	physical, err := filepath.EvalSymlinks(workspace.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if physical == workspace.Dir {
		t.Fatalf("test setup: %s is not reached through the symlinked state directory", workspace.Dir)
	}
	if locked := gitWorktreeLocks(t, workspace.Clone); !locked[physical] {
		t.Errorf("provisioning left the workspace's git worktree unlocked: %v", locked)
	}
	if err := os.RemoveAll(workspace.Dir); err != nil {
		t.Fatal(err)
	}
	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("re-provision the registered missing workspace: %v", err)
	}
	if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "rev-parse", "--show-toplevel")); got != physical {
		t.Errorf("git in the re-added workspace answers %q, want %q", got, physical)
	}
	if err := Remove(context.Background(), run, workspace, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if locks := gitWorktreeLocks(t, workspace.Clone); len(locks) != 0 {
		t.Errorf("Remove left git worktrees registered: %v", locks)
	}
}

func TestGitWorktreeEntriesResolveACloneSymlinkOutsideTheWorkspace(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	realClone := filepath.Join(root, "real", "clone")
	runSetup(t, root, fixturegit.InitWorkTree(realClone, "main")...)
	if err := os.WriteFile(filepath.Join(realClone, "README"), []byte("seed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSetup(t, realClone, "git", "add", "README")
	runSetup(t, realClone, "git", "commit", "-m", "seed")

	logicalClone := filepath.Join(root, "logical", "clone")
	if err := os.MkdirAll(filepath.Dir(logicalClone), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realClone, logicalClone); err != nil {
		t.Fatal(err)
	}
	workspace := filepath.Join(root, "workspace", "widgets-42")
	if err := os.MkdirAll(filepath.Dir(workspace), 0o755); err != nil {
		t.Fatal(err)
	}
	runSetup(t, logicalClone, "git", "worktree", "add", "--detach", workspace, "HEAD")

	admin := filepath.Join(realClone, ".git", "worktrees")
	entries, err := os.ReadDir(admin)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 {
		t.Fatalf("git registered %d worktrees at %s, want 1", len(entries), admin)
	}
	entry := filepath.Join(admin, entries[0].Name())
	relative, err := filepath.Rel(entry, filepath.Join(workspace, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(entry, "gitdir"), []byte(relative+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	got, unread, err := gitWorktreeEntries(logicalClone, workspace)
	if err != nil || unread != nil {
		t.Fatalf("gitWorktreeEntries(%s, %s): %v (unread: %v)", logicalClone, workspace, err, unread)
	}
	if !slices.Equal(got, []string{entry}) {
		t.Errorf("gitWorktreeEntries(%s, %s) = %q, want %q", logicalClone, workspace, got, []string{entry})
	}
}

func TestProvisionRestoresALostGitWorktree(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	var logged []string
	request.Log = func(line string) { logged = append(logged, line) }
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if err := os.WriteFile(filepath.Join(workspace.Dir, "tracked.txt"), []byte("committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runSetup(t, workspace.Dir, "jj", "commit", "-m", "tracked")
	parent := strings.TrimSpace(runSetup(t, workspace.Dir, "jj", "log", "-r", "@-", "--no-graph", "-T", "commit_id"))
	if err := os.WriteFile(filepath.Join(workspace.Dir, "notes.txt"), []byte("in progress\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.RemoveAll(gitWorktreeAdmin(t, workspace.Dir)); err != nil {
		t.Fatal(err)
	}

	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision the workspace whose git worktree entry is gone: %v", err)
	}
	if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "rev-parse", "HEAD")); got != parent {
		t.Errorf("git HEAD in the restored workspace = %s, want the working copy's parent %s", got, parent)
	}
	if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "status", "--porcelain")); got != "?? notes.txt" {
		t.Errorf("git status in the restored workspace = %q, want only the uncommitted notes.txt", got)
	}
	if notes, err := os.ReadFile(filepath.Join(workspace.Dir, "notes.txt")); err != nil || string(notes) != "in progress\n" {
		t.Errorf("the working copy's notes.txt = %q, %v; want it untouched", notes, err)
	}
	if locked := gitWorktreeLocks(t, workspace.Clone); !locked[workspace.Dir] {
		t.Errorf("the restored git worktree is unlocked: %v", locked)
	}
	if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "restored it at "+parent) }) {
		t.Errorf("provisioning logged no restoration: %q", logged)
	}
}

func TestProvisionCleansUpAFailedRestore(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	admin := gitWorktreeAdmin(t, workspace.Dir)
	if err := os.RemoveAll(admin); err != nil {
		t.Fatal(err)
	}

	run.failReadTree = true
	if _, err := Provision(context.Background(), run, request); err == nil {
		t.Fatal("provision with a forced read-tree failure = <nil>, want it refused")
	}
	if _, statErr := os.Stat(admin); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the failed restore left %s behind: %v", admin, statErr)
	}
	run.failReadTree = false

	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision after the failed restore: %v", err)
	}
	if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "rev-parse", "--show-toplevel")); got != workspace.Dir {
		t.Errorf("git in the restored workspace answers %q, want %q", got, workspace.Dir)
	}
}

func TestProvisionRefusesAGitPointerOutsideTheClone(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	elsewhere := filepath.Join(t.TempDir(), "worktrees", "widgets-42")
	if err := os.WriteFile(filepath.Join(workspace.Dir, ".git"), []byte("gitdir: "+elsewhere+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err = Provision(context.Background(), run, request)
	if err == nil || !strings.Contains(err.Error(), "outside the shared clone's") {
		t.Fatalf("provision with a pointer outside the clone = %v, want it refused", err)
	}
	if _, statErr := os.Stat(elsewhere); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("provisioning created %s: %v", elsewhere, statErr)
	}
}

func TestProvisionRefusesAWorktreesSymlinkEscape(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	admin := gitWorktreeAdmin(t, workspace.Dir)
	worktreesDir := filepath.Dir(admin)
	if err := os.RemoveAll(worktreesDir); err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Mkdir(elsewhere, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, worktreesDir); err != nil {
		t.Fatal(err)
	}
	evil := filepath.Join(worktreesDir, "evil")
	if err := os.WriteFile(filepath.Join(workspace.Dir, ".git"), []byte("gitdir: "+evil+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	_, err = Provision(context.Background(), run, request)
	if err == nil || !strings.Contains(err.Error(), "outside the shared clone's") {
		t.Fatalf("provision through a symlinked worktrees directory = %v, want it refused", err)
	}
	entries, err := os.ReadDir(elsewhere)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 0 {
		t.Errorf("provisioning wrote into the symlinked-away directory: %v", entries)
	}
}

func TestProvisionRestoresCleanlyAfterAKillBetweenTheWrites(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	admin := gitWorktreeAdmin(t, workspace.Dir)
	if err := os.RemoveAll(admin); err != nil {
		t.Fatal(err)
	}
	stale := filepath.Join(filepath.Dir(admin), "."+filepath.Base(admin)+".restore-stale")
	if err := os.MkdirAll(stale, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stale, "HEAD"), []byte("stale\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision after a kill between the writes: %v", err)
	}
	if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "rev-parse", "--show-toplevel")); got != workspace.Dir {
		t.Errorf("git in the restored workspace answers %q, want %q", got, workspace.Dir)
	}
	if _, statErr := os.Stat(stale); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the stale temporary entry %s survived a successful restore: %v", stale, statErr)
	}
}

func TestProvisionRestoresAWorkspaceWithNoRealParentCommit(t *testing.T) {
	t.Parallel()
	clone := t.TempDir()
	runSetup(t, clone, fixturegit.JJInit(".", true)...)
	other := filepath.Join(t.TempDir(), "other")
	runSetup(t, clone, "jj", "workspace", "add", other, "-R", clone)
	admin := gitWorktreeAdmin(t, other)
	if err := os.RemoveAll(admin); err != nil {
		t.Fatal(err)
	}

	run := NewRunner(procgroup.NoReaper, testTimeout, testTools(t))
	var logged []string
	err := restoreGitWorktree(context.Background(), run, Workspace{Dir: other, Clone: clone}, func(line string) {
		logged = append(logged, line)
	})
	if err != nil {
		t.Fatalf("restore a workspace with no real parent commit: %v", err)
	}
	if got := strings.TrimSpace(runSetup(t, other, "git", "rev-parse", "--show-toplevel")); got != other {
		t.Errorf("git in the restored workspace answers %q, want %q", got, other)
	}
	headContent, err := os.ReadFile(filepath.Join(admin, "HEAD"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(headContent)) != rootHeadRef {
		t.Errorf("HEAD = %q, want %q", headContent, rootHeadRef)
	}
	if got := strings.TrimSpace(runSetup(t, other, "git", "status", "--porcelain")); got != "" {
		t.Errorf("git status in the restored workspace = %q, want empty", got)
	}
	if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "fresh, with no real commit yet") }) {
		t.Errorf("provisioning logged no restoration: %q", logged)
	}
}

func TestProvisionRestoreDoesNotCollideWithAWorkspaceNamedLikeItsTemporaryEntry(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	request := provisionRequest(t)
	workspace, err := Provision(context.Background(), run, request)
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if err := os.RemoveAll(gitWorktreeAdmin(t, workspace.Dir)); err != nil {
		t.Fatal(err)
	}

	colliding := request
	colliding.Issue = "WIDGETS-42.TMP"
	other, err := Provision(context.Background(), run, colliding)
	if err != nil {
		t.Fatalf("provision the colliding workspace: %v", err)
	}

	if _, err := Provision(context.Background(), run, request); err != nil {
		t.Fatalf("provision the workspace whose git worktree entry is gone: %v", err)
	}
	if got := strings.TrimSpace(runSetup(t, other.Dir, "git", "rev-parse", "--show-toplevel")); got != other.Dir {
		t.Errorf("git in the colliding workspace answers %q, want %q", got, other.Dir)
	}
}

func TestRemoveDeletesTheEntryACrashAfterTheForgetLeft(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	workspace, err := Provision(context.Background(), run, provisionRequest(t))
	if err != nil {
		t.Fatalf("provision: %v", err)
	}
	if err := os.RemoveAll(workspace.Dir); err != nil {
		t.Fatal(err)
	}
	runSetup(t, workspace.Clone, "jj", "workspace", "forget", filepath.Base(workspace.Dir), "--ignore-working-copy", "-R", workspace.Clone)
	if _, registered := gitWorktreeLocks(t, workspace.Clone)[workspace.Dir]; !registered {
		t.Fatal("the forget already removed the git worktree entry; the crash shape is not reproduced")
	}
	if err := Remove(context.Background(), run, workspace, nil); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if locks := gitWorktreeLocks(t, workspace.Clone); len(locks) != 0 {
		t.Errorf("Remove left git worktrees registered: %v", locks)
	}
}

func unlockGitWorktree(t *testing.T, clone, dir string) {
	t.Helper()
	if err := os.Remove(filepath.Join(gitWorktreeAdmin(t, dir), "locked")); err != nil && !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	locks := gitWorktreeLocks(t, clone)
	if locked, registered := locks[dir]; !registered || locked {
		t.Fatalf("git does not report %s registered and unlocked after unlocking it: %v", dir, locks)
	}
}

func gitWorktreeAdmin(t *testing.T, dir string) string {
	t.Helper()
	pointer, err := os.ReadFile(filepath.Join(dir, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	admin, ok := strings.CutPrefix(strings.TrimSpace(string(pointer)), "gitdir: ")
	if !ok {
		t.Fatalf("%s/.git names no git worktree: %q", dir, pointer)
	}
	if !filepath.IsAbs(admin) {
		admin = filepath.Join(dir, admin)
	}
	return admin
}

func gitWorktreeLocks(t *testing.T, clone string) map[string]bool {
	t.Helper()
	listed := runSetup(t, clone, "git", "--git-dir="+filepath.Join(clone, ".git"), "worktree", "list", "--porcelain")
	locks := map[string]bool{}
	for _, block := range strings.Split(strings.TrimSpace(listed), "\n\n")[1:] {
		lines := strings.Split(block, "\n")
		path, ok := strings.CutPrefix(lines[0], "worktree ")
		if !ok {
			t.Fatalf("git worktree list printed a block with no worktree line: %q", block)
		}
		locks[path] = slices.ContainsFunc(lines[1:], func(line string) bool {
			return line == "locked" || strings.HasPrefix(line, "locked ")
		})
	}
	return locks
}

func TestLocationMatchesProvisionedWorkspacePath(t *testing.T) {
	t.Parallel()
	working, err := Location("/state", ghrepo.MustParse("acme/widgets"), "WIDGETS-42")
	if err != nil {
		t.Fatalf("Location: %v", err)
	}
	if working.Dir != "/state/workspaces/acme/widgets/widgets-42" || working.Bookmark != "legion/WIDGETS-42" ||
		working.Clone != "/state/repos/github.com/acme/widgets" {
		t.Fatalf("Location = %#v, want workspace path, bookmark, and shared clone", working)
	}
}

func TestAZeroRepositoryNeverReachesTheVolume(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	if err := os.WriteFile(filepath.Join(state, "volume-root.txt"), []byte("the tree volume's root\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := newLocalRunner(t)
	request := provisionRequest(t)
	request.StateDir, request.Repo = state, ghrepo.Repository{}
	if _, err := Provision(context.Background(), run, request); err == nil || err.Error() != "workspace repository is required" {
		t.Errorf("Provision with the zero Repository = %v, want it refused", err)
	}
	fetch := fetchRequest(t)
	fetch.Root, fetch.Repo = state, ghrepo.Repository{}
	if err := Fetch(context.Background(), run, fetch); err == nil || err.Error() != "workspace repository is required" {
		t.Errorf("Fetch with the zero Repository = %v, want it refused", err)
	}
	if calls := run.Calls(); len(calls) != 0 {
		t.Errorf("the refusals ran %+v", calls)
	}
	entries, err := os.ReadDir(state)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "volume-root.txt" {
		t.Errorf("the state directory holds %v after the refusals, want only its sentinel", entries)
	}
}

func TestAnIssueWithADotSegmentIsRefused(t *testing.T) {
	t.Parallel()
	state := t.TempDir()
	for _, issue := range []string{".", ".."} {
		want := `workspace issue "` + issue + `" is a "` + issue + `" segment`
		if _, err := Location(state, ghrepo.MustParse("acme/widgets"), issue); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Location(%q) = %v, want an error naming %q", issue, err, want)
		}
	}
	sentinel := filepath.Join(state, "workspaces", "acme", "other", "widgets-7", "work.txt")
	if err := os.MkdirAll(filepath.Dir(sentinel), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(sentinel, []byte("another repository's workspace\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	run := newLocalRunner(t)
	clone := filepath.Join(state, "repos", "github.com", "acme", "widgets")
	for _, dir := range []string{
		filepath.Join(state, "workspaces", "acme", "widgets") + "/..",
		filepath.Join(state, "workspaces", "acme", "widgets") + "/.",
		filepath.Join(state, "workspaces", "acme"),
		filepath.Join(state, "workspaces", "acme", "other", "widgets-7"),
	} {
		err := Remove(context.Background(), run, Workspace{Dir: dir, Bookmark: "legion/WIDGETS-42", Clone: clone}, nil)
		if err == nil || !strings.Contains(err.Error(), "is not a workspace Location names") {
			t.Errorf("Remove(%s) = %v, want it refused as no workspace Location names", dir, err)
		}
	}
	if _, err := os.Stat(sentinel); err != nil {
		t.Fatalf("Remove deleted another repository's workspace: %v", err)
	}
	if calls := run.Calls(); len(calls) != 0 {
		t.Errorf("Remove ran %#v before refusing", calls)
	}
}
