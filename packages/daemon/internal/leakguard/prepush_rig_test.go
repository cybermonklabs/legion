package leakguard_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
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

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixtureenv"
	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard"
	"github.com/cybermonklabs/legion/packages/daemon/internal/leakguard/leakguardtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/sandbox"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testlog"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	publicfixtureenv "github.com/cybermonklabs/legion/packages/envoy/fixtureenv"
	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

type prepushRig struct {
	kit          *prepushKit
	root, home   string
	setup        fixturegit.Runner
	daemon       *fixturegit.GitDaemon
	q, qURL      string
	main         []string
	rules, check string
	standIn      map[string]string
	pairs        [][2]string
	pushes       atomic.Int64
}

func newPrepushRig(t *testing.T, kit *prepushKit) *prepushRig {
	t.Helper()
	root := t.TempDir()
	r := &prepushRig{kit: kit, root: root, home: filepath.Join(root, "home"), pairs: sandbox.GitConfigPairs()}
	r.setup = fixturegit.Isolated(t, r.home).With("GIT_ALLOW_PROTOCOL=git:file")
	r.daemon = fixturegit.ServeGitDaemon(t, kit.git)
	r.q, r.qURL = r.daemon.Bare(r.setup, "q.git", "main")
	r.pinMaintenance(t, r.q)
	r.standIn = map[string]string{}
	for name, file := range prepushStandInFiles {
		r.standIn[name] = prepushFile(t, filepath.Join("testdata/prepush-standin", file))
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
	r.rules = leakguardtest.WriteRules(t, root)
	r.check = leakguardtest.Write(t, root, prepushCheck)
	return r
}

func (r *prepushRig) destinationRig(t *testing.T) *prepushRig {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	return &prepushRig{
		kit:     r.kit,
		root:    root,
		home:    home,
		setup:   fixturegit.Isolated(t, home).With("GIT_ALLOW_PROTOCOL=git:file"),
		daemon:  r.daemon,
		q:       r.q,
		qURL:    r.qURL,
		main:    r.main,
		rules:   r.rules,
		check:   r.check,
		standIn: r.standIn,
		pairs:   r.pairs,
	}
}

func (r *prepushRig) runner(t *testing.T) fixturegit.Runner {
	runner := r.setup
	runner.TB = t
	return runner
}

func (r *prepushRig) git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return r.runner(t).Run(dir, append([]string{r.kit.git}, args...)...)
}

func (r *prepushRig) jj(t *testing.T, dir string, args ...string) string {
	t.Helper()
	return r.runner(t).Run(dir, append([]string{r.kit.jj}, args...)...)
}

func (r *prepushRig) pinMaintenance(t *testing.T, repos ...string) {
	t.Helper()
	for _, repo := range repos {
		r.git(t, repo, "config", "gc.auto", "0")
		r.git(t, repo, "config", "maintenance.auto", "false")
		r.git(t, repo, "config", "receive.autogc", "false")
	}
}

func (r *prepushRig) bare(t *testing.T, path string) {
	t.Helper()
	r.git(t, r.root, fixturegit.InitBare(path, "main")[1:]...)
	r.pinMaintenance(t, path)
}

func (r *prepushRig) tree(files map[string]string) map[string]string {
	tree := maps.Clone(r.standIn)
	maps.Copy(tree, files)
	return tree
}

func withoutInterface(tree map[string]string) map[string]string {
	delete(tree, "bazel/prepush.sh")
	return tree
}

