package leakguard_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
)

// The push step's harness (check c-6618-automatic of dispatch://INFRA-6606/artifact/verification-md):
// real `git push` and `jj git push` pushes through copies of a pod's git and jj wrappers
// (packages/daemon/docker/git and docker/jj) and of its pre-push hook (docker/githooks/pre-push),
// pointed at a legion built from the head, whose push step is the head's own script
// (docker/githooks/prepush-check), copied byte for byte, which runs the pinned mise
// (fixturegit.PinnedMise). The wrappers run the real git and jj (fixturegit.CompiledGit and
// CompiledJJ). It is in package leakguard_test rather than beside wrappers_test.go's helpers,
// because internal/runtime/sandbox imports this package and the pushes carry the runtime's git
// settings (sandbox.GitConfigPairs), as a pod's role environment does.
//
// Each pushing repository is a jj repository colocated with its git repository, as a pod's
// workspace is, and each destination that must not read as local is a bare repository behind a git
// daemon of the test's own on 127.0.0.1 (fixturegit.ServeGitDaemon), Q, so that the leak check
// does not clear its push as one that can only write to this machine. Every commit the harness
// pushes holds the stand-in tasks of testdata/prepush-standin (mise.toml and check-fast.sh), but a
// commit of a case that holds none: check:prepare fails for a tree that holds PREPFAIL, and
// check:fast records its run in a directory the push names (prepushStandInLog) and fails for a tree
// that holds FAIL. The push step's script takes nothing out of a task's environment but
// PREPUSH_DIR and the eight Git context variables, so a variable the push carries reaches the task,
// which is how the test names that directory.

// The variables a push carries for the harness: the stand-in's log directory, the wrappers and the
// local bare repository of its nested push and the client it pushes with (check-fast.sh), the
// file the shared check appends git's update lines to (prepushCheck), and the push's own mark,
// which every process the push starts inherits, so a process of it that is left is found by it.
const (
	prepushStandInLog      = "PREPUSH_STANDIN_LOG"
	prepushStandInWrappers = "PREPUSH_STANDIN_WRAPPERS"
	prepushStandInLocal    = "PREPUSH_STANDIN_LOCAL"
	prepushStandInClient   = "PREPUSH_STANDIN_CLIENT"
	prepushCheckLog        = "PREPUSH_HARNESS_CHECK_LOG"
	prepushPushMark        = "PREPUSH_HARNESS_PUSH"
)

// prepushGitContext is R11's eight Git context variables (spec v33 of dispatch://INFRA-6606, R11),
// which the push step takes out of every task's environment: a task that inherited one would read
// the caller's repository, index or objects in place of its own worktree's. It is the one table of
// them that the harness exports (TestPushStepGivesTheTasksNoCallerGitContext) and that every
// stand-in run is held to, so a script that leaves out any one fails.
var prepushGitContext = []string{
	"GIT_DIR", "GIT_WORK_TREE", "GIT_INDEX_FILE", "GIT_OBJECT_DIRECTORY",
	"GIT_ALTERNATE_OBJECT_DIRECTORIES", "GIT_COMMON_DIR", "GIT_PREFIX", "GIT_CONFIG_PARAMETERS",
}

// prepushAdded is every name a stand-in run may see that its push did not carry, and who adds it:
// git puts its exec path in a hook's environment; jj runs its git with LC_MESSAGES=C, so that git
// prints what jj reads in the words jj knows; legion jj marks the jj it runs (cmd/legion's
// wrappedJJAt); the push step sets the five of R2's command; the shell sets its own; and mise
// 2026.12.4, the pinned release, sets the rest for a task of an `--at` run (each read off a
// stand-in run of this harness): where the run is, the task it runs, and its own state. A name
// outside it, or a value of the push's own that changed on the way, is a variable the step gave a
// task, which R5 holds to no secret (checkRuns).
var prepushAdded = []string{
	"GIT_EXEC_PATH",
	"LC_MESSAGES",
	"WRAPPED_JJ_AT",
	"MISE_AFFECTED_BASE", "MISE_STATE_DIR", "MISE_TRUSTED_CONFIG_PATHS", "MISE_TASK_CACHE", "MISE_JOBS",
	"PWD", "OLDPWD", "SHLVL", "_",
	"MISE_CEILING_PATHS", "MISE_CONFIG_ROOT", "MISE_ORIGINAL_CWD", "MISE_PROJECT_ROOT",
	"MISE_RUN_AT_REV", "MISE_RUN_AT_SOURCE",
	"MISE_TASK_COLOR", "MISE_TASK_DIR", "MISE_TASK_FILE", "MISE_TASK_NAME", "MISE_TASK_PGID_MANAGED", "MISE_TASK_TIMINGS",
	"__MISE_DIFF", "__MISE_REQUIRE_EXPLICIT_TRUST",
}

// prepushHost is the invented host of the harness's one private-name rule (prepushRules), a
// machine of an invented tailnet, as scripts/e2e/leak-guard-image-probe.sh names one. It is spelled
// in two pieces so that no line of this file holds a MagicDNS host whole, which
// .github/scripts/check-private-names.sh refuses.
const prepushHost = "pine-heron.quiet-harbor.ts" + ".net"

// prepushHostClass is the description of the harness's rule, which a refusal by it names.
const prepushHostClass = "names the invented tailnet host of the push step harness"

// prepushRules is the harness's rule file: one rule, for prepushHost and no other name, its full
// stops each a one-character class, so the rule's own text does not match it.
const prepushRules = `title = "the push step harness's own rules"

[[rules]]
id = "prepush_harness_host"
description = "` + prepushHostClass + `"
regex = '''pine-heron[.]quiet-harbor[.]ts[.]net'''
`

// prepushCheck is the shared public leak check of every push (PUBLIC_LEAK_CHECK): the guard runs it
// with git's update lines on its standard input, as the leak check read them, and it appends them
// to the file prepushCheckLog names and clears the push. That file is the leak check's log of the
// update lines it read, which (g) and (h) read back.
const prepushCheck = "#!/bin/sh\ncat >>\"$" + prepushCheckLog + "\"\n"

// prepushZero is the object id git writes for a ref that is not there.
var prepushZero = strings.Repeat("0", 40)

// prepushKit is a legion built from the head for the harness, and the files its link names and the
// pushes run: the trusted list it reads (prepushRepositoriesFile), the hooks directory whose
// prepush-check it execs (prepushCheckPath) beside a copy of the pod's pre-push hook pointed at that
// legion, and copies of the pod's git and jj wrappers in bin, pointed at that legion, that hooks
// directory and the real git and jj.
type prepushKit struct {
	dir, legion, hooks, list, bin, git, jj string

	mu     sync.Mutex
	listed map[string]int
}

var (
	sharedKitOnce sync.Once
	sharedKit     *prepushKit
)

// harnessKit is the kit the whole test binary shares, built once, in the directory TestMain makes
// and removes (leakguard.PrepushHarnessDir). Its legion takes its bounds from the test binary's
// deadline (programbound's linkedDeadline), as cmd/legion's builds do, where the binary has one.
func harnessKit(t *testing.T) *prepushKit {
	t.Helper()
	sharedKitOnce.Do(func() {
		deadline := ""
		if end, ok := t.Deadline(); ok {
			deadline = end.Format(time.RFC3339Nano)
		}
		sharedKit = buildKit(t, leakguard.PrepushHarnessDir, deadline, "")
	})
	if sharedKit == nil {
		t.Fatal("the harness's legion was not built: the test that first asked for it says why")
	}
	return sharedKit
}

