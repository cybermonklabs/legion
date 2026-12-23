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
	"syscall"
	"testing"
	"time"

	publicfixtureenv "github.com/sjawhar/envoy/fixtureenv"
	"github.com/sjawhar/envoy/logtest"
	"github.com/sjawhar/envoy/testexec"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/leakguard"
	"github.com/sjawhar/legion/daemon/internal/leakguard/leakguardtest"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// prepushRig is one case's destinations and the runner of its setup: its own git daemon, Q (a bare
// repository behind it, on the kit's trusted list, whose main holds three commits of the fixture,
// main[2] its tip), a home that setup and every push share, the fixture rule file
// (leakguardtest.WriteRules) and the shared check (prepushCheck, leakguardtest.Write).
type prepushRig struct {
	kit          *prepushKit
	root, home   string
	setup        fixturegit.Runner
	daemon       *fixturegit.GitDaemon
	q, qURL      string
	main         []string
	rules, check string
	// standIn is the fixture's files, by their paths in a commit (prepushStandInFiles).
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

// bare makes a bare repository at path whose HEAD names main (fixturegit.InitBare), with git's
// automatic maintenance off (pinMaintenance).
func (r *prepushRig) bare(t *testing.T, path string) {
	t.Helper()
	r.git(t, r.root, fixturegit.InitBare(path, "main")[1:]...)
	r.pinMaintenance(t, path)
}

// tree is the fixture with files beside it, each a path in the tree to its content.
func (r *prepushRig) tree(files map[string]string) map[string]string {
	tree := maps.Clone(r.standIn)
	maps.Copy(tree, files)
	return tree
}

// withoutInterface is tree with no bazel/prepush.sh, as a commit of a branch that does not hold
// the script is.
func withoutInterface(tree map[string]string) map[string]string {
	delete(tree, "bazel/prepush.sh")
	return tree
}

// commit makes, in the git directory or repository at dir, a commit of tree with message and
// parents, by git's own plumbing, and answers it: no working tree, index or jj working copy is
// touched.
func (r *prepushRig) commit(t *testing.T, dir string, tree map[string]string, message string, parents ...string) string {
	t.Helper()
	args := []string{"commit-tree", r.mktree(t, dir, tree), "-m", message}
	for _, parent := range parents {
		args = append(args, "-p", parent)
	}
	return r.git(t, dir, args...)
}

// mktree writes, in the git directory or repository at dir, the tree of files, each a path under the
// tree to its content, and answers it: a file whose content begins with #! is a program (mode
// 100755), as the head's own scripts are, and each directory a path names is a tree of its own.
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
	r.jj(t, r.root, fixturegit.JJInit(dir, true)[1:]...)
	r.pinMaintenance(t, dir)
	r.jj(t, dir, "git", "remote", "add", "origin", url)
	r.jj(t, dir, "git", "fetch")
	// A git of 2.48 or later sets refs/remotes/origin/HEAD on fetch (remote.<name>.followRemoteHEAD),
	// which an older one leaves unset: the repository holds that ref only where head says so, whatever
	// git fetched. It is taken out rather than turned off in the configuration, since a key of the
	// section remote the guard does not know keeps a push guarded (knowsEveryInput).
	r.git(t, dir, "update-ref", "--no-deref", "-d", "refs/remotes/origin/HEAD")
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

// holds is the object refs/heads/<name> of the bare repository at dir names, "" for none: git
// rev-parse -q --verify answers a ref that is not there with status 1 alone, and any other failure
// fails the test.
func (r *prepushRig) holds(t *testing.T, dir, name string) string {
	t.Helper()
	out, err := r.setup.Try(dir, r.kit.git, "rev-parse", "-q", "--verify", "refs/heads/"+name)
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

// mergeBase is the merge base of commit and refs/remotes/origin/HEAD in repo, as bazel/prepush.sh
// reads it, and "" where there is none: the ref is not there (git rev-parse -q --verify answers
// status 1 alone) or the two have no common history (git merge-base answers status 1 alone). Any
// other failure of either fails the test, so a read that broke is never taken for no base.
func (r *prepushRig) mergeBase(t *testing.T, repo, commit string) string {
	t.Helper()
	var exited *exec.ExitError
	if out, err := r.setup.Try(repo, r.kit.git, "rev-parse", "-q", "--verify", "refs/remotes/origin/HEAD"); err != nil {
		if errors.As(err, &exited) && exited.ExitCode() == 1 {
			return ""
		}
		t.Fatalf("git rev-parse -q --verify refs/remotes/origin/HEAD in %s: %v\n%s", repo, err, out)
	}
	out, err := r.setup.Try(repo, r.kit.git, "merge-base", commit, "refs/remotes/origin/HEAD")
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

// prepushPush is one push of a case: its command line, whose first word git or jj names the kit's
// wrapper and any other word a program by its path; what the environment adds or replaces; the
// transports it may use (GIT_ALLOW_PROTOCOL, git where empty); and whether the recorder (strace)
// logs every program its process tree starts. The rest a case sets where it needs it: the kit
// whose wrappers, hook and legion the push runs (the rig's where nil); the directories its PATH
// holds first, and the system's directories after the wrappers (/usr/bin and /bin where empty);
// what the case does while the push runs (during); a session of the push's own, as a
// terminal's foreground group is, so a signal to its process group reaches git and the hook
// (setsid); and the worktrees git worktree list may name besides the repository's own once the
// push has ended: each under others.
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

// prepushResult is what one push did: its output and exit status, its own directory (dir) and
// TMPDIR (tmp), the environment it ran with, each stand-in run and whether any stand-in wrote its
// sentinel, the update lines the leak check read, and, recorded, every program its process tree
// started; how long it took, the clock the step's first line printed (started, zero where the
// step printed none) and when it ended; and the bound of the kit it ran through.
type prepushResult struct {
	// out is all the push printed, in the order it printed it, and stdout what of it went to its
	// standard output.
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

// prepushOutput is a push's output in the order it came, and its standard output apart. Each
// buffer holds its own lock: merged is what a case reads while the push runs, and stdout is read
// once the push has ended.
type prepushOutput struct {
	stdout, merged logtest.Buffer
}

// streams are the writers of a command's standard output, which goes to both buffers, and of its
// standard error, which goes to merged alone.
func (o *prepushOutput) streams() (stdout, stderr io.Writer) {
	return io.MultiWriter(&o.stdout, &o.merged), &o.merged
}

// standInRun is one run of the stand-in check, as check.sh recorded it: its environment, its
// working directory, the worktree its own file came from (source), the commit that worktree holds
// (head), what its HEAD names (ref), the common git directory of the repository it is a worktree
// of (common), and the run's own directory.
type standInRun struct {
	env               map[string]string
	pwd, source, head string
	ref, common, dir  string
}

// prepushRunning is a push while it runs, which a case acts on then (prepushPush.during): its
// process, its own directory and its stand-in's log, and what it has printed so far. done is
// closed once the push has ended, which ends each wait of the case's.
type prepushRunning struct {
	pid          int
	dir, standIn string
	output       *prepushOutput
	done         <-chan struct{}
}

// printed is all the push has printed so far.
func (p *prepushRunning) printed() string {
	return p.output.String()
}

// String is all of the output so far, as a command still writes it.
func (o *prepushOutput) String() string {
	return o.merged.String()
}

// waitFor is whether cond, read every 50 ms, came true before the push ended.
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

// push runs p from repo and reads back what it did. Its environment is the rig's (environment).
// Once it ends, no process that carries its mark may be left (leftOf), by ten seconds after its
// end or by the kit's bound after the step's first line, whichever comes first, and git worktree
// list in repo must name no worktree but repo's own and those p allows. A push started in a session
// of its own (p.setsid) is read at the step's end instead: it must name, in
// PREPUSH_HARNESS_HOOK_STATUS, the file gitKit's hook writes its status to once the step has
// exited, and once that file is there no process of the push outside its own session may be alive,
// at once; its output and every process it started are then waited for under testwait.Remaining.
// The step's first line, where it prints one, must name the kit's bound. A process of it that is
// still there when the test ends is killed then (killMarked).
func (r *prepushRig) push(t *testing.T, repo string, p prepushPush) prepushResult {
	t.Helper()
	kit := p.kit
	if kit == nil {
		kit = r.kit
	}
	r.pushes++
	res := prepushResult{dir: filepath.Join(r.root, "pushes", strconv.Itoa(r.pushes)), bound: kit.bound}
	res.tmp = filepath.Join(res.dir, "tmp")
	// However the case ends, each process that still carries the push's mark when the test ends is
	// killed then, by the pid the census read, so a case that failed leaves no process of its push
	// to the tests after it.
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
	// A push started in a session of its own (p.setsid) is one a case signals: git dies of the
	// signal at once, and the hook it ran goes on to its cleanup. The step's stop exits only once
	// kill_session's last pass finds no live process of the work's session, and gitKit's hook writes
	// its status (status) only once the step has exited. So the file's being there is the moment at
	// which no process of the push outside its own session may be alive, which is read at once: a
	// later reading would pass a step that never ended the work's session, whose every process ends
	// by itself sooner or later. The wait for that file gives up at one moment taken now (end,
	// testwait.Remaining), naming the processes the push started. After it come the hook's own
	// session's end and the push's: for `git push` the hook holds the push's output, and for
	// `jj git push`, whose git has pipes of its own, it outlives the output. Both run to end as
	// well, where a push whose output is still open fails the case naming its processes, and a
	// process still there after it is named. There is no WaitDelay, whose timer starts only at git's
	// exit, and the context outlives end by a second, so that the timer (expired), not the context's
	// kill of the group, ends a push still open then, and its processes are listed alive.
	span, attr, waitDelay := 5*time.Minute, &syscall.SysProcAttr{Setpgid: true}, time.Second
	var end time.Time
	var expired <-chan time.Time
	var status string
	if p.setsid {
		// gitKit's hook writes no status where the variable is empty, as where it is not there.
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
	// actedOut ends each wait of the case's and waits for what it does, before the push's reading
	// goes on or the case fails.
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
		// The step counts its bound from the whole second its first line prints.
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

// prepushStarted is the step's first line, which holds the clock it started at and its bound.
var prepushStarted = regexp.MustCompile(`prepush: started at ([0-9]+), bound ([0-9]+) s`)

// A distribution's strace of the same version can lack the correction the push tests need.
// PATH must not select it in place of the installer's build.
func prepushRecorderPath() (string, error) {
	recorder, set := os.LookupEnv(leakguard.PrepushStraceVar)
	refused := func(why string) error {
		return fmt.Errorf("%s %s. Run .github/actions/install-strace/install.sh <dir>. Set %[1]s to the absolute recorder path it prints", leakguard.PrepushStraceVar, why)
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
	// -v prints each program's environment whole, beside its arguments.
	return append([]string{recorder, "-f", "-qq", "-v", "-e", "trace=execve", "-e", "signal=none", "-s", "65535", "-o", trace}, cmd...)
}

func TestPrepushRecorderRequiresAbsoluteTool(t *testing.T) {
	// Not parallel: it sets environment variables and the working directory of the whole process
	// (fixtureenv.Unset, t.Setenv, t.Chdir).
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
			const installer = ".github/actions/install-strace/install.sh"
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

// This native smoke proves install/parser compatibility, not the stale-stop correction.
func TestPushStepRecorderRecordsExecs(t *testing.T) {
	t.Parallel()
	recorder, err := prepushRecorderPath()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	trace := filepath.Join(dir, "trace")
	// The `:` after printf keeps the shell from exec-ing printf as its last command, so printf is a
	// child the recorder follows (-f).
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

// environment is the environment of a push of p through kit whose own directory is dir, which it
// makes: the rig's home, a TMPDIR (dir/tmp) of the push's own, git's identity and no configuration
// file but the repository's, the runtime's git settings as the runtime renders them
// (sandbox.GitConfigEnv: GIT_CONFIG_COUNT, GIT_CONFIG_KEY_n and GIT_CONFIG_VALUE_n) and
// GIT_TERMINAL_PROMPT=0, its transports, the rig's rule file and shared check, the stand-in's log
// (dir/stand-in), the push's mark, and a PATH of p's directories, the wrappers and the system's
// programs: nothing more of the test process's, so a stand-in run's environment shows what the
// step added. p's own variables come last.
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

// checkRuns holds res's stand-in runs to one run for each of commits, in order, from repo, each as
// the step runs a commit's own bazel/prepush.sh and the stand-in hands its check the environment
// the step started it with: the check came from the private worktree of the pushed commit
// (checkWorktrees) and ran from its root; the push step named the commit's own directory under the
// push's (PREPUSH_SCRATCH_PARENT) and its failure marker there (PREPUSH_FAILURE_MARKER); the step
// gave bazel/prepush.sh the pushed commit and refs/remotes/origin/HEAD, the remote-tracking ref of
// the destination's default branch, as its two arguments, which the stand-in hands the check
// (PREPUSH_STANDIN_COMMIT, PREPUSH_STANDIN_REF) with the merge base it read of the two
// (PREPUSH_STANDIN_BASE), the merge base the test computes apart; none of PREPUSH_DIR and the eight
// Git context variables; the runtime's git settings and GIT_TERMINAL_PROMPT as the push set them;
// and no variable the push did not carry but those prepushAdded names, and no value of the push's
// own changed but PATH's, so the step gave the checks no secret.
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

// checkWorktrees holds res's runs to one run for each of commits, in order, from repo, each a check
// of the commit's own private worktree, and answers the runs: the commit its check's worktree
// holds is the pushed commit; that worktree is the one the stand-in bazel/prepush.sh makes for it,
// <the push's own directory>/scratch/<commit>/prepush.<random>/worktrees/head, where the step's
// contract has the script make its worktrees, under the push's TMPDIR, outside the checkout's
// working tree; its HEAD is detached; and it is a worktree of repo's own repository, which
// bazel/prepush.sh found from the root of repo's working tree, where the step runs it; and the check
// saw none of the eight Git context variables.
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

// prepushCheckLabel is the check of the fixture's list (standin/checks) whose work is check.sh, and
// so the check a FAIL of the harness's comes from.
const prepushCheckLabel = "check"

// refusedFail holds res to a refusal of the push to Q by the step for a FAIL of each of failed
// (refusedAt), whose failing check, check.sh's, the stand-in bazel/prepush.sh's verdict names.
func (r *prepushRig) refusedFail(t *testing.T, res prepushResult, before string, failed ...string) {
	t.Helper()
	r.refusedAt(t, res, r.q, before, failed...)
	failedChecks(t, res, prepushCheckLabel)
}

// failedChecks fails the test unless the push's output holds, for each of labels, the line in which
// the stand-in bazel/prepush.sh reports that check a FAIL: what the script prints reaches the push's
// output.
func failedChecks(t *testing.T, res prepushResult, labels ...string) {
	t.Helper()
	for _, label := range labels {
		if !regexp.MustCompile(`(?m)prepush: ` + regexp.QuoteMeta(label) + `: FAIL;`).MatchString(res.out) {
			t.Errorf("the push's output holds no verdict of the stand-in bazel/prepush.sh's that names the failed check %s", label)
		}
	}
}

// refusedAt holds res to a refusal of the push by the step for a FAIL of each of failed: the
// refusal line below the checks' own output that names them and no ref of the bare repository dest
// changed from before (refusedFor), and the FAIL line of each commit.
func (r *prepushRig) refusedAt(t *testing.T, res prepushResult, dest, before string, failed ...string) {
	t.Helper()
	r.refusedFor(t, res, dest, before, failed...)
	for _, commit := range failed {
		if !strings.Contains(res.out, "prepush "+commit+": FAIL") {
			t.Errorf("the push's output holds no line `prepush %s: FAIL`", commit)
		}
	}
}

// refusedFor holds res to a push refused by the step's refusal line, which names each of failed,
// with no ref of the bare repository dest changed from before.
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

// saysLine fails the test unless the push's output holds each of lines as a line of its own, as
// git prints it or as jj passes on a line its git printed (after `git: `, with blanks after it).
func saysLine(t *testing.T, res prepushResult, lines ...string) {
	t.Helper()
	for _, line := range lines {
		if !regexp.MustCompile(`(?m)^(git: )?` + regexp.QuoteMeta(line) + `[ \t]*$`).MatchString(res.out) {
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

// prepushLookup is the value env, entries of NAME=value, gives name, as exec reads it: the last.
func prepushLookup(env []string, name string) (string, bool) {
	for _, entry := range slices.Backward(env) {
		if key, value, ok := strings.Cut(entry, "="); ok && key == name {
			return value, true
		}
	}
	return "", false
}

// stoppedLine is the step's line for commit, which the bound b stopped, unrunLine the one for a
// commit b left unrun, and stoppedFirstLine the one for a work b stopped before any commit started.
func (b prepushBound) stoppedLine(commit string) string {
	return fmt.Sprintf("prepush %s: incomplete, stopped by the %d-second bound", commit, b.bound)
}

func (b prepushBound) unrunLine(commit string) string {
	return fmt.Sprintf("prepush %s: not run, the %d-second bound was reached", commit, b.bound)
}

func (b prepushBound) stoppedFirstLine() string {
	return fmt.Sprintf("prepush: stopped by the %d-second bound before any commit started", b.bound)
}

// endedWithin fails the test unless res ended within its kit's bound and 10 s more, for git's
// transfer, after the step's first line, which the step prints when the leak check has ended.
func endedWithin(t *testing.T, res prepushResult) {
	t.Helper()
	if res.started.IsZero() {
		t.Fatalf("the push's output holds no first line of the step, `prepush: started at <epoch seconds>, bound <seconds> s`")
	}
	if limit := time.Duration(res.bound.bound+10) * time.Second; res.ended.Sub(res.started) > limit {
		t.Errorf("the push ended %s after the step's first line, want within %s", res.ended.Sub(res.started).Round(time.Second), limit)
	}
}

// endedByBound fails the test unless the hook that wrote its exit status to the file status, as
// gitKit's hook does just before it exits and before git's transfer, wrote it within its kit's
// bound after the step's first line, whose whole second the step counts its bound from.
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

// prepushHandRun is bazel/prepush.sh run by hand in a repository beside a push, as a second run of
// the command the step runs (TestPushStepEndsEveryProcessOfTheSession): its own directory, the
// scratch parent its worktree is under, the file whose being there lets its held stand-in end, and
// the command, which exited once exited is closed.
type prepushHandRun struct {
	dir, scratch, release string
	command               *exec.Cmd
	output                prepushOutput
	exited                chan struct{}
	err                   error
}

// handRun starts bazel/prepush.sh in repo for commit, `bash bazel/prepush.sh <commit>
// refs/remotes/origin/HEAD` with the commit's own bazel/prepush.sh, as the step runs it, with the
// environment of a push of the rig's kit, a mark of its own, and a scratch parent and a failure
// marker of its own, as the step names them, and returns once its stand-in run has started, so its
// worktree is there. The run's stand-in is held (HOLD) until the test releases it.
func (r *prepushRig) handRun(t *testing.T, repo, commit string) *prepushHandRun {
	t.Helper()
	dir := filepath.Join(r.root, "hand-run")
	h := &prepushHandRun{dir: dir, scratch: filepath.Join(dir, "scratch"), release: filepath.Join(dir, "release"), exited: make(chan struct{})}
	env := r.environment(t, r.kit, dir, prepushPush{})
	if err := os.MkdirAll(h.scratch, 0o700); err != nil {
		t.Fatal(err)
	}
	consumer := filepath.Join(dir, "prepush.sh")
	writeExecutable(t, consumer, []byte(r.standIn["bazel/prepush.sh"]))
	h.command = exec.Command("bash", consumer, commit, "refs/remotes/origin/HEAD")
	h.command.Dir = repo
	h.command.Env = append(env, "PREPUSH_SCRATCH_PARENT="+h.scratch, "PREPUSH_FAILURE_MARKER="+filepath.Join(h.scratch, "native-failures"),
		prepushStandInRelease+"="+h.release)
	h.command.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	h.command.Stdout, h.command.Stderr = h.output.streams()
	h.command.WaitDelay = 10 * time.Second
	if err := h.command.Start(); err != nil {
		t.Fatalf("start the hand run of bazel/prepush.sh: %v", err)
	}
	go func() {
		h.err = h.command.Wait()
		close(h.exited)
	}()
	// A run the case did not let complete is killed with every process of its own: bazel/prepush.sh
	// runs each check in a process group of its own, which a kill of the command's group does not
	// reach.
	t.Cleanup(func() {
		select {
		case <-h.exited:
		default:
			_ = syscall.Kill(-h.command.Process.Pid, syscall.SIGKILL)
			killMarked(t, h.dir)
			<-h.exited
		}
	})
	for deadline := time.Now().Add(2 * time.Minute); ; time.Sleep(100 * time.Millisecond) {
		if _, err := os.Stat(filepath.Join(dir, "stand-in", "runs")); err == nil {
			return h
		}
		select {
		case <-h.exited:
			t.Fatalf("the hand run of bazel/prepush.sh ended (%v) before its stand-in started:\n%s", h.err, h.output.String())
		default:
		}
		if time.Now().After(deadline) {
			t.Fatalf("the hand run of bazel/prepush.sh started no stand-in within two minutes:\n%s", h.output.String())
		}
	}
}

// standInRunsSoFar is the directory of each stand-in run log records so far, one a line, in the
// order the runs came, as standInRuns reads them; none where log records none yet.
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

// prepushVerdict is a line of the step about one object or commit, `prepush <object>: …`, as git
// prints it or as jj passes on a line its git printed.
var prepushVerdict = regexp.MustCompile(`(?m)^(?:git: )?(prepush [^ :]+: .*?)[ \t]*$`)

// verdicts fails the test unless the step's lines about objects and commits in the push's output
// are lines, in order, and no more.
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

// systemWithout is a directory of links to every program of /usr/bin and /bin but those named,
// for a PATH that holds the system's programs less those.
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