func (r *prepushRig) commit(t *testing.T, dir string, tree map[string]string, message string, parents ...string) string {
	t.Helper()
	args := []string{"commit-tree", r.mktree(t, dir, tree), "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return r.git(t, dir, args...)
}

func (r *prepushRig) mktree(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	var entries strings.Builder
	subtrees := map[string]map[string]string{}
	for name, body := range files {
		if first, rest, nested := strings.Cut(name, "/"); nested {
			if subtrees[first] == nil {
				subtrees[first] = map[string]string{}
			}
			subtrees[first][rest] = body
			continue
		}
		mode := "100644"
		if strings.HasPrefix(body, "#!") {
			mode = "100755"
		}
		fmt.Fprintf(&entries, "%s blob %s\t%s\n", mode, r.gitIn(t, dir, body, "hash-object", "-w", "--stdin"), name)
	}
	for name, subtree := range subtrees {
		fmt.Fprintf(&entries, "040000 tree %s\t%s\n", r.mktree(t, dir, subtree), name)
	}
	return r.gitIn(t, dir, entries.String(), "mktree")
}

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

func (r *prepushRig) repo(t *testing.T, name, url string, head bool) string {
	t.Helper()
	dir := filepath.Join(r.root, name)
	r.jj(t, r.root, fixturegit.JJInit(dir, true)[1:]...)
	r.pinMaintenance(t, dir)
	r.jj(t, dir, "git", "remote", "add", "origin", url)
	r.jj(t, dir, "git", "fetch")
	r.git(t, dir, "update-ref", "--no-deref", "-d", "refs/remotes/origin/HEAD")
	if head {
		r.git(t, dir, "symbolic-ref", "refs/remotes/origin/HEAD", "refs/remotes/origin/main")
	}
	return dir
}

func (r *prepushRig) branch(t *testing.T, repo, name, commit string) {
	t.Helper()
	r.branches(t, repo, map[string]string{name: commit})
}

func (r *prepushRig) branches(t *testing.T, repo string, commits map[string]string) {
	t.Helper()
	for name, commit := range commits {
		r.git(t, repo, "update-ref", "refs/heads/"+name, commit)
	}
	r.jj(t, repo, "git", "import")
}

func (r *prepushRig) land(t *testing.T, repo string, names ...string) {
	t.Helper()
	args := []string{"--config", "git.executable-path=" + strconv.Quote(r.kit.git), "git", "push"}
	for _, name := range names {
		args = append(args, "-b", name)
	}
	r.jj(t, repo, args...)
}

func (r *prepushRig) refs(t *testing.T, dir string) string {
	t.Helper()
	return r.git(t, dir, "for-each-ref", "--format=%(objectname) %(refname)")
}

func (r *prepushRig) holds(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := r.runner(t).Try(dir, r.kit.git, "rev-parse", "-q", "--verify", "refs/heads/"+name)
	var exited *exec.ExitError
	switch {
	case err == nil:
		return strings.TrimSpace(out)
	case errors.As(err, &exited) && exited.ExitCode() == 1:
		return ""
	default:
		t.Fatalf("git rev-parse -q --verify refs/heads/%s in %s: %v\n%s", name, dir, err, out)
		return ""
	}
}

func (r *prepushRig) mergeBase(t *testing.T, repo, commit string) string {
	t.Helper()
	var exited *exec.ExitError
	if out, err := r.runner(t).Try(repo, r.kit.git, "rev-parse", "-q", "--verify", "refs/remotes/origin/HEAD"); err != nil {
		if errors.As(err, &exited) && exited.ExitCode() == 1 {
			return ""
		}
		t.Fatalf("git rev-parse -q --verify refs/remotes/origin/HEAD in %s: %v\n%s", repo, err, out)
	}
	out, err := r.runner(t).Try(repo, r.kit.git, "merge-base", commit, "refs/remotes/origin/HEAD")
	switch {
	case err == nil:
		return strings.TrimSpace(out)
	case errors.As(err, &exited) && exited.ExitCode() == 1:
		return ""
	default:
		t.Fatalf("git merge-base %s refs/remotes/origin/HEAD in %s: %v\n%s", commit, repo, err, out)
		return ""
	}
}

type prepushPush struct {
	args      []string
	env       []string
	protocols string
	record    bool

	kit    *prepushKit
	path   []string
	system string
	during func(t *testing.T, run *prepushRunning)
	setsid bool
	others string
}

type prepushResult struct {
	out, stdout    string
	code           int
	dir, tmp       string
	env            map[string]string
	runs           []standInRun
	sentinel       bool
	lines          string
	programs       []prepushExec
	took           time.Duration
	started, ended time.Time
	bound          prepushBound
}

type prepushOutput struct {
	stdout, merged testlog.Buffer
}

func (o *prepushOutput) streams() (stdout, stderr io.Writer) {
	return io.MultiWriter(&o.stdout, &o.merged), &o.merged
}

type standInRun struct {
	env               map[string]string
	pwd, source, head string
	ref, common, dir  string
}

type prepushRunning struct {
	pid          int
	dir, standIn string
	output       *prepushOutput
	done         <-chan struct{}
}

func (p *prepushRunning) printed() string {
	return p.output.String()
}

func (o *prepushOutput) String() string {
	return o.merged.String()
}

func (p *prepushRunning) waitFor(cond func() bool) bool {
	for {
		if cond() {
			return true
		}
		select {
		case <-p.done:
			return cond()
		case <-time.After(50 * time.Millisecond):
		}
	}
}

func (r *prepushRig) pushDir(push int64) string {
	return filepath.Join(r.root, "pushes", strconv.FormatInt(push, 10))
}

func (r *prepushRig) push(t *testing.T, repo string, p prepushPush) prepushResult {
	t.Helper()
	kit := p.kit
	if kit == nil {
		kit = r.kit
	}
	res := prepushResult{dir: r.pushDir(r.pushes.Add(1)), bound: kit.bound}
	res.tmp = filepath.Join(res.dir, "tmp")
	mark := res.dir
	t.Cleanup(func() { killMarked(t, mark) })
	standIn := filepath.Join(res.dir, "stand-in")
	lines := filepath.Join(res.dir, "update-lines")
	env := r.environment(t, kit, res.dir, p)
	res.env = map[string]string{}
	for _, entry := range env {
		name, value, _ := strings.Cut(entry, "=")
		res.env[name] = value
	}
	argv := slices.Clone(p.args)
	if argv[0] == "git" || argv[0] == "jj" {
		argv[0] = filepath.Join(kit.bin, argv[0])
	}
	trace := filepath.Join(res.dir, "trace")
	if p.record {
		recorder, err := prepushRecorderPath()
		if err != nil {
			t.Fatal(err)
		}
		argv = prepushRecorderArgs(recorder, trace, argv)
	}
	span, attr, waitDelay := 5*time.Minute, &syscall.SysProcAttr{Setpgid: true}, time.Second
	var end time.Time
	var expired <-chan time.Time
	var status string
	if p.setsid {
		if status, _ = prepushLookup(env, prepushHarnessHookStatus); status == "" {
			t.Fatalf("%s: a push in a session of its own names no file in %s, whose being there is the step's end its leak check is read at", strings.Join(p.args, " "), prepushHarnessHookStatus)
		}
		end = time.Now().Add(testwait.Remaining(t))
		expired = time.After(time.Until(end))
		span, attr, waitDelay = time.Until(end)+time.Second, &syscall.SysProcAttr{Setsid: true}, 0
	}
	ctx, cancel := context.WithTimeout(context.Background(), span)
	defer cancel()
	command := exec.CommandContext(ctx, argv[0], argv[1:]...)
	command.Dir, command.Env, command.SysProcAttr, command.WaitDelay = repo, env, attr, waitDelay
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	started := time.Now()
	var output prepushOutput
	command.Stdout, command.Stderr = output.streams()
	if err := command.Start(); err != nil {
		t.Fatalf("%s: %v", strings.Join(p.args, " "), err)
	}
	done := make(chan struct{})
	var acted sync.WaitGroup
	if p.during != nil {
		running := &prepushRunning{pid: command.Process.Pid, dir: res.dir, standIn: standIn, output: &output, done: done}
		acted.Go(func() { p.during(t, running) })
	}
	actedOut := func() {
		close(done)
		acted.Wait()
	}
	waited := make(chan error, 1)
	go func() { waited <- command.Wait() }()
	if p.setsid {
		for {
			if _, err := os.Stat(status); err == nil {
				break
			} else if !errors.Is(err, os.ErrNotExist) {
				actedOut()
				t.Fatal(err)
			}
			select {
			case <-expired:
				actedOut()
				t.Fatalf("%s: the hook wrote no exit status before its testwait bound expired; the processes the push started:\n%s",
					strings.Join(p.args, " "), strings.Join(leftOf(t, res.dir, time.Now()), "\n"))
			case <-time.After(50 * time.Millisecond):
			}
		}
		session := strconv.Itoa(command.Process.Pid)
		outside := func(process prepushProcess) bool { return process.stat[3] != session }
		if left := leftWhere(t, res.dir, time.Now(), outside); len(left) > 0 {
			actedOut()
			t.Fatalf("%s: processes the push started outside its own session are alive once the step has ended (the hook wrote its status):\n%s",
				strings.Join(p.args, " "), strings.Join(left, "\n"))
		}
	}
	var err error
	select {
	case err = <-waited:
	case <-expired:
		actedOut()
		t.Fatalf("%s: the push's output did not close before its testwait bound expired; the processes the push started:\n%s",
			strings.Join(p.args, " "), strings.Join(leftOf(t, res.dir, time.Now()), "\n"))
	}
	res.ended = time.Now()
	actedOut()
	res.took = res.ended.Sub(started)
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
	deadline := res.ended.Add(10 * time.Second)
	if clock := prepushStarted.FindStringSubmatch(res.out); clock != nil {
		seconds, err := strconv.ParseInt(clock[1], 10, 64)
		if err != nil {
			t.Fatal(err)
		}
		res.started = time.Unix(seconds, 0)
		if clock[2] != strconv.Itoa(kit.bound.bound) {
			t.Errorf("the step's first line names the bound %s s, want the kit's %d s", clock[2], kit.bound.bound)
		}
		if bound := res.started.Add(time.Duration(kit.bound.bound) * time.Second); bound.Before(deadline) {
			deadline = bound
		}
	}
	if p.setsid {
		deadline = end
	}
	if left := leftOf(t, res.dir, deadline); len(left) > 0 {
		t.Errorf("processes the push started are left after it ended:\n%s", strings.Join(left, "\n"))
	}
	worktrees := r.worktrees(t, repo)
	others := slices.DeleteFunc(slices.Clone(worktrees[min(1, len(worktrees)):]), func(worktree string) bool {
		return p.others != "" && strings.HasPrefix(worktree, p.others+"/")
	})
	if len(worktrees) == 0 || len(others) > 0 {
		t.Errorf("git worktree list names %q after the push, want the repository's own worktree alone", worktrees)
	}
	res.runs = standInRuns(t, standIn)
	if _, err := os.Stat(filepath.Join(standIn, "sentinel")); err == nil {
		res.sentinel = true
	} else if !errors.Is(err, os.ErrNotExist) {
		t.Fatal(err)
	}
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

var prepushStarted = regexp.MustCompile(`prepush: started at ([0-9]+), bound ([0-9]+) s`)

func prepushRecorderPath() (string, error) {
	recorder, set := os.LookupEnv(leakguard.PrepushStraceVar)
	refused := func(why string) error {
		return fmt.Errorf("%s %s. Run bazel/tools/prepush-strace/install.sh <dir>. Set %[1]s to the absolute recorder path it prints", leakguard.PrepushStraceVar, why)
	}
	switch {
	case !set:
		return "", refused("is not set")
	case !filepath.IsAbs(recorder):
		return "", refused(fmt.Sprintf("is %q, not an absolute path", recorder))
	}
	info, err := os.Stat(recorder)
	switch {
	case err != nil:
		return "", refused(fmt.Sprintf("names no file the test can read: %v", err))
	case !info.Mode().IsRegular():
		return "", refused(fmt.Sprintf("names %s, which is not a regular file", recorder))
	case info.Mode()&0o111 == 0:
		return "", refused(fmt.Sprintf("names %s, which is not executable", recorder))
	}
	return recorder, nil
}

func prepushRecorderArgs(recorder, trace string, cmd []string) []string {
	return append([]string{recorder, "-f", "-qq", "-v", "-e", "trace=execve", "-e", "signal=none", "-s", "65535", "-o", trace}, cmd...)
}

func TestPrepushRecorderRequiresAbsoluteTool(t *testing.T) {
	// Not parallel: t.Setenv and t.Chdir change the process's PATH, recorder variable and working directory.
	strace := func(dir string, mode os.FileMode) string {
		t.Helper()
		path := filepath.Join(dir, "strace")
		if err := testexec.WriteFile(path, []byte("#!/bin/sh\nexit 0\n"), mode); err != nil {
			t.Fatal(err)
		}
		return path
	}
	onPath := t.TempDir()
	strace(onPath, 0o755)
	t.Setenv("PATH", onPath+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Chdir(onPath)
	other := t.TempDir()
	for _, tc := range []struct {
		name, value string
		unset       bool
	}{
		{name: "unset", unset: true},
		{name: "empty", value: ""},
		{name: "a bare name", value: "strace"},
		{name: "a relative path", value: "./strace"},
		{name: "a path to nothing", value: filepath.Join(other, "no-strace")},
		{name: "a directory", value: other},
		{name: "a file no one may execute", value: strace(other, 0o644)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.unset {
				publicfixtureenv.Unset(t, leakguard.PrepushStraceVar)
			} else {
				t.Setenv(leakguard.PrepushStraceVar, tc.value)
			}
			const installer = "bazel/tools/prepush-strace/install.sh"
			recorder, err := prepushRecorderPath()
			if err == nil || !strings.Contains(err.Error(), leakguard.PrepushStraceVar) || !strings.Contains(err.Error(), installer) {
				t.Errorf("prepushRecorderPath() = %q, %v; want a refusal that names %s and %s", recorder, err, leakguard.PrepushStraceVar, installer)
			}
		})
	}
	explicit := strace(t.TempDir(), 0o755)
	t.Setenv(leakguard.PrepushStraceVar, explicit)
	if recorder, err := prepushRecorderPath(); recorder != explicit || err != nil {
		t.Errorf("with %s=%s and another strace on PATH, prepushRecorderPath() = %q, %v; want %q", leakguard.PrepushStraceVar, explicit, recorder, err, explicit)
	}

	publicfixtureenv.Unset(t, leakguard.PrepushStraceVar)
	root := t.TempDir()
	r := &prepushRig{kit: &prepushKit{bin: filepath.Join(root, "bin"), git: fixturegit.CompiledGit(t)}, root: root, home: filepath.Join(root, "home")}
	r.setup = fixturegit.Isolated(t, r.home)
	repo := filepath.Join(root, "repo")
	r.setup.Run(root, fixturegit.InitWorkTree(repo, "main")...)
	if res := r.push(t, repo, prepushPush{args: []string{"/bin/sh", "-c", "echo pushed"}}); res.code != 0 || res.stdout != "pushed\n" {
		t.Errorf("a push that records nothing, with %s unset, exited %d and printed %q; want exit 0 and %q", leakguard.PrepushStraceVar, res.code, res.stdout, "pushed\n")
	}
	t.Setenv(leakguard.PrepushStraceVar, explicit)
	if value, ok := prepushLookup(r.environment(t, r.kit, t.TempDir(), prepushPush{record: true}), leakguard.PrepushStraceVar); ok {
		t.Errorf("a recorded push's environment holds %s=%s, which only the test process reads", leakguard.PrepushStraceVar, value)
	}
}

func TestPushStepRecorderRecordsExecs(t *testing.T) {
	t.Parallel()
	recorder, err := prepushRecorderPath()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	const script = `/usr/bin/printf '%s\n' "$@"; :`
	args := []string{"an argument with  two spaces", `a "double-quoted" one`, "it's single-quoted", `a back\slash`}
	const marker, mark = "PREPUSH_RECORDER_MARK", "the shell's own mark"
	argv := prepushRecorderArgs(recorder, trace, slices.Concat([]string{"/bin/sh", "-c", script, "sh"}, args))
	command := exec.CommandContext(testwait.Context(t), argv[0], argv[1:]...)
	command.Dir, command.Env = dir, []string{marker + "=" + mark}
	command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	command.Cancel = func() error { return syscall.Kill(-command.Process.Pid, syscall.SIGKILL) }
	command.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	command.Stdout, command.Stderr = &stdout, &stderr
	if err := command.Run(); err != nil {
		t.Fatalf("%q: %v\n%s", argv, err, &stderr)
	}
	if want := strings.Join(args, "\n") + "\n"; stdout.String() != want {
		t.Errorf("the recorded shell printed %q, want %q", stdout.String(), want)
	}
	want := [][]string{
		slices.Concat([]string{"/bin/sh", "/bin/sh", "-c", script, "sh"}, args),
		slices.Concat([]string{"/usr/bin/printf", "/usr/bin/printf", `%s\n`}, args),
	}
	programs := programsOf(t, trace, dir)
	if !slices.EqualFunc(programs, want, func(program prepushExec, argv []string) bool { return slices.Equal(program.argv, argv) }) {
		t.Fatalf("the recorder logged the programs %q, want the argument vectors %q", programs, want)
	}
	for _, program := range programs {
		if value, ok := prepushLookup(program.env, marker); !ok || value != mark {
			t.Errorf("%q started with the environment %q, want %s=%s in it", program.argv[0], program.env, marker, mark)
		}
	}
}

func (r *prepushRig) environment(t *testing.T, kit *prepushKit, dir string, p prepushPush) []string {
	t.Helper()
	for _, sub := range []string{filepath.Join(dir, "tmp"), filepath.Join(dir, "stand-in")} {
		if err := os.MkdirAll(sub, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	protocols := p.protocols
	if protocols == "" {
		protocols = "git"
	}
	system := p.system
	if system == "" {
		system = "/usr/bin:/bin"
	}
	env := slices.Concat([]string{"PATH=" + strings.Join(slices.Concat(p.path, []string{kit.bin, system}), ":")}, fixtureenv.Home(r.home), []string{
		"TMPDIR=" + filepath.Join(dir, "tmp"),
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_NOSYSTEM=1",
		"GIT_AUTHOR_NAME=Legion test", "GIT_AUTHOR_EMAIL=legion-test@example.invalid",
		"GIT_COMMITTER_NAME=Legion test", "GIT_COMMITTER_EMAIL=legion-test@example.invalid",
		"JJ_USER=Legion test", "JJ_EMAIL=legion-test@example.invalid",
	})
	for _, setting := range sandbox.GitConfigEnv() {
		env = append(env, setting.Name+"="+setting.Value)
	}
	env = append(env,
		"GIT_TERMINAL_PROMPT=0",
		"GIT_ALLOW_PROTOCOL="+protocols,
		leakguard.CheckVar+"="+r.check, prepushCheckLog+"="+filepath.Join(dir, "update-lines"),
		leakguard.RulesFileVar+"="+r.rules,
		prepushStandInLog+"="+filepath.Join(dir, "stand-in"),
		prepushPushMark+"="+dir,
	)
	return append(env, p.env...)
}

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
		for entry := range strings.SplitSeq(strings.TrimSuffix(read("env"), "\x00"), "\x00") {
			name, value, _ := strings.Cut(entry, "=")
			run.env[name] = value
		}
		run.pwd = strings.TrimSpace(read("pwd"))
		run.source = strings.TrimSpace(read("source"))
		run.head = strings.TrimSpace(read("head"))
		run.ref = strings.TrimSpace(read("ref"))
		run.common = strings.TrimSpace(read("common"))
		runs = append(runs, run)
	}
	return runs
}

func (r *prepushRig) checkRuns(t *testing.T, repo string, res prepushResult, commits ...string) {
	t.Helper()
	for i, run := range r.checkWorktrees(t, repo, res, commits) {
		commit := commits[i]
		if run.pwd != run.source {
			t.Errorf("the run of %s ran in %s, want the root of the worktree its check came from, %s", commit, run.pwd, run.source)
		}
		parent := run.env["PREPUSH_SCRATCH_PARENT"]
		if push := filepath.Dir(filepath.Dir(parent)); filepath.Dir(push) != res.tmp || !strings.HasPrefix(filepath.Base(push), "tmp.") ||
			filepath.Base(filepath.Dir(parent)) != "scratch" || filepath.Base(parent) != commit {
			t.Errorf("the run of %s had PREPUSH_SCRATCH_PARENT=%q, want <the push's own directory>/scratch/%s, the push's directory made by mktemp -d in its TMPDIR %s", commit, parent, commit, res.tmp)
		}
		if got, want := run.env["PREPUSH_FAILURE_MARKER"], parent+"/native-failures"; got != want {
			t.Errorf("the run of %s had PREPUSH_FAILURE_MARKER=%q, want %q in the commit's own directory", commit, got, want)
		}
		if got := run.env["PREPUSH_STANDIN_COMMIT"]; got != commit {
			t.Errorf("the step gave the bazel/prepush.sh of %s the commit %q, want the pushed commit", commit, got)
		}
		if got, want := run.env["PREPUSH_STANDIN_REF"], "refs/remotes/origin/HEAD"; got != want {
			t.Errorf("the step gave the bazel/prepush.sh of %s the ref %q, want %q, the remote-tracking ref of the destination's default branch", commit, got, want)
		}
		base := r.mergeBase(t, repo, commit)
		if got, set := run.env["PREPUSH_STANDIN_BASE"]; !set || got != base {
			t.Errorf("the run of %s read the merge base %q (set %t) of the step's two arguments, want %q, the merge base of the commit and refs/remotes/origin/HEAD", commit, got, set, base)
		}
		if value, ok := run.env["PREPUSH_DIR"]; ok {
			t.Errorf("the run of %s saw PREPUSH_DIR=%q, which the step takes out", commit, value)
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
				t.Errorf("the run of %s saw %s=%q, which the push did not carry and no program between it and the check adds", commit, name, value)
			}
		}
	}
}

func (r *prepushRig) checkWorktrees(t *testing.T, repo string, res prepushResult, commits []string) []standInRun {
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
	tmp, err := filepath.EvalSymlinks(res.tmp)
	if err != nil {
		t.Fatal(err)
	}
	common, err := filepath.EvalSymlinks(filepath.Join(root, ".git"))
	if err != nil {
		t.Fatal(err)
	}
	for i, run := range res.runs {
		commit := commits[i]
		worktrees := filepath.Dir(run.source)
		scratch := filepath.Dir(worktrees)
		parent := filepath.Dir(scratch)
		push := filepath.Dir(filepath.Dir(parent))
		if filepath.Base(run.source) != "head" || filepath.Base(worktrees) != "worktrees" || !strings.HasPrefix(filepath.Base(scratch), "prepush.") ||
			filepath.Base(parent) != commit || filepath.Base(filepath.Dir(parent)) != "scratch" ||
			filepath.Dir(push) != tmp || !strings.HasPrefix(filepath.Base(push), "tmp.") {
			t.Errorf("the check of %s came from %s, want bazel/prepush.sh's private worktree <the push's own directory>/scratch/%s/prepush.<random>/worktrees/head, the push's directory made by mktemp -d in its TMPDIR %s", commit, run.source, commit, tmp)
		}
		if run.source == root || strings.HasPrefix(run.source, root+"/") {
			t.Errorf("the check of %s came from %s, inside the checkout's working tree %s", commit, run.source, root)
		}
		if run.ref != "HEAD" {
			t.Errorf("the worktree the check of %s came from has HEAD naming %q, want it detached", commit, run.ref)
		}
		if got, err := filepath.EvalSymlinks(run.common); err != nil || got != common {
			t.Errorf("the worktree the check of %s came from is one of the repository %q (%v), want the checkout's own, %s", commit, run.common, err, common)
		}
		for _, name := range prepushGitContext {
			if value, ok := run.env[name]; ok {
				t.Errorf("the run of %s saw %s=%q, one of the Git context variables the step takes out", commit, name, value)
			}
		}
	}
	return res.runs
}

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

func (c prepushClient) deleteBookmark(t *testing.T, r *prepushRig, repo, name string) {
	t.Helper()
	if c == jjClient {
		r.jj(t, repo, "bookmark", "delete", name)
	}
}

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

const prepushCheckLabel = "check"

func (r *prepushRig) refusedFail(t *testing.T, res prepushResult, before string, failed ...string) {
	t.Helper()
	r.refusedAt(t, res, r.q, before, failed...)
	failedChecks(t, res, prepushCheckLabel)
}

func failedChecks(t *testing.T, res prepushResult, labels ...string) {
	t.Helper()
	for _, label := range labels {
		if !regexp.MustCompile(`(?m)prepush: ` + regexp.QuoteMeta(label) + `: FAIL;`).MatchString(res.out) {
			t.Errorf("the push's output holds no verdict of the stand-in bazel/prepush.sh's that names the failed check %s", label)
		}
	}
}

func (r *prepushRig) refusedAt(t *testing.T, res prepushResult, dest, before string, failed ...string) {
	t.Helper()
	r.refusedFor(t, res, dest, before, failed...)
	for _, commit := range failed {
		if !strings.Contains(res.out, "prepush "+commit+": FAIL") {
			t.Errorf("the push's output holds no line `prepush %s: FAIL`", commit)
		}
	}
}

func (r *prepushRig) refusedFor(t *testing.T, res prepushResult, dest, before string, failed ...string) {
	t.Helper()
	if res.code == 0 {
		t.Fatalf("the push exited 0, want it refused for a FAIL of %q", failed)
	}
	refusal := "prepush: the push is refused, since a check failed on " + strings.Join(failed, " ")
	if !regexp.MustCompile(`(?m)` + regexp.QuoteMeta(refusal) + `[ \t]*$`).MatchString(res.out) {
		t.Errorf("the push's output holds no refusal line %q", refusal)
	}
	if after := r.refs(t, dest); after != before {
		t.Errorf("the destination's refs moved from\n%s\nto\n%s\nfor a refused push", before, after)
	}
}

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

func saysLine(t *testing.T, res prepushResult, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !regexp.MustCompile(`(?m)^(git: )?` + regexp.QuoteMeta(line) + `[ \t]*$`).MatchString(res.out) {
			t.Errorf("the push's output holds no line %q", line)
		}
	}
}