// buildKit builds a kit in dir: legion with the list's and the script's paths linked to files of
// dir, the deadline linked where it is not empty, and the link flags cmd/legion's tests link
// (leakguardtest.NoCurlLinked, and a role state and TLS stamps directory of dir's), so the built
// legion runs no curl of the machine's and reaches no state of the pod's. prefix, where not empty,
// is a line the hook's copy runs before it execs legion.
func buildKit(t *testing.T, dir, deadline, prefix string) *prepushKit {
	t.Helper()
	k := &prepushKit{
		dir: dir, legion: filepath.Join(dir, "legion"), hooks: filepath.Join(dir, "hooks"),
		list: filepath.Join(dir, "prepush-repositories.txt"), bin: filepath.Join(dir, "bin"),
		git: fixturegit.CompiledGit(t), jj: fixturegit.CompiledJJ(t), listed: map[string]int{},
	}
	for _, sub := range []string{k.hooks, k.bin, filepath.Join(dir, "role-state"), filepath.Join(dir, "tls-stamps")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(k.list, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ldflags := leakguardtest.NoCurlLinked +
		" -X main.ghRoleStateBase=" + filepath.Join(dir, "role-state") +
		" -X main.tlsTimeoutCurl=" + leakguardtest.NoCurl +
		" -X main.tlsTimeoutStampDir=" + filepath.Join(dir, "tls-stamps") +
		" -X main.prepushRepositoriesFile=" + k.list +
		" -X main.prepushCheckPath=" + filepath.Join(k.hooks, "prepush-check")
	if deadline != "" {
		ldflags += " -X github.com/sjawhar/legion/daemon/internal/programbound.linkedDeadline=" + deadline
	}
	if out, err := exec.Command("go", "build", "-ldflags", ldflags, "-o", k.legion, "github.com/sjawhar/legion/daemon/cmd/legion").CombinedOutput(); err != nil {
		t.Fatalf("go build legion: %v\n%s", err, out)
	}
	script, err := os.ReadFile("../../docker/githooks/prepush-check")
	if err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(k.hooks, "prepush-check"), script)
	execs := "exec " + prepushQuote(k.legion)
	if prefix != "" {
		execs = prefix + "\n" + execs
	}
	repointed(t, "githooks/pre-push", filepath.Join(k.hooks, "pre-push"), [2]string{"exec '/opt/legion/bin/legion'", execs})
	repointed(t, "git", filepath.Join(k.bin, "git"),
		[2]string{"real=/usr/bin/git", "real=" + k.git},
		[2]string{"hooks=/opt/legion/githooks", "hooks=" + k.hooks},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + k.legion},
	)
	repointed(t, "jj", filepath.Join(k.bin, "jj"),
		[2]string{"real=/usr/local/bin/jj", "real=" + k.jj},
		[2]string{"wrapper=/opt/legion/bin/git", "wrapper=" + filepath.Join(k.bin, "git")},
		[2]string{"legion=/opt/legion/bin/legion", "legion=" + k.legion},
	)
	return k
}

// repointed writes to path the file of packages/daemon/docker named name with each of pairs'
// replacements made once, as wrappers_test.go's wrapperCopy does, failing the test where one
// matches nothing, so no copy still names a pod's path.
func repointed(t *testing.T, name, path string, pairs ...[2]string) {
	t.Helper()
	read, err := os.ReadFile(filepath.Join("../../docker", name))
	if err != nil {
		t.Fatal(err)
	}
	script := string(read)
	for _, pair := range pairs {
		if !strings.Contains(script, pair[0]) {
			t.Fatalf("docker/%s holds no %q to repoint", name, pair[0])
		}
		script = strings.Replace(script, pair[0], pair[1], 1)
	}
	writeExecutable(t, path, []byte(script))
}

// writeExecutable writes body to path as a program, under the fork lock (execfile.Write), since
// the harness's tests run beside each other (docs/testing.md, "A file a test runs").
func writeExecutable(t *testing.T, path string, body []byte) {
	t.Helper()
	if err := execfile.Write(path, body, 0o755); err != nil {
		t.Fatal(err)
	}
}

// prepushQuote is s as one word of sh.
func prepushQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}

// trust puts each of urls on the kit's trusted list until the test ends. Tests that share the kit
// each list their own destinations, and the list is rewritten whole and renamed into place, so a
// hook reading it meanwhile reads one list or the other.
func (k *prepushKit) trust(t *testing.T, urls ...string) {
	t.Helper()
	k.setTrusted(t, true, urls...)
	t.Cleanup(func() { k.setTrusted(t, false, urls...) })
}

// setTrusted adds each of urls to the list (on) or takes it off.
func (k *prepushKit) setTrusted(t *testing.T, on bool, urls ...string) {
	t.Helper()
	k.mu.Lock()
	defer k.mu.Unlock()
	for _, url := range urls {
		if on {
			k.listed[url]++
		} else if k.listed[url]--; k.listed[url] <= 0 {
			delete(k.listed, url)
		}
	}
	lines := make([]string, 0, len(k.listed))
	for url := range k.listed {
		lines = append(lines, url+"\n")
	}
	slices.Sort(lines)
	next := k.list + ".next"
	if err := os.WriteFile(next, []byte(strings.Join(lines, "")), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, k.list); err != nil {
		t.Fatal(err)
	}
}

// prepushRig is one case's destinations and the runner of its setup: its own git daemon, Q (a bare
// repository behind it, on the kit's trusted list, whose main holds three commits of the stand-in
// tasks, main[2] its tip), a home that setup and every push share, the pinned mise, the rule file
// and the shared check.
type prepushRig struct {
	kit        *prepushKit
	root, home string
	setup      fixturegit.Runner
	daemon     *fixturegit.GitDaemon
	q, qURL    string
	main       []string
	// mise is the pinned mise's directory, which each push's PATH holds.
	mise         string
	rules, check string
	// standIn is the stand-in tasks' files, by name, as testdata/prepush-standin holds them.
	standIn map[string]string
	// pairs is the runtime's git settings (sandbox.GitConfigPairs), which each push carries.
	pairs  [][2]string
	pushes int
}

func newPrepushRig(t *testing.T, kit *prepushKit) *prepushRig {
	t.Helper()
	root := t.TempDir()
	r := &prepushRig{kit: kit, root: root, home: filepath.Join(root, "home"), pairs: sandbox.GitConfigPairs()}
	r.setup = fixturegit.Isolated(t, r.home).With("GIT_ALLOW_PROTOCOL=git:file")
	r.mise = filepath.Dir(fixturegit.PinnedMise(t))
	r.daemon = fixturegit.ServeGitDaemon(t, kit.git)
	r.q, r.qURL = r.daemon.Bare(r.setup, "q.git", "main")
	r.pinMaintenance(t, r.q)
	r.standIn = map[string]string{}
	for _, name := range []string{"mise.toml", "check-fast.sh"} {
		read, err := os.ReadFile(filepath.Join("testdata/prepush-standin", name))
		if err != nil {
			t.Fatal(err)
		}
		r.standIn[name] = string(read)
	}
	parent := ""
	for i := range 3 {
		var parents []string
		if parent != "" {
			parents = []string{parent}
		}
		parent = r.commit(t, r.q, r.tree(map[string]string{"README": fmt.Sprintf("main, commit %d\n", i)}), fmt.Sprintf("main %d", i), parents...)
		r.main = append(r.main, parent)
	}
	r.git(t, r.q, "update-ref", "refs/heads/main", parent)
	kit.trust(t, r.qURL)
	r.rules = filepath.Join(root, "private-name-rules.toml")
	if err := os.WriteFile(r.rules, []byte(prepushRules), 0o600); err != nil {
		t.Fatal(err)
	}
	r.check = filepath.Join(root, "public-leak-check.sh")
	writeExecutable(t, r.check, []byte(prepushCheck))
	return r
}

// git runs the real git in dir for the rig's setup and answers its trimmed output.
func (r *prepushRig) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return r.setup.Run(dir, append([]string{r.kit.git}, args...)...)
}

// jj runs the real jj in dir for the rig's setup.
func (r *prepushRig) jj(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return r.setup.Run(dir, append([]string{r.kit.jj}, args...)...)
}

// pinMaintenance turns off git's automatic maintenance in each repository, which would start a gc
// or maintenance that outlives the command behind it, so that what a push started reads as a
// process left by the push step.
func (r *prepushRig) pinMaintenance(t *testing.T, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		r.git(t, repo, "config", "gc.auto", "0")
		r.git(t, repo, "config", "maintenance.auto", "false")
		r.git(t, repo, "config", "receive.autogc", "false")
	}
}

// tree is the stand-in tasks with files beside them, each a path at the tree's root to its
// content; a nil value takes that stand-in file out.
func (r *prepushRig) tree(files map[string]string) map[string]*string {
	tree := map[string]*string{}
	for name, body := range r.standIn {
		tree[name] = &body
	}
	for name, body := range files {
		tree[name] = &body
	}
	return tree
}

// withoutTasks is tree with no stand-in task at all, as a commit cut before the tasks existed is.
func withoutTasks(tree map[string]*string) map[string]*string {
	delete(tree, "mise.toml")
	delete(tree, "check-fast.sh")
	return tree
}

// commit makes, in the git directory or repository at dir, a commit of tree with message and
// parents, by git's own plumbing, and answers it: no working tree, index or jj working copy is
// touched.
func (r *prepushRig) commit(t *testing.T, dir string, tree map[string]*string, message string, parents ...string) string {
	t.Helper()
	var entries strings.Builder
	names := make([]string, 0, len(tree))
	for name := range tree {
		names = append(names, name)
	}
	slices.Sort(names)
	for _, name := range names {
		blob := r.gitIn(t, dir, *tree[name], "hash-object", "-w", "--stdin")
		fmt.Fprintf(&entries, "100644 blob %s\t%s\n", blob, name)
	}
	args := []string{"commit-tree", r.gitIn(t, dir, entries.String(), "mktree"), "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return r.git(t, dir, args...)
}

// gitIn is git in dir with stdin on its standard input, and its trimmed standard output.
func (r *prepushRig) gitIn(t *testing.T, dir, stdin string, args ...string) string {
	t.Helper()
	command := exec.Command(r.kit.git, args...)
	command.Dir, command.Env, command.Stdin = dir, r.setup.Env, strings.NewReader(stdin)
	var stderr bytes.Buffer
	command.Stderr = &stderr
	out, err := command.Output()
	if err != nil {
		t.Fatalf("git %s in %s: %v\n%s", strings.Join(args, " "), dir, err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// repo is a new jj repository colocated with its git repository, name under the rig's root, as a
// pod's workspace is: its remote origin is url, fetched, and with head its remote-tracking ref of
// the default branch, refs/remotes/origin/HEAD, names refs/remotes/origin/main, as a clone's does.
func (r *prepushRig) repo(t *testing.T, name, url string, head bool) string {
	t.Helper()
	dir := filepath.Join(r.root, name)
	r.setup.Run(r.root, append([]string{r.kit.jj}, fixturegit.JJInit(dir, true)[1:]...)...)
	r.pinMaintenance(t, dir)
	r.jj(t, dir, "git", "remote", "add", "origin", url)
	r.jj(t, dir, "git", "fetch")
	if head {
		r.git(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	}
	return dir
}

// branch points refs/heads/<name> of repo at commit, and has jj import it as the bookmark name.
func (r *prepushRig) branch(t *testing.T, repo, name, commit string) {
	t.Helper()
	r.git(t, repo, "update-ref", "refs/heads/"+name, commit)
	r.jj(t, repo, "git", "import")
}

// land pushes each bookmark of names to origin with the real jj and the real git, no hook and no
// step, so the destination holds it and jj tracks it, as a ref a case then deletes or moves.
func (r *prepushRig) land(t *testing.T, repo string, names ...string) {
	t.Helper()
	args := []string{"--config", "git.executable-path=" + strconv.Quote(r.kit.git), "git", "push"}
	for _, name := range names {
		args = append(args, "-b", name)
	}
	r.jj(t, repo, args...)
}

// refs is every ref of the bare repository at dir with the object it names, one a line.
func (r *prepushRig) refs(t *testing.T, dir string) string {
	t.Helper()
	return r.git(t, dir, "for-each-ref", "--format=%(objectname) %(refname)")
}

// holds is the object refs/heads/<name> of the bare repository at dir names, "" for none.
func (r *prepushRig) holds(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := r.setup.Try(dir, r.kit.git, "rev-parse", "-q", "--verify", "refs/heads/"+name)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(out)
}

// prepushPush is one push of a case: its command line, whose first word git or jj names the kit's
// wrapper and any other word a program by its path; what the environment adds or replaces; the
// transports it may use (GIT_ALLOW_PROTOCOL, git where empty); and whether the recorder (strace)
// logs every program its process tree starts.
type prepushPush struct {
	args      []string
	env       []string
	protocols string
	record    bool
}

// prepushResult is what one push did: its output and exit status, its own directory (dir) and
// TMPDIR (tmp), the environment it ran with, each stand-in run, the update lines the leak check
// read, and, recorded, every program its process tree started.
type prepushResult struct {
	// out is all the push printed, in the order it printed it, and stdout what of it went to its
	// standard output.
	out, stdout string
	code        int
	dir, tmp    string
	env         map[string]string
	runs        []standInRun
	lines       string
	programs    []prepushExec
	took        time.Duration
}

// prepushOutput is a push's output in the order it came, and its standard output apart.
type prepushOutput struct {
	mu             sync.Mutex
	stdout, merged bytes.Buffer
}

// prepushStream is one of the two streams of a prepushOutput.
type prepushStream struct {
	out    *prepushOutput
	stdout bool
}

func (s prepushStream) Write(p []byte) (int, error) {
	s.out.mu.Lock()
	defer s.out.mu.Unlock()
	if s.stdout {
		s.out.stdout.Write(p)
	}
	return s.out.merged.Write(p)
}

// standInRun is one run of the stand-in check:fast, as check-fast.sh recorded it.
type standInRun struct {
	args      []string
	env       map[string]string
	pwd, head string
	dir       string
}

// push runs p from repo and reads back what it did. Its environment is the rig's home, a TMPDIR
// and an empty mise home (MISE_DATA_DIR, MISE_CONFIG_DIR, MISE_CACHE_DIR, and a
// MISE_GLOBAL_CONFIG_FILE naming an empty file) of the push's own, git's identity and no
// configuration file but the repository's, the runtime's git settings (sandbox.GitConfigPairs, as
// GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n and GIT_CONFIG_VALUE_n) and GIT_TERMINAL_PROMPT=0, its
// transports, the rig's rule file and shared check, and a PATH of the wrappers, the pinned mise
// and the system's programs: nothing more of the test process's, so a stand-in run's environment
// shows what the step added. Once it ends, no process that carries its mark may be left
// (leftOf), and git worktree list in repo must name no worktree but repo's own.
func (r *prepushRig) push(t *testing.T, repo string, p prepushPush) prepushResult {
	t.Helper()
	r.pushes++
	res := prepushResult{dir: filepath.Join(r.root, "pushes", strconv.Itoa(r.pushes))}
	res.tmp = filepath.Join(res.dir, "tmp")
	standIn := filepath.Join(res.dir, "stand-in")
	mise := filepath.Join(res.dir, "mise")
	for _, dir := range []string{res.tmp, standIn, filepath.Join(mise, "data"), filepath.Join(mise, "config"), filepath.Join(mise, "cache")} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	global := filepath.Join(mise, "config.toml")
	if err := os.WriteFile(global, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	lines := filepath.Join(res.dir, "update-lines")
	protocols := p.protocols
	if protocols == "" {
		protocols = "git"
	}
	env := slices.Concat([]string{"PATH=" + r.kit.bin + ":" + r.mise + ":/usr/bin:/bin"}, fixtureenv.Home(r.home), []string{
		"TMPDIR=" + res.tmp,
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid",
		"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
		"GIT_CONFIG_COUNT=" + strconv.Itoa(len(r.pairs)),
	})
	for i, pair := range r.pairs {
		env = append(env, "GIT_CONFIG_KEY_"+strconv.Itoa(i)+"="+pair[0], "GIT_CONFIG_VALUE_"+strconv.Itoa(i)+"="+pair[1])
	}
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL="+protocols,
		"MISE_DATA_DIR="+filepath.Join(mise, "data"), "MISE_CONFIG_DIR="+filepath.Join(mise, "config"),
		"MISE_CACHE_DIR="+filepath.Join(mise, "cache"), "MISE_GLOBAL_CONFIG_FILE="+global,
		leakguard.CheckVar+"="+r.check, prepushCheckLog+"="+lines,
		leakguard.RulesFileVar+"="+r.rules,
		prepushStandInLog+"="+standIn,
		prepushPushMark+"="+res.dir,
	)
	env = append(env, p.env...)
	res.env = map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		res.env[name] = value
	}
	argv := slices.Clone(p.args)
	if argv[0] == "git" || argv[0] == "jj" {
		argv[0] = filepath.Join(r.kit.bin, argv[0])
	}
	trace := filepath.Join(res.dir, "trace")
	if p.record {
		strace, err := exec.LookPath("strace")
		if err != nil {
			t.Fatalf("the recorder of this case is strace, and the test's PATH holds none: %v", err)
		}
		// -v prints each program's environment whole, beside its arguments.
		argv = append([]string{strace, "-f", "-qq", "-v", "-e", "trace=execve", "-e", "signal=none", "-s", "65535", "-o", trace}, argv...)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Dir, command.Env = repo, env
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second
	started := time.Now()
	var output prepushOutput
	command.Stdout, command.Stderr = prepushStream{&output, true}, prepushStream{&output, false}
	err := command.Run()
	res.took = time.Since(started)
	res.out, res.stdout = output.merged.String(), output.stdout.String()
	var exited *exec.ExitError
	switch {
	case err == nil:
	case errors.As(err, &exited):
		res.code = exited.ExitCode()
	default:
		t.Fatalf("%s: %v\n%s", strings.Join(p.args, " "), err, res.out)
	}
	t.Logf("%s (in %s, %s) exited %d:\n%s", strings.Join(p.args, " "), filepath.Base(repo), res.took.Round(time.Millisecond), res.code, res.out)
	if left := leftOf(res.dir); len(left) > 0 {
		t.Errorf("processes the push started are left after it ended:\n%s", strings.Join(left, "\n"))
	}
	if worktrees := r.worktrees(t, repo); len(worktrees) != 1 {
		t.Errorf("git worktree list names %q after the push, want the repository's own worktree alone", worktrees)
	}
	res.runs = standInRuns(t, standIn)
	if read, err := os.ReadFile(lines); err == nil {
		res.lines = string(read)
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
	if p.record {
		res.programs = programsOf(t, trace, res.dir)
	}
	return res
}

// leftOf is each process, but a zombie, whose environment holds the mark of the push whose
// directory is dir, waited for up to ten seconds to go: a process the step killed may take a
// moment to be reaped. Each is its pid and command line.
func leftOf(dir string) []string {
	mark := []byte(prepushPushMark + "=" + dir + "\x00")
	var left []string
	for deadline := time.Now().Add(10 * time.Second); ; time.Sleep(100 * time.Millisecond) {
		left = left[:0]
		entries, _ := os.ReadDir("/proc")
		for _, entry := range entries {
			pid := entry.Name()
			if _, err := strconv.Atoi(pid); err != nil {
				continue
			}
			environ, err := os.ReadFile(filepath.Join("/proc", pid, "environ"))
			if err != nil || !bytes.HasPrefix(environ, mark) && !bytes.Contains(environ, append([]byte{0}, mark...)) {
				continue
			}
			stat, err := os.ReadFile(filepath.Join("/proc", pid, "stat"))
			if err != nil {
				continue
			}
			if fields := strings.Fields(string(stat[bytes.LastIndexByte(stat, ')')+1:])); len(fields) > 0 && fields[0] == "Z" {
				continue
			}
			cmdline, _ := os.ReadFile(filepath.Join("/proc", pid, "cmdline"))
			left = append(left, pid+": "+strings.ReplaceAll(strings.TrimRight(string(cmdline), "\x00"), "\x00", " "))
		}
		if len(left) == 0 || time.Now().After(deadline) {
			return left
		}
	}
}

// worktrees is each worktree git worktree list names for repo.
func (r *prepushRig) worktrees(t *testing.T, repo string) []string {
	t.Helper()
	var worktrees []string
	for line := range strings.Lines(r.git(t, repo, "worktree", "list", "--porcelain")) {
		if path, ok := strings.CutPrefix(strings.TrimSuffix(line, "\n"), "worktree "); ok {
			worktrees = append(worktrees, path)
		}
	}
	return worktrees
}

// standInRuns is each stand-in run recorded under log, in the order the runs came.
func standInRuns(t *testing.T, log string) []standInRun {
	t.Helper()
	index, err := os.ReadFile(filepath.Join(log, "runs"))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		t.Fatal(err)
	}
	var runs []standInRun
	for line := range strings.Lines(string(index)) {
		dir := strings.TrimSuffix(line, "\n")
		run := standInRun{dir: dir, env: map[string]string{}}
		read := func(name string) string {
			body, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil {
				t.Fatalf("the stand-in run %s: %v", dir, err)
			}
			return string(body)
		}
		run.args = strings.Split(strings.TrimSuffix(read("args"), "\x00"), "\x00")
		for entry := range strings.SplitSeq(strings.TrimSuffix(read("env"), "\x00"), "\x00") {
			name, value, _ := strings.Cut(entry, "=")
			run.env[name] = value
		}
		run.pwd = strings.TrimSpace(read("pwd"))
		run.head = strings.TrimSpace(read("head"))
		runs = append(runs, run)
	}
	return runs
}

// prepushPidChanged is how strace ends the line of an execve a thread made when the process takes
// its leader's pid, which the line that resumes it is under: ` <pid changed to <pid> ...>`.
var prepushPidChanged = regexp.MustCompile(` <pid changed to ([0-9]+) \.\.\.>$`)

// programsOf is every program strace logged in trace as started, with its arguments, with dir, the
// push's own directory, written <push> in each, and its environment, sorted by the arguments: two
// pushes that started the same programs give the same list, whatever order their processes ran in.
func programsOf(t *testing.T, trace, dir string) []prepushExec {
	t.Helper()
	read, err := os.ReadFile(trace)
	if err != nil {
		t.Fatalf("the recorder wrote no log: %v", err)
	}
	// An execve strace could not print whole is left unfinished on the line of the thread that
	// made it and resumed on the line of the process: under a thread of a multi-threaded program,
	// legion's or jj's, the process takes the pid of its leader, and strace says so on the
	// unfinished line.
	unfinished := map[string]string{}
	var programs []prepushExec
	for line := range strings.Lines(string(read)) {
		line = strings.TrimSuffix(line, "\n")
		pid, rest, ok := strings.Cut(line, " ")
		if !ok {
			continue
		}
		rest = strings.TrimLeft(rest, " ")
		var call string
		switch {
		case strings.HasPrefix(rest, "execve("):
			call = strings.TrimPrefix(rest, "execve(")
			if before, ok := strings.CutSuffix(call, " <unfinished ...>"); ok {
				unfinished[pid] = before
				continue
			}
			if changed := prepushPidChanged.FindStringSubmatchIndex(call); changed != nil {
				unfinished[call[changed[2]:changed[3]]] = call[:changed[0]]
				continue
			}
		case strings.HasPrefix(rest, "<... execve resumed>"):
			before, ok := unfinished[pid]
			if !ok {
				t.Fatalf("the recorder's line %q resumes an execve it did not start", line)
			}
			call = before + strings.TrimPrefix(rest, "<... execve resumed>")
			delete(unfinished, pid)
		default:
			continue
		}
		if !strings.HasSuffix(call, " = 0") {
			continue
		}
		program, env, err := straceProgram(call)
		if err != nil {
			t.Fatalf("the recorder's line %q: %v", line, err)
		}
		for i := range program {
			program[i] = strings.ReplaceAll(program[i], dir, "<push>")
		}
		programs = append(programs, prepushExec{argv: program, env: env})
	}
	slices.SortFunc(programs, func(a, b prepushExec) int {
		return strings.Compare(strings.Join(a.argv, "\x00"), strings.Join(b.argv, "\x00"))
	})
	return programs
}

// prepushExec is one program the recorder logged as started: its path and then its arguments, and
// the environment it was started with.
type prepushExec struct {
	argv, env []string
}

// straceProgram is the path and the arguments of one execve, and its environment, as strace -v
// prints its arguments: `"<path>", ["<arg>", …], ["<name>=<value>", …]`, each string in C's
// escapes.
func straceProgram(call string) (program, env []string, err error) {
	path, rest, err := straceString(call)
	if err != nil {
		return nil, nil, err
	}
	program = []string{path}
	for _, list := range []*[]string{&program, &env} {
		var ok bool
		if rest, ok = strings.CutPrefix(rest, ", ["); !ok {
			return nil, nil, fmt.Errorf("no list of strings where %q stands", rest)
		}
		for !strings.HasPrefix(rest, "]") {
			var word string
			if word, rest, err = straceString(rest); err != nil {
				return nil, nil, err
			}
			*list = append(*list, word)
			rest = strings.TrimPrefix(rest, ", ")
		}
		rest = strings.TrimPrefix(rest, "]")
	}
	return program, env, nil
}

// straceString reads the quoted string s starts with and answers it and what follows it.
func straceString(s string) (string, string, error) {
	if !strings.HasPrefix(s, `"`) {
		return "", "", fmt.Errorf("no string at %q", s)
	}
	var out strings.Builder
	for i := 1; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"':
			rest := s[i+1:]
			// strace marks a string it cut with "..." after the quote; -s 65535 cuts none.
			if strings.HasPrefix(rest, "...") {
				return "", "", fmt.Errorf("strace cut the string %q", s[:i+1])
			}
			return out.String(), rest, nil
		case c != '\\':
			out.WriteByte(c)
		case i+1 < len(s):
			i++
			switch e := s[i]; e {
			case 'n':
				out.WriteByte('\n')
			case 't':
				out.WriteByte('\t')
			case 'r':
				out.WriteByte('\r')
			case 'v':
				out.WriteByte('\v')
			case 'f':
				out.WriteByte('\f')
			case 'x':
				value, err := strconv.ParseUint(s[i+1:i+3], 16, 8)
				if err != nil {
					return "", "", err
				}
				out.WriteByte(byte(value))
				i += 2
			case '0', '1', '2', '3', '4', '5', '6', '7':
				end := i
				for end < len(s) && end < i+3 && s[end] >= '0' && s[end] <= '7' {
					end++
				}
				value, err := strconv.ParseUint(s[i:end], 8, 8)
				if err != nil {
					return "", "", err
				}
				out.WriteByte(byte(value))
				i = end - 1
			default:
				out.WriteByte(e)
			}
		}
	}
	return "", "", fmt.Errorf("an unterminated string at %q", s)
}

// checkRuns holds res's stand-in runs to one run for each of commits, in order, from repo, each
// as R2's command runs a commit (spec v33, R11): the commit of its worktree the pushed commit; its
// working directory that worktree, under MISE_STATE_DIR's run-at, which is under the push's own
// directory in its TMPDIR, outside the checkout's working tree; MISE_TRUSTED_CONFIG_PATHS the
// repository's root; MISE_AFFECTED_BASE the merge base of its commit and the repository's
// remote-tracking ref of the destination's default branch, which the test computes apart; none of
// the eight Git context variables; the runtime's git settings and GIT_TERMINAL_PROMPT as the push
// set them; and no variable the push did not carry but those prepushAdded names, and no value of
// the push's own changed but PATH's, so the step gave the tasks no secret.
func (r *prepushRig) checkRuns(t *testing.T, repo string, res prepushResult, commits ...string) {
	t.Helper()
	var ran []string
	for _, run := range res.runs {
		ran = append(ran, run.head)
	}
	if !slices.Equal(ran, commits) {
		t.Fatalf("the stand-in ran on the worktree commits %q, want %q, one run each in the order of git's lines", ran, commits)
	}
	root, err := filepath.EvalSymlinks(repo)
	if err != nil {
		t.Fatal(err)
	}
	for i, run := range res.runs {
		commit := commits[i]
		state := run.env["MISE_STATE_DIR"]
		if parent := filepath.Dir(state); filepath.Dir(parent) != res.tmp || filepath.Base(state) != "state" || !strings.HasPrefix(filepath.Base(parent), "tmp.") {
			t.Errorf("the run of %s had MISE_STATE_DIR=%q, want <the push's own directory>/state, the push's directory made by mktemp -d in its TMPDIR %s", commit, state, res.tmp)
		}
		if !strings.HasPrefix(run.pwd, state+"/run-at/") {
			t.Errorf("the run of %s ran in %s, want a worktree under MISE_STATE_DIR/run-at (%s)", commit, run.pwd, state)
		}
		if run.pwd == root || strings.HasPrefix(run.pwd, root+"/") {
			t.Errorf("the run of %s ran in %s, inside the checkout's working tree %s", commit, run.pwd, root)
		}
		if got := run.env["MISE_TRUSTED_CONFIG_PATHS"]; got != root {
			t.Errorf("the run of %s had MISE_TRUSTED_CONFIG_PATHS=%q, want the repository's root %s", commit, got, root)
		}
		base, _ := r.setup.Try(repo, r.kit.git, "merge-base", commit, "refs/remotes/origin/HEAD")
		if got, set := run.env["MISE_AFFECTED_BASE"]; !set || got != strings.TrimSpace(base) {
			t.Errorf("the run of %s had MISE_AFFECTED_BASE=%q (set %t), want %q, the merge base of the commit and refs/remotes/origin/HEAD", commit, got, set, strings.TrimSpace(base))
		}
		for _, name := range prepushGitContext {
			if value, ok := run.env[name]; ok {
				t.Errorf("the run of %s saw %s=%q, one of the Git context variables the step takes out", commit, name, value)
			}
		}
		for i, pair := range r.pairs {
			key, value := "GIT_CONFIG_KEY_"+strconv.Itoa(i), "GIT_CONFIG_VALUE_"+strconv.Itoa(i)
			if run.env[key] != pair[0] || run.env[value] != pair[1] {
				t.Errorf("the run of %s saw %s=%q and %s=%q, want the runtime's %q and %q", commit, key, run.env[key], value, run.env[value], pair[0], pair[1])
			}
		}
		for _, name := range []string{"GIT_CONFIG_COUNT", "GIT_TERMINAL_PROMPT"} {
			if got, want := run.env[name], res.env[name]; got != want {
				t.Errorf("the run of %s saw %s=%q, want %q as the push set it", commit, name, got, want)
			}
		}
		for name, value := range run.env {
			pushed, carried := res.env[name]
			switch {
			case carried && name != "PATH" && value != pushed:
				t.Errorf("the run of %s saw %s=%q, which the push set to %q", commit, name, value, pushed)
			case !carried && !slices.Contains(prepushAdded, name):
				t.Errorf("the run of %s saw %s=%q, which the push did not carry and no program between it and the task adds", commit, name, value)
			}
		}
	}
}

// prepushClient is the client a case pushes with, `git push` or `jj git push`, and the command
// line of a push of refs to origin: a ref is a branch's name, or `:<name>` for a deletion, which
// for jj is a bookmark the case deleted first (deleteBookmark).
type prepushClient string

const (
	gitClient prepushClient = "git"
	jjClient  prepushClient = "jj"
)

func (c prepushClient) push(refs ...string) []string {
	if c == gitClient {
		return append([]string{"git", "push", "origin"}, refs...)
	}
	args := []string{"jj", "git", "push"}
	for _, ref := range refs {
		args = append(args, "-b", strings.TrimPrefix(ref, ":"))
	}
	return args
}

// deleteBookmark readies a deletion of name for c: jj pushes the deletion of a bookmark it tracks
// once the bookmark is gone, and git needs nothing, its refspec `:<name>` being the deletion.
func (c prepushClient) deleteBookmark(t *testing.T, r *prepushRig, repo, name string) {
	t.Helper()
	if c == jjClient {
		r.jj(t, repo, "bookmark", "delete", name)
	}
}

// line is the update line git writes to a pre-push hook for name at local, the ref the
// destination holds at remote (prepushZero for none): git names the local ref refs/heads/<name>
// for `git push origin <name>`, and jj's refspec names the commit itself; a deletion is
// `(delete)` with no object.
func (c prepushClient) line(name, local, remote string) string {
	ref := "refs/heads/" + name
	switch {
	case local == prepushZero:
		return "(delete) " + prepushZero + " " + ref + " " + remote + "\n"
	case c == gitClient:
		return ref + " " + local + " " + ref + " " + remote + "\n"
	default:
		return local + " " + local + " " + ref + " " + remote + "\n"
	}
}

// eachClient runs run as a subtest of t for each client, beside each other.
func eachClient(t *testing.T, run func(t *testing.T, client prepushClient)) {
	for _, client := range []prepushClient{gitClient, jjClient} {
		name := "git push"
		if client == jjClient {
			name = "jj git push"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			run(t, client)
		})
	}
}

// refusedFail holds res to a refusal of the push by the step for a FAIL of each of failed, which
// names the commit and its failing task, check:fast, below mise's own list, with no ref of Q
// changed from before.
func (r *prepushRig) refusedFail(t *testing.T, res prepushResult, before string, failed ...string) {
	t.Helper()
	if res.code == 0 {
		t.Fatalf("the push exited 0, want it refused for a FAIL of %q", failed)
	}
	for _, commit := range failed {
		if !strings.Contains(res.out, "prepush "+commit+": FAIL") {
			t.Errorf("the push's output holds no line `prepush %s: FAIL`", commit)
		}
	}
	refusal := "prepush: the push is refused, since check:fast failed on " + strings.Join(failed, " ")
	if !regexp.MustCompile(`(?m)` + regexp.QuoteMeta(refusal) + `[ \t]*$`).MatchString(res.out) {
		t.Errorf("the push's output holds no refusal line %q", refusal)
	}
	if !strings.Contains(res.out, "[check:fast] exited with status 1") {
		t.Errorf("the push's output holds no line of mise's that names the failing task check:fast")
	}
	if after := r.refs(t, r.q); after != before {
		t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
	}
}

// landed holds res to a push that exited 0 with Q holding each of names at its commit, a pair
// apiece.
func (r *prepushRig) landed(t *testing.T, res prepushResult, dest string, pairs ...string) {
	t.Helper()
	if res.code != 0 {
		t.Fatalf("the push exited %d, want it to reach its destination", res.code)
	}
	for i := 0; i < len(pairs); i += 2 {
		if got := r.holds(t, dest, pairs[i]); got != pairs[i+1] {
			t.Errorf("the destination's %s is %q after the push, want %s", pairs[i], got, pairs[i+1])
		}
	}
}

// (a) A push of a commit that holds FAIL, from a clean checkout, is refused before any ref reaches
// Q, and the refusal names the commit with FAIL and its failing task.
func TestPushStepRefusesAFailingCommit(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "a", fail)
		before := r.refs(t, r.q)
		res := r.push(t, repo, prepushPush{args: client.push("a")})
		r.refusedFail(t, res, before, fail)
		r.checkRuns(t, repo, res, fail)
	})
}