var prepushStepLine = regexp.MustCompile(`(?m)^(git: )?prepush[ :]`)

func noStep(t *testing.T, res prepushResult) {
	t.Helper()
	if line := prepushStepLine.FindString(res.out); line != "" {
		t.Errorf("the push's output holds a line of the push step, which must not run for it")
	}
	if len(res.runs) > 0 {
		t.Errorf("the stand-in ran %d times, want none", len(res.runs))
	}
}

func prepushLookup(env []string, name string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

func (b prepushBound) stoppedLine(commit string) string {
	return fmt.Sprintf("prepush %s: incomplete, stopped by the %d-second bound", commit, b.bound)
}

func (b prepushBound) unrunLine(commit string) string {
	return fmt.Sprintf("prepush %s: not run, the %d-second bound was reached", commit, b.bound)
}

func (b prepushBound) stoppedFirstLine() string {
	return fmt.Sprintf("prepush: stopped by the %d-second bound before any commit started", b.bound)
}

func endedWithin(t *testing.T, res prepushResult) {
	t.Helper()
	if res.started.IsZero() {
		t.Fatalf("the push's output holds no first line of the step, `prepush: started at <epoch seconds>, bound <seconds> s`")
	}
	if limit := time.Duration(res.bound.bound+10) * time.Second; res.ended.Sub(res.started) > limit {
		t.Errorf("the push ended %s after the step's first line, want within %s", res.ended.Sub(res.started).Round(time.Second), limit)
	}
}

func endedByBound(t *testing.T, res prepushResult, status string) {
	t.Helper()
	if res.started.IsZero() {
		t.Fatal("the push's output holds no first line of the step, `prepush: started at <epoch seconds>, bound <seconds> s`")
	}
	hook, err := os.Stat(status)
	if err != nil {
		t.Fatalf("the hook wrote no exit status: %v", err)
	}
	if took, limit := hook.ModTime().Sub(res.started), time.Duration(res.bound.bound)*time.Second; took > limit {
		t.Errorf("the step ended %s after its first line, want within %s:\n%s", took, limit, res.out)
	}
}

type prepushHandRun struct {
	dir, scratch string
	release      *os.File
	command      *exec.Cmd
	output       prepushOutput
	exited       chan struct{}
	err          error
}

func (r *prepushRig) handRun(t *testing.T, repo, commit string) *prepushHandRun {
	t.Helper()
	dir := filepath.Join(r.root, "hand-run")
	pipe := func() (*os.File, *os.File) {
		read, write, err := os.Pipe()
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = read.Close()
			_ = write.Close()
		})
		return read, write
	}
	ready, signal := pipe()
	hold, release := pipe()
	h := &prepushHandRun{dir: dir, scratch: filepath.Join(dir, "scratch"), release: release, exited: make(chan struct{})}
	env := r.environment(t, r.kit, dir, prepushPush{})
	if err := os.MkdirAll(h.scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	consumer := filepath.Join(dir, "prepush.sh")
	writeExecutable(t, consumer, []byte(r.standIn["bazel/prepush.sh"]))
	h.command = exec.Command("bash", consumer, commit, "refs/remotes/origin/HEAD")
	h.command.Dir = repo
	h.command.Env = append(env, "PREPUSH_SCRATCH_PARENT="+h.scratch, "PREPUSH_FAILURE_MARKER="+filepath.Join(h.scratch, "native-failures"))
	h.command.ExtraFiles = []*os.File{signal, hold}
	h.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	h.command.Stdout, h.command.Stderr = h.output.streams()
	h.command.WaitDelay = 10 * time.Second
	if err := h.command.Start(); err != nil {
		t.Fatalf("start the hand run of bazel/prepush.sh: %v", err)
	}
	_ = signal.Close()
	_ = hold.Close()
	go func() {
		h.err = h.command.Wait()
		close(h.exited)
	}()
	t.Cleanup(func() {
		select {
		case <-h.exited:
		default:
			_ = syscall.Kill(-h.command.Process.Pid, syscall.SIGKILL)
			killMarked(t, h.dir)
			<-h.exited
		}
	})
	began := make(chan error, 1)
	go func() {
		var started [1]byte
		_, err := io.ReadFull(ready, started[:])
		began <- err
	}()
	timer := time.NewTimer(2 * time.Minute)
	defer timer.Stop()
	select {
	case err := <-began:
		if err != nil {
			t.Fatalf("the hand run of bazel/prepush.sh did not signal that its stand-in started: %v\n%s", err, h.output.String())
		}
	case <-h.exited:
		t.Fatalf("the hand run of bazel/prepush.sh ended (%v) before its stand-in started:\n%s", h.err, h.output.String())
	case <-timer.C:
		t.Fatalf("the hand run of bazel/prepush.sh started no stand-in within two minutes:\n%s", h.output.String())
	}
	return h
}