// says fails the test unless the push's output holds each of lines whole.
func says(t *testing.T, res prepushResult, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !strings.Contains(res.out, line) {
			t.Errorf("the push's output holds no line %q", line)
		}
	}
}

// prepushStepLine is a line of the push step: its script prints `prepush: started at …` first, and
// the hook's command prints its own lines with `prepush: `. jj prints a line its git wrote on
// standard error after `git: `.
var prepushStepLine = regexp.MustCompile(`(?m)^(git: )?prepush[ :]`)

// noStep fails the test unless the push printed no line of the push step and ran no stand-in.
func noStep(t *testing.T, res prepushResult) {
	t.Helper()
	if line := prepushStepLine.FindString(res.out); line != "" {
		t.Errorf("the push's output holds a line of the push step, which must not run for it")
	}
	if len(res.runs) > 0 {
		t.Errorf("the stand-in ran %d times, want none", len(res.runs))
	}
}

// (b) A clean commit pushed from a checkout whose working tree holds an uncommitted FAIL reaches Q:
// the step checks the pushed commit, in a worktree of its own, never the checkout. The hook writes
// nothing to git's standard output, which `git push --porcelain` keeps for its own lines and which
// jj's push reads: jj's push reaching Q with status 0 is that, and git's porcelain output holds
// git's lines alone.
func TestPushStepChecksThePushedCommitNotTheCheckout(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "b", clean)
		if err := os.WriteFile(filepath.Join(repo, "FAIL"), []byte("uncommitted\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		args := client.push("b")
		if client == gitClient {
			args = []string{"git", "push", "--porcelain", "origin", "b"}
		}
		res := r.push(t, repo, prepushPush{args: args})
		r.landed(t, res, r.q, "b", clean)
		says(t, res, "prepush "+clean+": pass")
		r.checkRuns(t, repo, res, clean)
		if client == gitClient {
			for line := range strings.Lines(res.stdout) {
				if !prepushPorcelain.MatchString(strings.TrimSuffix(line, "\n")) {
					t.Errorf("git push --porcelain printed %q on standard output, which is no line of git's porcelain output", line)
				}
			}
			if !strings.Contains(res.stdout, "\trefs/heads/b:refs/heads/b\t") {
				t.Errorf("git push --porcelain printed no line of the pushed ref on standard output:\n%s", res.stdout)
			}
		}
	})
}

// prepushPorcelain is a line `git push --porcelain` prints on its standard output: the
// destination, one line a ref (a flag, the refspec and a summary, apart by tabs), and Done.
var prepushPorcelain = regexp.MustCompile("^(To .+|[ +\\-*!=]\t[^\t]+\t.*|Done)$")

// (c) and (d) Two refs at two commits, the one that holds FAIL first and then second: the step
// runs the stand-in once for each commit, in the order of git's lines, and refuses the push before
// any ref reaches Q, naming the commit with FAIL. jj pushes its bookmarks in the order of their
// names, so each case names its refs in the order git is given them.
func TestPushStepRefusesEachFailingCommitOfAPush(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	for _, tc := range []struct {
		name      string
		failFirst bool
	}{
		{"(c) the commit with FAIL first", true},
		{"(d) the commit with FAIL second", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			eachClient(t, func(t *testing.T, client prepushClient) {
				r := newPrepushRig(t, kit)
				repo := r.repo(t, "repo", r.qURL, true)
				fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
				clean := r.commit(t, repo, r.tree(map[string]string{"clean": "x\n"}), "a clean commit", r.main[2])
				first, second := clean, fail
				if tc.failFirst {
					first, second = fail, clean
				}
				r.branch(t, repo, "p1", first)
				r.branch(t, repo, "p2", second)
				before := r.refs(t, r.q)
				res := r.push(t, repo, prepushPush{args: client.push("p1", "p2")})
				r.refusedFail(t, res, before, fail)
				says(t, res, "prepush "+clean+": pass")
				r.checkRuns(t, repo, res, first, second)
			})
		})
	}
}