func standInRunsSoFar(log string) []string {
	index, err := os.ReadFile(filepath.Join(log, "runs"))
	if err != nil {
		return nil
	}
	var runs []string
	for line := range strings.Lines(string(index)) {
		runs = append(runs, strings.TrimSuffix(line, "\n"))
	}
	return runs
}

var prepushVerdict = regexp.MustCompile(`(?m)^(?:git: )?(prepush [^ :]+: .*?)[ \t]*$`)

func verdicts(t *testing.T, res prepushResult, lines ...string) {
	t.Helper()
	var got []string
	for _, match := range prepushVerdict.FindAllStringSubmatch(res.out, -1) {
		got = append(got, match[1])
	}
	if !slices.Equal(got, lines) {
		t.Errorf("the step's lines about the push's objects are %q, want %q", got, lines)
	}
}

func (r *prepushRig) systemWithout(t *testing.T, names ...string) string {
	t.Helper()
	dir := filepath.Join(r.root, "system-without-"+strings.Join(names, "-"))
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	for _, system := range []string{"/usr/bin", "/bin"} {
		entries, err := os.ReadDir(system)
		if err != nil {
			t.Fatal(err)
		}
		for _, entry := range entries {
			if entry.IsDir() || slices.Contains(names, entry.Name()) {
				continue
			}
			if err := os.Symlink(filepath.Join(system, entry.Name()), filepath.Join(dir, entry.Name())); err != nil && !errors.Is(err, os.ErrExist) {
				t.Fatal(err)
			}
		}
	}
	return dir
}