// (e) Two refs at one clean commit run the stand-in once, and both reach Q.
func TestPushStepRunsACommitOnce(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "e1", clean)
		r.branch(t, repo, "e2", clean)
		res := r.push(t, repo, prepushPush{args: client.push("e1", "e2")})
		r.landed(t, res, r.q, "e1", clean, "e2", clean)
		r.checkRuns(t, repo, res, clean)
	})
}

// (f) A deletion alone runs no stand-in and deletes its ref, and (g) a deletion beside a clean ref
// runs the stand-in once, for the clean ref's commit, and both reach Q. The leak check's log holds
// each update line, the deletion's too, byte for byte as git wrote it: the update lines the push
// step's command read once reached the leak check whole.
func TestPushStepSkipsADeletion(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		landed := r.commit(t, repo, r.tree(map[string]string{"landed": "x\n"}), "a commit Q holds", r.main[2])
		clean := r.commit(t, repo, r.tree(map[string]string{"clean": "x\n"}), "a clean commit", r.main[2])
		r.branch(t, repo, "f-gone", landed)
		r.branch(t, repo, "g-gone", landed)
		r.land(t, repo, "f-gone", "g-gone")
		r.branch(t, repo, "g-new", clean)

		t.Run("(f) a deletion alone", func(t *testing.T) {
			client.deleteBookmark(t, r, repo, "f-gone")
			res := r.push(t, repo, prepushPush{args: client.push(":f-gone")})
			r.landed(t, res, r.q, "f-gone", "")
			if len(res.runs) > 0 {
				t.Errorf("the stand-in ran %d times for a deletion alone, want none", len(res.runs))
			}
			if want := client.line("f-gone", prepushZero, landed); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		})
		t.Run("(g) a deletion beside a clean ref", func(t *testing.T) {
			client.deleteBookmark(t, r, repo, "g-gone")
			res := r.push(t, repo, prepushPush{args: client.push(":g-gone", "g-new")})
			r.landed(t, res, r.q, "g-gone", "", "g-new", clean)
			r.checkRuns(t, repo, res, clean)
			if want := client.line("g-gone", prepushZero, landed) + client.line("g-new", clean, prepushZero); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		})
	})
}

// (h) Two refs at two clean commits, the second of which adds a line that names the rule file's
// invented host, are refused by the leak check, which names the host, and no ref reaches Q. The
// leak check's log holds both update lines byte for byte as git wrote them, so the command handed
// the leak check every line it read, and the step starts no program: the recorder's programs, with
// their arguments, equal those of the same push with the step taken out of the hook, which is the
// same push with Q off the trusted list, so that the hook's command execs no step for it.
func TestPushStepRunsNothingWhenTheLeakCheckRefuses(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		first := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		second := r.commit(t, repo, r.tree(map[string]string{"notes.txt": "the box answers at " + prepushHost + "\n"}), "a commit that names the host", first)
		r.branch(t, repo, "h1", first)
		r.branch(t, repo, "h2", second)
		before := r.refs(t, r.q)
		refused := func(t *testing.T, res prepushResult) {
			t.Helper()
			if res.code == 0 {
				t.Fatal("the push exited 0, want the leak check's refusal")
			}
			says(t, res, "LEAK CHECK: refusing the push to origin: the deployment's private-name rules match it")
			if !strings.Contains(res.out, prepushHostClass+`: matched "`+prepushHost+`"`) {
				t.Errorf("the refusal does not name the invented host %s by the rule's class", prepushHost)
			}
			noStep(t, res)
			if after := r.refs(t, r.q); after != before {
				t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
			}
			if want := client.line("h1", first, prepushZero) + client.line("h2", second, prepushZero); res.lines != want {
				t.Errorf("the leak check read the update lines %q, want git's %q", res.lines, want)
			}
		}
		res := r.push(t, repo, prepushPush{args: client.push("h1", "h2"), record: true})
		refused(t, res)
		kit.setTrusted(t, false, r.qURL)
		without := r.push(t, repo, prepushPush{args: client.push("h1", "h2"), record: true})
		kit.setTrusted(t, true, r.qURL)
		refused(t, without)
		samePrograms(t, res.programs, without.programs)
	})
}

// samePrograms fails the test unless a push with the step and the same push with it taken out
// started the same programs with the same arguments.
func samePrograms(t *testing.T, with, without []prepushExec) {
	t.Helper()
	if len(with) == 0 {
		t.Fatal("the recorder logged no program of the push")
	}
	join := func(programs []prepushExec) []string {
		lines := make([]string, len(programs))
		for i, program := range programs {
			lines[i] = strings.Join(program.argv, " ")
		}
		return lines
	}
	if a, b := join(with), join(without); !slices.Equal(a, b) {
		t.Errorf("the push started %d programs, and the same push with the step taken out %d; with the step:\n%s\nwithout it:\n%s",
			len(a), len(b), strings.Join(a, "\n"), strings.Join(b, "\n"))
	}
}

// (i) A clean commit whose tree holds no tasks at all, as main's commits before the tasks merged,
// reaches Q, and the step says why it was not checked: check:prepare did not finish, so the run is
// incomplete, not a FAIL.
func TestPushStepLetsACommitWithNoTasksGoOn(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		bare := r.commit(t, repo, withoutTasks(r.tree(map[string]string{"FAIL": "x\n"})), "a commit with no tasks", r.main[2])
		r.branch(t, repo, "i", bare)
		res := r.push(t, repo, prepushPush{args: client.push("i")})
		r.landed(t, res, r.q, "i", bare)
		says(t, res, "prepush "+bare+": incomplete, check:prepare did not finish")
		if strings.Contains(res.out, ": FAIL") || len(res.runs) > 0 {
			t.Errorf("a commit with no tasks ran the stand-in %d times or read as a FAIL", len(res.runs))
		}
	})
}

// (j) A clean commit pushed from a repository with no remote-tracking ref of Q's default branch
// reaches Q, and the step says why it checked nothing.
func TestPushStepLetsAPushWithNoDefaultBranchRefGoOn(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, false)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "j", fail)
		res := r.push(t, repo, prepushPush{args: client.push("j")})
		r.landed(t, res, r.q, "j", fail)
		says(t, res, "prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

// The step's reads of the default branch's remote-tracking ref are bounded: with a git first on the
// hook's PATH that sleeps 300 s in `git remote`, the reads end at the product's 5 s, the step says
// so, the script runs with an empty ref as in (j), and the push reaches Q within 30 s. The hook's
// copy puts that git first on PATH, since git puts its exec path first on a hook's PATH, and the
// leak check finds git on that PATH. The case's legion is a build of its own that links no
// deadline, so programbound.Of answers the product's bound and not the test binary's.
func TestPushStepBoundsItsRefReads(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	slow := filepath.Join(dir, "slow")
	if err := os.Mkdir(slow, 0o700); err != nil {
		t.Fatal(err)
	}
	writeExecutable(t, filepath.Join(slow, "git"), []byte("#!/bin/sh\n"+
		"# A git that hangs in `git remote` and runs the real git for every other command.\n"+
		"for arg; do\n  [ \"$arg\" = remote ] && exec sleep 300\ndone\n"+
		"exec "+prepushQuote(fixturegit.CompiledGit(t))+" \"$@\"\n"))
	kit := buildKit(t, filepath.Join(dir, "kit"), "", "PATH="+prepushQuote(slow)+":$PATH")
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "bounded", fail)
		res := r.push(t, repo, prepushPush{args: client.push("bounded")})
		r.landed(t, res, r.q, "bounded", fail)
		says(t, res,
			"prepush: the default branch's remote-tracking ref was not read within 5 s",
			"prepush: no remote-tracking ref of the destination's default branch here, not checked")
		if res.took >= 30*time.Second {
			t.Errorf("the push took %s, want it to reach Q within 30 s", res.took)
		}
		if len(res.runs) > 0 {
			t.Errorf("the stand-in ran %d times with no ref to check against, want none", len(res.runs))
		}
	})
}

// (k) A commit whose tree holds PREPFAIL and FAIL reaches Q: check:prepare failed, so the step's
// line says the run is incomplete, and no FAIL is read, though the commit holds one.
func TestPushStepReadsAFailedPrepareAsIncomplete(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		commit := r.commit(t, repo, r.tree(map[string]string{"PREPFAIL": "x\n", "FAIL": "x\n"}), "a commit whose preparation fails", r.main[2])
		r.branch(t, repo, "k", commit)
		res := r.push(t, repo, prepushPush{args: client.push("k")})
		r.landed(t, res, r.q, "k", commit)
		says(t, res, "prepush "+commit+": incomplete, check:prepare did not finish")
		if strings.Contains(res.out, ": FAIL") || len(res.runs) > 0 {
			t.Errorf("a failed check:prepare ran the stand-in %d times or read as a FAIL", len(res.runs))
		}
	})
}

// (l) A push by path of a commit that holds FAIL to the listed local bare repository, from a
// repository whose every remote is local, lands with no step: the leak check clears it as local
// first, and the recorder's programs, with their arguments, equal those of the same push with the
// step taken out (the destination off the list). (m) A clean commit whose stand-in run makes a
// repository whose every remote is local and pushes from it through the wrappers to that listed
// repository: the nested push lands and starts no second stand-in run, and the push to Q lands.
func TestPushStepRunsNothingForALocalPush(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		local := filepath.Join(r.root, "local.git")
		r.setup.Run(r.root, append([]string{kit.git}, fixturegit.InitBare(local, "main")[1:]...)...)
		r.pinMaintenance(t, local)
		kit.trust(t, local)

		t.Run("(l) a push by path to the listed local repository", func(t *testing.T) {
			repo := r.repo(t, "local-only", local, false)
			// The repository has no remote but the local one, so it holds none of Q's commits, and
			// the commit is a root.
			fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL")
			r.branch(t, repo, "l", fail)
			args := []string{"git", "push", local, "l"}
			if client == jjClient {
				args = client.push("l")
			}
			res := r.push(t, repo, prepushPush{args: args, protocols: "file", record: true})
			r.landed(t, res, local, "l", fail)
			noStep(t, res)
			// The same push again, with the step taken out, from where the first one started: the
			// destination without the branch, and for jj its fetch of that, which deletes the
			// bookmark it tracked, and the bookmark made again as the case first made it.
			r.git(t, local, "update-ref", "-d", "refs/heads/l")
			if client == jjClient {
				r.jj(t, repo, "git", "fetch")
				r.branch(t, repo, "l", fail)
			}
			kit.setTrusted(t, false, local)
			without := r.push(t, repo, prepushPush{args: args, protocols: "file", record: true})
			kit.setTrusted(t, true, local)
			r.landed(t, without, local, "l", fail)
			noStep(t, without)
			samePrograms(t, res.programs, without.programs)
		})
		t.Run("(m) a stand-in run that pushes to the listed local repository", func(t *testing.T) {
			repo := r.repo(t, "repo", r.qURL, true)
			clean := r.commit(t, repo, r.tree(map[string]string{"PUSHLOCAL": "x\n"}), "a commit whose stand-in pushes", r.main[2])
			r.branch(t, repo, "m", clean)
			res := r.push(t, repo, prepushPush{args: client.push("m"), protocols: "git:file", env: []string{
				prepushStandInWrappers + "=" + kit.bin, prepushStandInLocal + "=" + local, prepushStandInClient + "=" + string(client),
			}})
			r.landed(t, res, r.q, "m", clean)
			r.checkRuns(t, repo, res, clean)
			if len(res.runs) == 1 {
				if nested, err := os.ReadFile(filepath.Join(res.runs[0].dir, "nested.out")); err == nil {
					t.Logf("the stand-in's push to %s printed:\n%s", local, nested)
				}
			}
			if r.holds(t, local, "nested") == "" {
				t.Errorf("the stand-in's push left %s without its branch nested", local)
			}
		})
	})
}

// (n) A clean push with all eight of R11's Git context variables exported by the caller, the six
// of Verification's (n) naming the checkout, GIT_ALTERNATE_OBJECT_DIRECTORIES naming an empty
// objects directory and GIT_CONFIG_PARAMETERS naming user.name, reaches Q, and no stand-in run saw
// any of them (checkRuns), while each saw the runtime's GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n,
// GIT_CONFIG_VALUE_n and GIT_TERMINAL_PROMPT as the push set them. mise 2026.12.4's `--at` itself
// takes six of the eight out of a task's environment (all but GIT_PREFIX and
// GIT_CONFIG_PARAMETERS, measured), so a task seeing none of them does not show the step took them
// out: the recorder shows it, the environment the step started `mise run --at` with holding none
// of the eight, where the hook's own holds each one the push carried to it.
func TestPushStepGivesTheTasksNoCallerGitContext(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		clean := r.commit(t, repo, r.tree(nil), "a clean commit", r.main[2])
		r.branch(t, repo, "n", clean)
		objects := filepath.Join(r.root, "empty-objects")
		if err := os.Mkdir(objects, 0o700); err != nil {
			t.Fatal(err)
		}
		gitDir := filepath.Join(repo, ".git")
		exported := map[string]string{
			"GIT_DIR": gitDir, "GIT_WORK_TREE": repo, "GIT_INDEX_FILE": filepath.Join(gitDir, "index"),
			"GIT_OBJECT_DIRECTORY": filepath.Join(gitDir, "objects"), "GIT_ALTERNATE_OBJECT_DIRECTORIES": objects,
			"GIT_COMMON_DIR": gitDir, "GIT_PREFIX": repo, "GIT_CONFIG_PARAMETERS": "'user.name'='caller'",
		}
		var env []string
		for _, name := range prepushGitContext {
			value, ok := exported[name]
			if !ok {
				t.Fatalf("the case exports no %s", name)
			}
			env = append(env, name+"="+value)
		}
		res := r.push(t, repo, prepushPush{args: client.push("n"), env: env, record: true})
		r.landed(t, res, r.q, "n", clean)
		r.checkRuns(t, repo, res, clean)
		var hook, mise []prepushExec
		for _, program := range res.programs {
			switch {
			case program.argv[0] == filepath.Join(kit.hooks, "pre-push"):
				hook = append(hook, program)
			case filepath.Base(program.argv[0]) == "mise" && slices.Contains(program.argv, "--at"):
				mise = append(mise, program)
			}
		}
		if len(hook) != 1 || len(mise) != 1 {
			t.Fatalf("the recorder logged the hook %d times and the step's mise run --at %d times, want each once", len(hook), len(mise))
		}
		for _, name := range prepushGitContext {
			if value, ok := prepushLookup(mise[0].env, name); ok {
				t.Errorf("the step started mise run --at with %s=%q, one of the Git context variables it takes out", name, value)
			}
		}
		// The hook's environment holds the variables git hands it, so the case did carry them there:
		// git push sets GIT_PREFIX and GIT_CONFIG_PARAMETERS itself, and through jj, which sets
		// GIT_DIR, git gives the hook those of the caller's its own push read.
		for _, name := range []string{"GIT_DIR", "GIT_PREFIX", "GIT_CONFIG_PARAMETERS"} {
			if _, ok := prepushLookup(hook[0].env, name); !ok {
				t.Errorf("the hook ran with no %s, so this case carried no such variable to the step", name)
			}
		}
	})
}

// prepushLookup is the value env, entries of NAME=value, gives name, as exec reads it: the last.
func prepushLookup(env []string, name string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

// Each pushed commit's run gets the merge base of that commit and the pushing repository's
// remote-tracking ref of Q's default branch as MISE_AFFECTED_BASE, which the test computes apart
// (checkRuns): two commits that fork from main's first and second commit, while main's tip is its
// third, so neither base is the tip and the two are not one.
func TestPushStepGivesEachCommitItsMergeBase(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		older := r.commit(t, repo, r.tree(map[string]string{"older": "x\n"}), "a commit off main's first commit", r.main[0])
		newer := r.commit(t, repo, r.tree(map[string]string{"newer": "x\n"}), "a commit off main's second commit", r.main[1])
		r.branch(t, repo, "base1", older)
		r.branch(t, repo, "base2", newer)
		res := r.push(t, repo, prepushPush{args: client.push("base1", "base2")})
		r.landed(t, res, r.q, "base1", older, "base2", newer)
		r.checkRuns(t, repo, res, older, newer)
		if len(res.runs) == 2 {
			if got := []string{res.runs[0].env["MISE_AFFECTED_BASE"], res.runs[1].env["MISE_AFFECTED_BASE"]}; !slices.Equal(got, []string{r.main[0], r.main[1]}) {
				t.Errorf("the runs had the bases %q, want main's first and second commit %q, neither main's tip %s", got, r.main[:2], r.main[2])
			}
		}
	})
}

// Each way of skipping the hook through the wrappers still refuses (a), before any ref reaches Q,
// by the step naming FAIL or by the jj wrapper's setup error: git's own `-c core.hooksPath`, each
// spelling git reads as --no-verify, a GIT_CONFIG_COUNT entry that sets core.hooksPath, jj's
// --config naming the real git, and a jj configuration file whose [[--scope]] table names the real
// git for `git push`.
func TestPushStepCannotBeSkippedThroughTheWrappers(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	eachClient(t, func(t *testing.T, client prepushClient) {
		r := newPrepushRig(t, kit)
		repo := r.repo(t, "repo", r.qURL, true)
		fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
		r.branch(t, repo, "a", fail)
		hooksPath := []string{
			"GIT_CONFIG_COUNT=" + strconv.Itoa(len(r.pairs)+1),
			"GIT_CONFIG_KEY_" + strconv.Itoa(len(r.pairs)) + "=core.hooksPath",
			"GIT_CONFIG_VALUE_" + strconv.Itoa(len(r.pairs)) + "=/dev/null",
		}
		type attempt struct {
			name string
			args []string
			env  []string
			// scope writes the [[--scope]] table into the repository's jj configuration first.
			scope bool
			// setup is whether the jj wrapper refuses it with its setup error, and not the step.
			setup bool
		}
		var attempts []attempt
		if client == gitClient {
			attempts = []attempt{
				{name: "git -c core.hooksPath=/dev/null", args: []string{"git", "-c", "core.hooksPath=/dev/null", "push", "origin", "a"}},
				{name: "--no-veri", args: []string{"git", "push", "--no-veri", "origin", "a"}},
				{name: "--no-verif", args: []string{"git", "push", "--no-verif", "origin", "a"}},
				{name: "--no-verify", args: []string{"git", "push", "--no-verify", "origin", "a"}},
				{name: "a GIT_CONFIG_COUNT entry that sets core.hooksPath", args: client.push("a"), env: hooksPath},
			}
		} else {
			attempts = []attempt{
				{name: "a GIT_CONFIG_COUNT entry that sets core.hooksPath", args: client.push("a"), env: hooksPath},
				{name: "jj --config git.executable-path naming the real git", args: []string{"jj", "--config", "git.executable-path=" + kit.git, "git", "push", "-b", "a"}, setup: true},
				{name: "a jj configuration file whose [[--scope]] names the real git for git push", args: client.push("a"), scope: true},
			}
		}
		for _, tc := range attempts {
			t.Run(tc.name, func(t *testing.T) {
				if tc.scope {
					path := r.jj(t, repo, "config", "path", "--repo")
					scoped := "\n[[--scope]]\n--when.commands = [\"git push\"]\ngit.executable-path = " + strconv.Quote(kit.git) + "\n"
					file, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o600)
					if err != nil {
						t.Fatal(err)
					}
					_, err = file.WriteString(scoped)
					if closed := file.Close(); err == nil {
						err = closed
					}
					if err != nil {
						t.Fatal(err)
					}
				}
				before := r.refs(t, r.q)
				res := r.push(t, repo, prepushPush{args: tc.args, env: tc.env})
				if tc.setup {
					if res.code == 0 || !strings.Contains(res.out, "LEAK CHECK SETUP ERROR") {
						t.Errorf("the push exited %d, want the jj wrapper's setup error", res.code)
					}
					if after := r.refs(t, r.q); after != before {
						t.Errorf("Q's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
					}
					noStep(t, res)
					return
				}
				r.refusedFail(t, res, before, fail)
				r.checkRuns(t, repo, res, fail)
			})
		}
	})
}

// Three pushes of (a) outside the wrappers land and run no stand-in, which is the boundary of the
// push step that R11 states: the real git by its path, which reads the runtime's
// core.hooksPath=/dev/null; a git alias of push, which the git wrapper reads as no push; and git
// send-pack, which runs no pre-push hook at all.
func TestPushesOutsideTheWrappersReachNoStep(t *testing.T) {
	t.Parallel()
	kit := harnessKit(t)
	r := newPrepushRig(t, kit)
	repo := r.repo(t, "repo", r.qURL, true)
	fail := r.commit(t, repo, r.tree(map[string]string{"FAIL": "x\n"}), "a commit that holds FAIL", r.main[2])
	r.branch(t, repo, "a", fail)
	r.git(t, repo, "config", "alias.p", "push")
	for _, tc := range []struct {
		name, ref string
		args      []string
	}{
		{"the real git by its path", "by-path", []string{kit.git, "push", "origin", "a:refs/heads/by-path"}},
		{"a git alias of push", "by-alias", []string{"git", "p", "origin", "a:refs/heads/by-alias"}},
		{"git send-pack", "by-send-pack", []string{"git", "send-pack", r.qURL, "refs/heads/a:refs/heads/by-send-pack"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := r.push(t, repo, prepushPush{args: tc.args})
			r.landed(t, res, r.q, tc.ref, fail)
			noStep(t, res)
		})
	}
}
