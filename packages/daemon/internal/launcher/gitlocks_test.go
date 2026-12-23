package launcher

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"golang.org/x/sys/unix"
)

const (
	lockCloneOwner = "acme"
	lockCloneRepo  = "widgets"
	lockCloneIssue = "infra-1"
)

type lockClone struct {
	t                                        *testing.T
	root, dir, clone, gitDir, worktree, repo string
}

func newLockClone(t *testing.T) *lockClone {
	t.Helper()
	return newLockCloneUnder(t, t.TempDir())
}

func newLockCloneUnder(t *testing.T, root string) *lockClone {
	t.Helper()
	located, err := workspace.Location(root, ghrepo.MustParse(lockCloneOwner+"/"+lockCloneRepo), lockCloneIssue)
	if err != nil {
		t.Fatal(err)
	}
	c := &lockClone{t: t, root: root, dir: located.Dir, clone: located.Clone}
	c.gitDir = filepath.Join(c.clone, ".git")
	c.worktree = filepath.Join(c.gitDir, "worktrees", lockCloneIssue)
	c.repo = filepath.Join(c.clone, ".jj", "repo")
	for _, dir := range []string{filepath.Join(c.gitDir, "refs", "heads"), c.worktree, filepath.Join(c.repo, "store"), filepath.Join(c.dir, ".jj")} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	c.write(filepath.Join(c.dir, ".jj", "repo"), c.repo+"\n")
	c.write(filepath.Join(c.repo, "store", "git_target"), c.gitDir+"\n")
	c.write(filepath.Join(c.worktree, "gitdir"), filepath.Join(c.dir, ".git")+"\n")
	c.write(filepath.Join(c.dir, ".git"), "gitdir: "+c.worktree+"\n")
	c.write(filepath.Join(c.gitDir, "HEAD"), "ref: refs/heads/main\n")
	return c
}

func (c *lockClone) write(path, content string) {
	c.t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		c.t.Fatal(err)
	}
}

func (c *lockClone) lock(name, content string, age time.Duration) string {
	c.t.Helper()
	return c.plant(filepath.Join(c.gitDir, filepath.FromSlash(name)), content, age)
}

func (c *lockClone) worktreeLock(name, content string, age time.Duration) string {
	c.t.Helper()
	return c.plant(filepath.Join(c.worktree, filepath.FromSlash(name)), content, age)
}

func (c *lockClone) plant(path, content string, age time.Duration) string {
	c.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		c.t.Fatal(err)
	}
	c.write(path, content)
	written := time.Now().Add(-age)
	if err := os.Chtimes(path, written, written); err != nil {
		c.t.Fatal(err)
	}
	return path
}

func (c *lockClone) sweep(log *lockedBuffer, proc string) *gitLockSweep {
	c.t.Helper()
	ws, err := workspace.WorkspaceOf(c.dir)
	if err != nil {
		c.t.Fatal(err)
	}
	return &gitLockSweep{
		proc: proc, guard: gitLockGuard, interval: gitLockInterval, recheck: time.Millisecond,
		remove: os.Remove, now: time.Now,
		git: "git", start: procgroup.NoReaper, launch: packHelperLaunch(c.t), firstBound: gitLockFirstPassBound,
		log: (&roleLog{stdout: log, stderr: log}).linef, ws: ws,
	}
}

func procRoot(t *testing.T, pids ...int) string {
	t.Helper()
	root := t.TempDir()
	for _, pid := range pids {
		if err := os.Symlink(filepath.Join("/proc", strconv.Itoa(pid)), filepath.Join(root, strconv.Itoa(pid))); err != nil {
			t.Fatal(err)
		}
	}
	return root
}

func blindProc(t *testing.T, comm string, states ...string) string {
	t.Helper()
	root := t.TempDir()
	const unreadable = "no directory of open files\n"
	files := map[string]string{"fd": unreadable, "comm": comm + "\n"}
	for i, state := range states {
		tid := 7 + i
		task := "task/" + strconv.Itoa(tid)
		if i == 0 {
			files["stat"] = fakeStatLine(tid, comm, state)
		}
		files[task+"/stat"] = fakeStatLine(tid, comm, state)
		files[task+"/fd"] = unreadable
	}
	writeProcFiles(t, filepath.Join(root, "7"), files)
	return root
}

func threadedProc(t *testing.T, lock string) string {
	t.Helper()
	root := t.TempDir()
	process := filepath.Join(root, "7")
	writeProcFiles(t, process, map[string]string{
		"comm": "git\n", "stat": fakeStatLine(7, "git", "Z"),
		"task/7/stat": fakeStatLine(7, "git", "Z"), "task/8/stat": fakeStatLine(8, "git", "S"),
	})
	for _, dir := range []string{"fd", "task/7/fd", "task/8/fd"} {
		if err := os.MkdirAll(filepath.Join(process, filepath.FromSlash(dir)), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Symlink(lock, filepath.Join(process, "task", "8", "fd", "3")); err != nil {
		t.Fatal(err)
	}
	return root
}

func fakeStatLine(tid int, comm, state string) string {
	return fmt.Sprintf("%d (%s) %s 1 7 7 0 -1\n", tid, comm, state)
}

func writeProcFiles(t *testing.T, process string, files map[string]string) {
	t.Helper()
	for name, content := range files {
		path := filepath.Join(process, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}
}

type gatedProc struct {
	dir   string
	gates []string
}

func newGatedProc(t *testing.T, pids ...int) *gatedProc {
	t.Helper()
	g := &gatedProc{dir: t.TempDir()}
	for _, name := range []string{"1", "9"} {
		process := filepath.Join(g.dir, name)
		if err := os.MkdirAll(process, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(process, "fd"), []byte("no directory of open files\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		comm := filepath.Join(process, "comm")
		if err := syscall.Mkfifo(comm, 0o600); err != nil {
			t.Fatal(err)
		}
		g.gates = append(g.gates, comm)
	}
	t.Cleanup(func() {
		for _, gate := range g.gates {
			if file, err := os.OpenFile(gate, os.O_RDONLY|syscall.O_NONBLOCK, 0); err == nil {
				_ = file.Close()
			}
		}
	})
	for index, pid := range pids {
		name := strconv.Itoa(2 + index)
		if err := os.Symlink(filepath.Join("/proc", strconv.Itoa(pid)), filepath.Join(g.dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	return g
}

func waitBound(t *testing.T) time.Duration {
	t.Helper()
	return testwait.Remaining(t)
}

func cleanupBound(t *testing.T) time.Duration {
	return testwait.Bounded(t, testwait.DefaultSpan, 10*time.Second)
}

func (g *gatedProc) through(t *testing.T, which string) {
	t.Helper()
	for _, gate := range g.gates {
		opened := make(chan error, 1)
		go func() {
			file, err := os.OpenFile(gate, os.O_WRONLY, 0)
			if err == nil {
				err = file.Close()
			}
			opened <- err
		}()
		bound := waitBound(t)
		select {
		case err := <-opened:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(bound):
			t.Fatalf("the sweep's %s holder read never reached %s in %s", which, gate, bound.Round(time.Second))
		}
		g.renew(t, gate)
	}
}

func (g *gatedProc) renew(t *testing.T, gate string) {
	t.Helper()
	next := gate + ".next"
	if err := syscall.Mkfifo(next, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(next, gate); err != nil {
		t.Fatal(err)
	}
}

func swept(path string) bool {
	_, err := os.Lstat(path)
	return errors.Is(err, fs.ErrNotExist)
}

func requireSwept(t *testing.T, log *lockedBuffer, path string) {
	t.Helper()
	if !swept(path) {
		t.Fatalf("the sweep left %s where it was; its log:\n%s", path, log.String())
	}
}

func requireLine(t *testing.T, log *lockedBuffer, want string) {
	t.Helper()
	for _, line := range strings.Split(log.String(), "\n") {
		if line == want {
			return
		}
	}
	t.Fatalf("the log holds no line %q; it holds:\n%s", want, log.String())
}

func requireKept(t *testing.T, log *lockedBuffer, path, why string) {
	t.Helper()
	if swept(path) {
		t.Fatalf("the sweep removed %s, which it had to keep (%s); its log:\n%s", path, why, log.String())
	}
	for _, line := range strings.Split(log.String(), "\n") {
		if strings.Contains(line, "kept the git lock "+strconv.Quote(path)+",") && strings.HasSuffix(line, ": "+why) {
			return
		}
	}
	t.Fatalf("the log holds no line keeping %s for %q; it holds:\n%s", path, why, log.String())
}

func requireRemoved(t *testing.T, log *lockedBuffer, path string) {
	t.Helper()
	requireSwept(t, log, path)
	if !strings.Contains(log.String(), "removed the git lock "+strconv.Quote(path)+",") {
		t.Fatalf("the sweep removed %s and wrote no line for it:\n%s", path, log.String())
	}
}

func awaitPass(t *testing.T, done <-chan struct{}, log *lockedBuffer) {
	t.Helper()
	bound := waitBound(t)
	select {
	case <-done:
	case <-time.After(bound):
		t.Fatalf("the pass did not return in %s; its log:\n%s", bound.Round(time.Second), log.String())
	}
}

func shortGitLockClock(t *testing.T, interval, recheck time.Duration) {
	t.Helper()
	previousInterval, previousRecheck := gitLockInterval, gitLockRecheck
	gitLockInterval, gitLockRecheck = interval, recheck
	t.Cleanup(func() { gitLockInterval, gitLockRecheck = previousInterval, previousRecheck })
}

func useSweepingLauncher(t *testing.T) {
	t.Helper()
	useGuardPod(t, newGuardPod(t), nil)
	useGitLockProc(t, procRoot(t, os.Getpid()))
	usePackHelper(t)
}

func useGitLockProc(t *testing.T, proc string) {
	t.Helper()
	previous := gitLockProc
	gitLockProc = proc
	t.Cleanup(func() { gitLockProc = previous })
}

func roleStart(generation uint64, ws string, env []string) shimwire.LauncherStart {
	return shimwire.LauncherStart{
		ID: "start-" + strconv.FormatUint(generation, 10), Generation: generation,
		Argv: []string{"/bin/sh", "-c", "exit 0"},
		Env:  append(append([]string{}, env...), "LEGION_WORKSPACE="+ws),
	}
}

func answersNothingFor(t *testing.T, conn *roleConn, d time.Duration) {
	t.Helper()
	if err := conn.conn.SetReadDeadline(time.Now().Add(d)); err != nil {
		t.Fatal(err)
	}
	line, err := conn.reader.ReadBytes('\n')
	var timeout net.Error
	if !errors.As(err, &timeout) || !timeout.Timeout() {
		t.Fatalf("the launcher answered %q (%v) while the sweep's first pass was held", line, err)
	}
	if err := conn.conn.SetReadDeadline(time.Time{}); err != nil {
		t.Fatal(err)
	}
}

func roleNamespaceHolder(t *testing.T, dir, lock string) int {
	t.Helper()
	cfg := RoleInitConfig{
		RolesDir: filepath.Join(dir, "roles"), Role: "tester", Generation: 1,
		Home: filepath.Join(dir, "home"), HomeMounts: filepath.Join(dir, "home-mounts"),
		FixedRoot: filepath.Join(dir, "fixed"),
		Argv:      []string{"/bin/sh", "-c", "exec 9<" + shellprefix.Literal(lock) + "; echo holding; exec sleep 300"},
	}
	dirs := []string{cfg.Home, cfg.HomeMounts}
	for _, name := range []string{RoleGHDir, RolePrivateDir, RoleStateDir} {
		dirs = append(dirs, filepath.Join(cfg.RolesDir, cfg.Role, name), filepath.Join(cfg.FixedRoot, name))
	}
	for _, path := range dirs {
		if err := os.MkdirAll(path, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	useRoleLayout(t, cfg.Home, cfg.HomeMounts, cfg.FixedRoot)
	out := &lockedBuffer{}
	process, err := newRoleProcess(cfg, os.Environ(), out, out)
	if err != nil {
		t.Fatal(err)
	}
	if err := process.start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = process.cmd.Process.Kill()
		_ = process.cmd.Wait()
		_ = process.status.Close()
	})
	var holder int
	testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the role's shim to open "+lock, func() bool {
		if !strings.Contains(out.String(), "holding") {
			return false
		}
		holder = childOf(t, process.cmd.Process.Pid)
		return holder != 0
	})
	return holder
}

func childOf(t *testing.T, parent int) int {
	t.Helper()
	entries, err := os.ReadDir("/proc")
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		status, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "status"))
		if err != nil {
			continue
		}
		for _, line := range strings.Split(string(status), "\n") {
			if rest, ok := strings.CutPrefix(line, "PPid:"); ok && strings.TrimSpace(rest) == strconv.Itoa(parent) {
				return pid
			}
		}
	}
	return 0
}

// The launcher's first pass removes every lock of the clone that no process holds open, whatever
// its age: it runs before the launcher serves any role and before it starts the pod's test
// database, so no process of the container can hold one, and a lock written a second before the
// pod started is as stale as one written a day before. The locks of the clone's own git directory
// and of the workspace's worktree entry go alike.
func TestTheFirstPassRemovesEveryLockAtLauncherStart(t *testing.T) {
	t.Parallel()
	t.Run("a lock whose name holds a newline writes one line", func(t *testing.T) {
		split := newLockClone(t)
		planted := split.lock("refs/heads/x\ntester: y.lock", "a role's", time.Second)
		log := &lockedBuffer{}
		s := split.sweep(log, procRoot(t, os.Getpid()))
		s.pass(context.Background(), true)
		requireSwept(t, log, planted)
		for _, line := range strings.Split(log.String(), "\n") {
			if strings.HasPrefix(line, "tester:") {
				t.Fatalf("the lock's name split the sweep's line and %q reads as the tester's own output:\n%s", line, log.String())
			}
		}
	})

	c := newLockClone(t)
	index := c.lock("index.lock", "one", time.Second)
	ref := c.lock("refs/heads/legion.lock", "two", time.Second)
	working := c.worktreeLock("index.lock", "three", time.Second)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.pass(context.Background(), true)
	for _, path := range []string{index, ref, working} {
		requireSwept(t, log, path)
		if !strings.Contains(log.String(), "removed the git lock "+strconv.Quote(path)+",") {
			t.Fatalf("the first pass removed %s and wrote no line for it:\n%s", path, log.String())
		}
	}

	t.Run("a clock pass keeps what the first pass removed unasked", func(t *testing.T) {
		again := c.lock("index.lock", "one", time.Second)
		clock := &lockedBuffer{}
		s := c.sweep(clock, procRoot(t, os.Getpid()))
		s.pass(context.Background(), false)
		if swept(again) {
			t.Fatalf("a clock pass removed a lock written a second ago:\n%s", clock.String())
		}
		if !strings.Contains(clock.String(), "younger than the "+gitLockGuard.String()+" guard") {
			t.Fatalf("the clock pass kept it and said %q", clock.String())
		}
	})
}

// A lock some process still holds open is never removed, the first pass included: two writers
// would then replace one file. The first pass's rule is about the age bound and the second read,
// not about the holder read, which costs one walk of /proc and keeps a lock open in a process the
// sweep did not expect — a `kubectl exec` into the container, a role's jj that raced the
// launcher's own start.
func TestTheFirstPassKeepsALockAProcessHoldsOpen(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	held := c.lock("index.lock", "held", time.Second)
	free := c.lock("refs/heads/legion.lock", "free", time.Second)
	file, err := os.OpenFile(held, os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.pass(context.Background(), true)
	if swept(held) {
		t.Fatalf("the first pass removed a lock this process holds open:\n%s", log.String())
	}
	if !strings.Contains(log.String(), "kept the git lock "+strconv.Quote(held)+",") ||
		!strings.Contains(log.String(), ": a process of the container holds it open") {
		t.Fatalf("the first pass kept %s and said:\n%s", held, log.String())
	}
	requireSwept(t, log, free)

	t.Run("the holder is read by device and inode", func(t *testing.T) {
		renamed := filepath.Join(filepath.Dir(held), "packed-refs.lock")
		if err := os.Rename(held, renamed); err != nil {
			t.Fatal(err)
		}
		moved := &lockedBuffer{}
		s := c.sweep(moved, procRoot(t, os.Getpid()))
		s.pass(context.Background(), true)
		if swept(renamed) {
			t.Fatalf("the pass removed the file the open descriptor points at:\n%s", moved.String())
		}
		if !strings.Contains(moved.String(), "kept the git lock "+strconv.Quote(renamed)+",") {
			t.Fatalf("the pass kept %s and said:\n%s", renamed, moved.String())
		}
	})
}

// A stale lock fails every git and jj the pod's roles run against the clone: it is the work a
// wedged clone costs the issue. The first pass runs before the first role starts, both ways the
// launcher reaches a workspace — from its own working directory, before it serves any role at all
// (TestTheLauncherTakesTheWorkspaceFromItsWorkingDirectory), and from the first role start, whose
// answer waits for the pass.
func TestTheFirstPassRunsBeforeTheFirstRoleStarts(t *testing.T) {
	// Not parallel: it writes the package variable containerInit (useContainerInit), which every
	t.Run("no role start is answered until the pass returns", func(t *testing.T) {
		requireRoleNamespaces(t)
		c := newLockClone(t)
		lock := c.lock("index.lock", "stale", time.Second)
		reached := make(chan string, 1)
		release := make(chan struct{})
		previous := gitLockRemove
		gitLockRemove = func(path string) error {
			select {
			case reached <- path:
			default:
			}
			<-release
			return os.Remove(path)
		}
		t.Cleanup(func() { gitLockRemove = previous })
		released := false
		free := func() {
			if !released {
				released = true
				close(release)
			}
		}
		defer free()
		t.Chdir(t.TempDir())
		useSweepingLauncher(t)
		f := newFleet(t, 5*time.Second, "tester")
		conn := f.role("tester")
		conn.send(roleStart(1, c.dir, nil))
		select {
		case path := <-reached:
			if path != lock {
				t.Fatalf("the pass held at the removal of %s, not of %s; the launcher's log:\n%s", path, lock, f.stderr.String())
			}
		case <-time.After(waitBound(t)):
			t.Fatalf("the launcher's pass never reached the removal of %s before its testwait bound expired; its log:\n%s", lock, f.stderr.String())
		}
		answersNothingFor(t, conn, 300*time.Millisecond)
		if swept(lock) {
			t.Fatal("the pass removed the lock while it was still held at its removal")
		}

		free()
		if got, ok := conn.reply().(shimwire.LauncherStartResult); !ok || !got.OK {
			t.Fatalf("the start answered %#v once the pass returned; the launcher's log:\n%s", got, f.stderr.String())
		}
		if !swept(lock) {
			t.Fatalf("the start was answered with %s still there; the launcher's log:\n%s", lock, f.stderr.String())
		}
	})
}

// An issue pod sets its roles container's working directory to the issue's workspace
// (internal/runtime/sandbox's podkind), so the launcher needs nothing from the daemon to know
// which clone is its own: it sweeps before it connects, and a role that starts at once works a
// clone whose stale locks are gone.
func TestTheLauncherTakesTheWorkspaceFromItsWorkingDirectory(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	c := newLockClone(t)
	lock := c.lock("index.lock", "stale", time.Second)
	worktree := c.worktreeLock("HEAD.lock", "stale", time.Second)
	t.Chdir(c.dir)
	useSweepingLauncher(t)
	f := newFleet(t, 2*time.Second, "tester")
	for _, path := range []string{lock, worktree} {
		if !swept(path) {
			t.Fatalf("the launcher connected with %s still there; its log:\n%s", path, f.stderr.String())
		}
		if !strings.Contains(f.stderr.String(), "removed the git lock "+strconv.Quote(path)+",") {
			t.Fatalf("the launcher removed %s and wrote no line for it:\n%s", path, f.stderr.String())
		}
	}
}

// The launcher's own sweep reads the /proc gitLockProc names and holds the rule a sweep over a
// /proc of a row's own holds (TestAClockPassKeepsALockWhoseGitHolderItCannotRead): a git whose
// open files cannot be read counts as a holder of every lock, so even the first pass, which
// removes every lock no process holds whatever its age, keeps the two the row above has it
// remove. It is that row's control: the /proc it reads is the one the row hands it, and not the
// machine's, where no such git need be running.
func TestTheLaunchersFirstPassKeepsEveryLockWhileAGitItCannotReadRuns(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	c := newLockClone(t)
	lock := c.lock("index.lock", "stale", time.Second)
	worktree := c.worktreeLock("HEAD.lock", "stale", time.Second)
	t.Chdir(c.dir)
	useSweepingLauncher(t)
	useGitLockProc(t, blindProc(t, "git"))
	f := newFleet(t, 2*time.Second, "tester")
	for _, path := range []string{lock, worktree} {
		requireKept(t, f.stderr, path, "a git or jj whose open files cannot be read is running")
	}
}

// A launcher whose working directory is no workspace the sweep can derive a clone for — here a
// directory the runtime's layout does not account for, which is every directory outside
// <state>/workspaces/<owner>/<name>/<issue> — says so once and sweeps nothing, since it has no
// clone to sweep. The first role start it serves names the workspace (LEGION_WORKSPACE), and
// that is the clone it sweeps, under the first pass's rule, before the start's own child runs.
func TestALauncherWhoseDirectoryIsNoWorkspaceSweepsAtTheFirstRoleStart(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	requireRoleNamespaces(t)
	c := newLockClone(t)
	lock := c.lock("index.lock", "stale", time.Second)
	elsewhere := t.TempDir()
	t.Chdir(elsewhere)
	useSweepingLauncher(t)
	f := newFleet(t, 5*time.Second, "tester")
	if !strings.Contains(f.stderr.String(), "working directory "+strconv.Quote(elsewhere)+" is no jj workspace") {
		t.Fatalf("the launcher's log names no working directory of its own:\n%s", f.stderr.String())
	}
	if swept(lock) {
		t.Fatalf("a launcher with no workspace swept a clone nothing named to it:\n%s", f.stderr.String())
	}

	conn := f.role("tester")
	if got := conn.start(roleStart(1, c.dir, nil)); !got.OK {
		t.Fatalf("the start answered %#v; the launcher's log:\n%s", got, f.stderr.String())
	}
	if !swept(lock) {
		t.Fatalf("the start named %s and the launcher swept nothing; its log:\n%s", c.dir, f.stderr.String())
	}
	if !strings.Contains(f.stderr.String(), "the git lock sweep works the workspace "+strconv.Quote(c.dir)) {
		t.Fatalf("the launcher swept the start's workspace and said:\n%s", f.stderr.String())
	}
	if !strings.Contains(f.stderr.String(), "removed the git lock "+strconv.Quote(lock)+",") {
		t.Fatalf("the launcher removed %s and wrote no line for it:\n%s", lock, f.stderr.String())
	}
}

// A derivation that failed is the sweep's answer for the pod's life. learn records that it has
// taken a workspace before it derives, so a start that arrives later finds one already taken and
// derives nothing: were the two the other way round, that later start's learn would run
// sweep(ctx, true), the first pass's rule — every unheld lock goes, whatever its age and with no
// second read — over a clone the pod's roles are already working, and that rule holds only while
// no process of the container can hold a lock.
//
// It drives the sweep's own learn and needs no launcher and no role namespaces of its own.
func TestALearnWhoseDerivationFailedLearnsNothingFromALaterStart(t *testing.T) {
	t.Parallel()
	broken := newLockClone(t)
	stale := broken.lock("index.lock", "stale", time.Hour)
	gitdir := filepath.Join(broken.worktree, "gitdir")
	broken.write(gitdir, filepath.Join(filepath.Dir(broken.dir), "infra-2", ".git")+"\n")
	log := &lockedBuffer{}
	s := &gitLockSweep{
		proc: procRoot(t, os.Getpid()), guard: gitLockGuard, interval: gitLockInterval,
		recheck: time.Millisecond, remove: os.Remove, now: time.Now,
		git: "git", start: procgroup.NoReaper, firstBound: gitLockFirstPassBound,
		log: (&roleLog{stdout: log, stderr: log}).linef,
	}
	s.learn(context.Background(), broken.dir)
	refusal := fmt.Sprintf("the clone of %s: no git worktree entry's gitdir names the workspace %s, not even that of the entry %s, which its .git names", broken.dir, broken.dir, broken.worktree)
	if !strings.Contains(log.String(), refusal) {
		t.Fatalf("the learn that could derive no git directory said:\n%s", log.String())
	}
	if swept(stale) {
		t.Fatalf("a sweep that derived no git directory removed %s:\n%s", stale, log.String())
	}

	broken.write(gitdir, filepath.Join(broken.dir, ".git")+"\n")
	s.learn(context.Background(), broken.dir)
	if s.ws.Dir != "" {
		t.Fatalf("a second start gave the sweep the workspace %q, which it derived with a role of the pod running", s.ws.Dir)
	}
	if swept(stale) {
		t.Fatalf("a second start made the sweep remove %s:\n%s", stale, log.String())
	}
	if strings.Contains(log.String(), "the git lock sweep works the workspace") {
		t.Fatalf("a second start made the sweep take a workspace it had already taken:\n%s", log.String())
	}
}

// The sweep ends with the container's context, and Run waits for it as it waits for the pod's
// test database: a pass still walking a clone after Run returned would be the launcher writing to
// a volume the pod is giving up.
func TestTheSweepStopsWithTheContainerContextBeforeRunReturns(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	t.Run("the ticker ends with the context", func(t *testing.T) {
		c := newLockClone(t)
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.interval = 20 * time.Millisecond
		ctx, cancel := context.WithCancel(context.Background())
		done := s.serve(ctx)
		cancel()
		select {
		case <-done:
		case <-time.After(waitBound(t)):
			t.Fatalf("the sweep's ticker outlived the container's context, and had not returned before its testwait bound expired; its log:\n%s", log.String())
		}
	})

	t.Run("Run waits for the ticker", func(t *testing.T) {
		c := newLockClone(t)
		shortGitLockClock(t, 20*time.Millisecond, time.Millisecond)
		t.Chdir(c.dir)
		useSweepingLauncher(t)
		served := make(chan (<-chan struct{}), 1)
		previous := gitLockServed
		gitLockServed = func(done <-chan struct{}) { served <- done }
		t.Cleanup(func() { gitLockServed = previous })
		f := newFleet(t, 2*time.Second, "tester")
		running := c.lock("refs/heads/running.lock", "stale", time.Hour)
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the sweep's clock to remove "+running, func() bool { return swept(running) })

		f.cancel()
		select {
		case err := <-f.result:
			f.result <- err
		case <-time.After(waitBound(t)):
			t.Fatalf("Run did not return after its context ended, before its testwait bound expired; the launcher's log:\n%s", f.stderr.String())
		}
		var ticker <-chan struct{}
		select {
		case ticker = <-served:
		default:
			t.Fatal("Run returned with no git lock sweep started: the launcher swept nothing")
		}
		select {
		case <-ticker:
		default:
			t.Fatalf("Run returned before the sweep's ticker goroutine did: a pass can still run after the container's own process is gone; the launcher's log:\n%s", f.stderr.String())
		}
	})

	t.Run("Run waits for a pass under way", func(t *testing.T) {
		c := newLockClone(t)
		shortGitLockClock(t, 20*time.Millisecond, time.Millisecond)
		reached := make(chan string, 1)
		release := make(chan struct{})
		var removed atomic.Bool
		previousRemove := gitLockRemove
		gitLockRemove = func(path string) error {
			select {
			case reached <- path:
			default:
			}
			<-release
			err := os.Remove(path)
			removed.Store(true)
			return err
		}
		t.Cleanup(func() { gitLockRemove = previousRemove })
		released := false
		free := func() {
			if !released {
				released = true
				close(release)
			}
		}
		defer free()
		served := make(chan (<-chan struct{}), 1)
		previousServed := gitLockServed
		gitLockServed = func(done <-chan struct{}) { served <- done }
		t.Cleanup(func() { gitLockServed = previousServed })
		t.Chdir(c.dir)
		useSweepingLauncher(t)
		f := newFleet(t, 2*time.Second, "tester")
		running := c.lock("refs/heads/running.lock", "stale", time.Hour)
		select {
		case path := <-reached:
			if path != running {
				t.Fatalf("the sweep's clock held at the removal of %s, not of %s; the launcher's log:\n%s", path, running, f.stderr.String())
			}
		case <-time.After(waitBound(t)):
			t.Fatalf("the sweep's clock never reached the removal of %s; the launcher's log:\n%s", running, f.stderr.String())
		}

		returned := make(chan bool, 1)
		go func() {
			err := <-f.result
			taken := removed.Load()
			f.result <- err
			returned <- taken
		}()
		f.cancel()
		conn := f.role("tester")
		if err := conn.conn.SetReadDeadline(time.Now().Add(waitBound(t))); err != nil {
			t.Fatal(err)
		}
		for {
			if _, err := conn.reader.ReadBytes('\n'); err != nil {
				var timeout net.Error
				if errors.As(err, &timeout) && timeout.Timeout() {
					t.Fatalf("the tester's connection stayed open after the container's context ended; the launcher's log:\n%s", f.stderr.String())
				}
				break
			}
		}
		select {
		case <-returned:
			t.Fatalf("Run returned while a pass of its sweep was still held inside a removal: the sweep outlived the container's own process; the launcher's log:\n%s", f.stderr.String())
		case <-time.After(500 * time.Millisecond):
		}

		free()
		select {
		case taken := <-returned:
			if !taken {
				t.Fatalf("Run returned before the pass of its sweep it was ended inside had taken its lock: it did not wait for its sweep; the launcher's log:\n%s", f.stderr.String())
			}
		case <-time.After(waitBound(t)):
			t.Fatalf("Run did not return after its context ended and its sweep's pass was let go; the launcher's log:\n%s", f.stderr.String())
		}
		if !swept(running) {
			t.Fatalf("the held pass's lock %s is still there after Run returned", running)
		}
		select {
		case ticker := <-served:
			select {
			case <-ticker:
			default:
				t.Fatalf("Run returned before the sweep's ticker goroutine did: a pass can still run after the container's own process is gone; the launcher's log:\n%s", f.stderr.String())
			}
		default:
			t.Fatal("Run returned with no git lock sweep started: the launcher swept nothing")
		}
	})
}

// The sweep runs again on its clock for the life of the pod, with no role start between the
// passes: a lock a role leaves at any point of the pod's life is removed within an interval of
// becoming stale, which is the whole of what this half of the change is for.
func TestTheSweepRunsAgainOnItsClockForTheLifeOfThePod(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.interval = 20 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	done := s.serve(ctx)
	t.Cleanup(func() { cancel(); testwait.Receive(t, "the sweep's ticker to return", done) })
	for _, name := range []string{"index.lock", "refs/heads/one.lock", "refs/heads/two.lock"} {
		path := c.lock(name, "stale", time.Hour)
		line := "removed the git lock " + strconv.Quote(path) + ","
		testwait.WithinPolling(t, waitBound(t), testwait.Poll, "the clock pass that removes "+path, func() bool {
			return strings.Contains(log.String(), line)
		})
		if !swept(path) {
			t.Fatalf("the clock pass wrote its line for %s and left the file where it was:\n%s", path, log.String())
		}
	}

	t.Run("a refusal after the locks were listed is written once", func(t *testing.T) {
		blind := newLockClone(t)
		stale := blind.lock("index.lock", "stale", time.Hour)
		log := &lockedBuffer{}
		s := blind.sweep(log, filepath.Join(t.TempDir(), "no-proc"))
		s.pass(context.Background(), false)
		s.pass(context.Background(), false)
		if swept(stale) {
			t.Fatalf("a pass that could not read the container's processes removed %s:\n%s", stale, log.String())
		}
		if count := strings.Count(log.String(), "read the container's processes"); count != 1 {
			t.Fatalf("two passes wrote the refusal %d times:\n%s", count, log.String())
		}
	})
}

// A removal's line is what an operator reads out of the container's log once the pod is gone: the
// lock's path, how many bytes it held, when it was last written and how long before the pass that
// was.
func TestTheSweepLogsEachRemovalWithItsPathSizeTimeAndAge(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	const content = "ref: refs/heads/main\n"
	path := c.lock("packed-refs.lock", content, 0)
	written := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	if err := os.Chtimes(path, written, written); err != nil {
		t.Fatal(err)
	}
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t))
	s.now = func() time.Time { return written.Add(90*time.Minute + 400*time.Millisecond) }
	s.pass(context.Background(), true)
	requireSwept(t, log, path)
	requireLine(t, log, fmt.Sprintf("launcher: removed the git lock %q, %d bytes, last written %s (%s ago)",
		path, len(content), "2026-03-04T05:06:07Z", "1h30m0s"))
}

// A lock the sweep kept writes the same line, with `kept` for `removed` and the condition that
// kept it after a colon: the next pass decides it again, and the log says why this one did not.
func TestTheSweepLogsEachLockItKeepsWithTheConditionThatKeptIt(t *testing.T) {
	t.Parallel()
	written := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	const content = "ref: refs/heads/main\n"

	t.Run("a process of the container holds it open", func(t *testing.T) {
		c := newLockClone(t)
		path := c.lock("index.lock", content, 0)
		file, err := os.OpenFile(path, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.now = func() time.Time { return written.Add(2 * time.Hour) }
		s.pass(context.Background(), false)
		requireLine(t, log, fmt.Sprintf("launcher: kept the git lock %q, %d bytes, last written %s (%s ago): %s",
			path, len(content), "2026-03-04T05:06:07Z", "2h0m0s", "a process of the container holds it open"))
	})

	t.Run("it is younger than the guard", func(t *testing.T) {
		c := newLockClone(t)
		path := c.lock("index.lock", content, 0)
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t))
		s.guard = 90 * time.Second
		s.now = func() time.Time { return written.Add(time.Minute) }
		s.pass(context.Background(), false)
		if swept(path) {
			t.Fatalf("a lock a minute old went under a 90 s guard:\n%s", log.String())
		}
		requireLine(t, log, fmt.Sprintf("launcher: kept the git lock %q, %d bytes, last written %s (%s ago): %s",
			path, len(content), "2026-03-04T05:06:07Z", "1m0s", "it is younger than the 1m30s guard"))
	})
}

// A pass over a clone nobody wedged says nothing at all. A line a minute for the life of a pod
// would bury every line its roles write, and the sweep has nothing to report about a clone whose
// locks are where git left them: none.
func TestAPassThatFindsNoLockLogsNothing(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	c.plant(filepath.Join(c.gitDir, "packed-refs"), "# pack-refs with: peeled fully-peeled sorted\n", 0)
	c.plant(filepath.Join(c.worktree, "HEAD"), "ref: refs/heads/main\n", 0)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.pass(context.Background(), true)
	s.pass(context.Background(), false)
	if log.String() != "" {
		t.Fatalf("a pass over a clone with no lock wrote:\n%s", log.String())
	}
}

// A clock pass removes a lock no process holds open and nothing has written since the guard, in
// the clone's own git directory and in the issue workspace's worktree entry alike: the entry
// holds this workspace's HEAD, index and refs, which its git locks as it locks the clone's own
// files, so a pass that swept one and not the other would leave half the clone wedged. This is
// the pass the pod runs for its whole life, where the first pass's rule — no process of the
// container can hold a lock yet — no longer holds.
func TestAClockPassRemovesAnUnheldLockOfTheCloneAndTheWorktreeEntry(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	index := c.lock("index.lock", "one", time.Hour)
	ref := c.lock("refs/heads/legion.lock", "two", time.Hour)
	working := c.worktreeLock("index.lock", "three", time.Hour)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.pass(context.Background(), false)
	for _, path := range []string{index, ref, working} {
		requireRemoved(t, log, path)
	}
}

// The holder read decides a lock at either of a clock pass's two reads: a process that holds it
// open at the first, and a writer that takes it between the two, which is the second half of the
// third condition and the reason a pass reads twice at all. Two writers replacing one file is
// what either read prevents. A process's open files are read through a live thread of it, so a
// git whose thread-group leader has exited ahead of its other threads holds what they hold open.
func TestAClockPassKeepsALockAProcessHoldsOpen(t *testing.T) {
	t.Parallel()
	t.Run("a process holds it open at the first read", func(t *testing.T) {
		c := newLockClone(t)
		held := c.lock("index.lock", "held", time.Hour)
		file, err := os.OpenFile(held, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.recheck = time.Hour
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan struct{})
		go func() { defer close(done); s.pass(ctx, false) }()
		t.Cleanup(func() {
			cancel()
			select {
			case <-done:
			case <-time.After(cleanupBound(t)):
				t.Errorf("the sweep's pass did not return after the row cancelled it, by the teardown's bound")
			}
		})
		awaitPass(t, done, log)
		requireKept(t, log, held, "a process of the container holds it open")
	})

	t.Run("a writer takes it between the two reads", func(t *testing.T) {
		c := newLockClone(t)
		taken := c.lock("index.lock", "free at the first read", time.Hour)
		log := &lockedBuffer{}
		proc := newGatedProc(t, os.Getpid())
		s := c.sweep(log, proc.dir)
		done := make(chan struct{})
		go func() { defer close(done); s.pass(context.Background(), false) }()
		proc.through(t, "first")
		file, err := os.OpenFile(taken, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		defer file.Close()
		proc.through(t, "second")
		awaitPass(t, done, log)
		requireKept(t, log, taken, "a process of the container holds it open")
	})

	t.Run("a writer takes it between the two reads and writes into it", func(t *testing.T) {
		c := newLockClone(t)
		taken := c.lock("index.lock", "free at the first read", time.Hour)
		log := &lockedBuffer{}
		proc := newGatedProc(t, os.Getpid())
		s := c.sweep(log, proc.dir)
		done := make(chan struct{})
		go func() { defer close(done); s.pass(context.Background(), false) }()
		proc.through(t, "first")
		file, err := os.OpenFile(taken, os.O_RDWR, 0)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = file.Close() })
		written := time.Now().Add(-30 * time.Minute)
		if err := os.Chtimes(taken, written, written); err != nil {
			t.Fatal(err)
		}
		proc.through(t, "second")
		awaitPass(t, done, log)
		requireKept(t, log, taken, "a process of the container holds it open")
	})

	t.Run("a live thread of it holds it open after its leader has exited", func(t *testing.T) {
		c := newLockClone(t)
		held := c.lock("index.lock", "held", time.Hour)
		free := c.lock("refs/heads/legion.lock", "nobody's", time.Hour)
		log := &lockedBuffer{}
		s := c.sweep(log, threadedProc(t, held))
		s.pass(context.Background(), false)
		requireKept(t, log, held, "a process of the container holds it open")
		requireRemoved(t, log, free)
	})
}

// A role's git runs in the role's own user, mount and PID namespaces, where the launcher's sweep
// does not: the descriptor it holds is compared by device and inode, which the sweep reads
// through the container's own /proc, so a lock a role is writing is kept whatever namespace its
// writer is in. A comparison by the path the descriptor's link prints would be a comparison of
// two different mount namespaces' names for one file.
//
//nolint:paralleltest // it writes the package variable roleHome (roleNamespaceHolder), which parallel tests read.
func TestAClockPassKeepsALockAGitOfARoleNamespaceHoldsOpen(t *testing.T) {
	requireRoleNamespaces(t)
	scratch := namespaceScratch(t, "")
	c := newLockCloneUnder(t, filepath.Join(scratch, "issue"))
	held := c.lock("index.lock", "a role's git is writing this", time.Hour)
	free := c.lock("refs/heads/legion.lock", "nobody's", time.Hour)
	holder := roleNamespaceHolder(t, filepath.Join(scratch, "role"), held)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, holder, os.Getpid()))
	s.pass(context.Background(), false)
	requireKept(t, log, held, "a process of the container holds it open")
	requireRemoved(t, log, free)
}

// A process whose open files cannot be read is the one case the holder read cannot decide, and a
// git or jj is the kind of process that takes these locks: it counts as a holder of every lock of
// the read, so the pass keeps them all. The alternative is a pass that removes a lock the one
// process it could not read was writing. The first rows write no stat for that process, so the
// read cannot tell whether it has exited; they are the control of
// TestAClockPassRemovesALockWhoseUnreadableGitHasExited.
func TestAClockPassKeepsALockWhoseGitHolderItCannotRead(t *testing.T) {
	t.Parallel()
	for _, comm := range []string{"git", "jj"} {
		t.Run("a "+comm+" whose open files cannot be read", func(t *testing.T) {
			c := newLockClone(t)
			index := c.lock("index.lock", "stale", time.Hour)
			worktree := c.worktreeLock("HEAD.lock", "stale", time.Hour)
			log := &lockedBuffer{}
			s := c.sweep(log, blindProc(t, comm))
			s.pass(context.Background(), false)
			for _, path := range []string{index, worktree} {
				requireKept(t, log, path, "a git or jj whose open files cannot be read is running")
			}
		})
	}

	t.Run("a git whose leader has exited while another thread of it runs", func(t *testing.T) {
		c := newLockClone(t)
		index := c.lock("index.lock", "stale", time.Hour)
		worktree := c.worktreeLock("HEAD.lock", "stale", time.Hour)
		log := &lockedBuffer{}
		s := c.sweep(log, blindProc(t, "git", "Z", "S"))
		s.pass(context.Background(), false)
		for _, path := range []string{index, worktree} {
			requireKept(t, log, path, "a git or jj whose open files cannot be read is running")
		}
	})
}

// A git or jj none of whose threads runs has exited, and has closed every file it held, so the
// holder read passes it over and the pass removes the lock, though that process's open files
// cannot be read: Linux gives an exited task's fd directory to the machine's root alone
// (task_dump_owner in fs/proc/base.c), so a launcher that is not that root, as in a test's microVM
// stage, whose PID 1 reaps nothing, reads a git that a stop or a sweep ended as one whose files it
// cannot read. Its stat says it has exited: Z, a zombie, or X, one being reaped, with no other
// thread of it running. The same process with no stat to read keeps the lock
// (TestAClockPassKeepsALockWhoseGitHolderItCannotRead).
func TestAClockPassRemovesALockWhoseUnreadableGitHasExited(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		states []string
	}{
		{"a zombie", []string{"Z"}},
		{"one being reaped", []string{"X"}},
		{"a zombie whose other thread has exited too", []string{"Z", "Z"}},
	} {
		for _, comm := range []string{"git", "jj"} {
			t.Run("a "+comm+" that is "+tc.name, func(t *testing.T) {
				c := newLockClone(t)
				index := c.lock("index.lock", "stale", time.Hour)
				worktree := c.worktreeLock("HEAD.lock", "stale", time.Hour)
				log := &lockedBuffer{}
				s := c.sweep(log, blindProc(t, comm, tc.states...))
				s.pass(context.Background(), false)
				for _, path := range []string{index, worktree} {
					requireRemoved(t, log, path)
				}
			})
		}
	}
}

// Any other process whose open files cannot be read is passed over, and the lock goes: a pass
// that took every unreadable process for a holder would keep every lock of a container running
// anything the sweep cannot read into, and the wedged clone it exists to clear would stay wedged.
func TestAClockPassRemovesALockWhoseUnreadableProcessIsNoGitOrJJ(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	stale := c.lock("index.lock", "stale", time.Hour)
	log := &lockedBuffer{}
	s := c.sweep(log, blindProc(t, "bash"))
	s.pass(context.Background(), false)
	requireRemoved(t, log, stale)

	for _, comm := range []string{"git-remote-https", "git-remote-http"} {
		t.Run("a "+comm+" is no git", func(t *testing.T) {
			c := newLockClone(t)
			stale := c.lock("index.lock", "stale", time.Hour)
			log := &lockedBuffer{}
			s := c.sweep(log, blindProc(t, comm))
			s.pass(context.Background(), false)
			requireRemoved(t, log, stale)
		})
	}
}

// A lock younger than the guard is kept whatever /proc said, because the length of git's
// close-to-rename window is not measured here: a writer that took its lock a moment ago may hold
// no descriptor the walk can see yet, and a pass with no age bound would remove the lock of a
// write that is happening. The line names that condition with the sweep's own guard in it.
func TestAClockPassKeepsALockYoungerThanTheGuard(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	young := c.lock("index.lock", "a live writer's", 5*time.Minute)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.guard = time.Hour
	s.pass(context.Background(), false)
	requireKept(t, log, young, "it is younger than the 1h0m0s guard")

	t.Run("the same lock older than the guard goes", func(t *testing.T) {
		old := c.lock("refs/heads/legion.lock", "a killed writer's", 2*time.Hour)
		log := &lockedBuffer{}
		s := c.sweep(log, procRoot(t, os.Getpid()))
		s.guard = time.Hour
		s.pass(context.Background(), false)
		requireRemoved(t, log, old)
	})
}

// The holder read and the age read are two instants of a clone that is being written, so a lock
// the pass is about to remove is read a second time and kept unless it is the same file, last
// written at the same moment: a writer that took it between the two reads leaves a file whose
// mtime moved, or another file altogether at that path, and neither is the lock the pass decided
// to remove.
func TestAClockPassKeepsALockThatChangedBetweenTheTwoReads(t *testing.T) {
	t.Parallel()
	t.Run("its last write moved", func(t *testing.T) {
		c := newLockClone(t)
		path := c.lock("index.lock", "stale at the first read", time.Hour)
		log := &lockedBuffer{}
		proc := newGatedProc(t, os.Getpid())
		s := c.sweep(log, proc.dir)
		done := make(chan struct{})
		go func() { defer close(done); s.pass(context.Background(), false) }()
		proc.through(t, "first")
		written := time.Now().Add(-30 * time.Minute)
		if err := os.Chtimes(path, written, written); err != nil {
			t.Fatal(err)
		}
		proc.through(t, "second")
		awaitPass(t, done, log)
		requireKept(t, log, path, "it changed between the two reads")
	})

	t.Run("another file took its place", func(t *testing.T) {
		c := newLockClone(t)
		path := c.lock("index.lock", "stale at the first read", time.Hour)
		log := &lockedBuffer{}
		proc := newGatedProc(t, os.Getpid())
		s := c.sweep(log, proc.dir)
		done := make(chan struct{})
		go func() { defer close(done); s.pass(context.Background(), false) }()
		proc.through(t, "first")
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		c.plant(path, "a second writer's", time.Hour)
		proc.through(t, "second")
		awaitPass(t, done, log)
		requireKept(t, log, path, "it changed between the two reads")
	})

	t.Run("another file took its place while the first stays open", func(t *testing.T) {
		c := newLockClone(t)
		path := c.lock("index.lock", "stale at the first read", time.Hour)
		log := &lockedBuffer{}
		proc := newGatedProc(t, os.Getpid())
		s := c.sweep(log, proc.dir)
		done := make(chan struct{})
		go func() { defer close(done); s.pass(context.Background(), false) }()
		proc.through(t, "first")
		first, err := os.Open(path)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = first.Close() })
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		c.plant(path, "a second writer's", time.Hour)
		proc.through(t, "second")
		awaitPass(t, done, log)
		requireKept(t, log, path, "it changed between the two reads")
	})
}

// A second read that fails, with anything but the lock being gone, shows no change: the pass keeps
// the lock and names the failure. Here a file takes the place of the lock's directory between the
// reads, so the lock's path reads as no directory.
func TestAClockPassKeepsALockWhoseSecondReadFails(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	path := c.lock("refs/heads/legion.lock", "stale at the first read", time.Hour)
	log := &lockedBuffer{}
	proc := newGatedProc(t, os.Getpid())
	s := c.sweep(log, proc.dir)
	done := make(chan struct{})
	go func() { defer close(done); s.pass(context.Background(), false) }()
	proc.through(t, "first")
	heads := filepath.Dir(path)
	if err := os.Rename(heads, heads+".moved"); err != nil {
		t.Fatal(err)
	}
	c.write(heads, "no directory")
	proc.through(t, "second")
	awaitPass(t, done, log)
	_, read := os.Lstat(path)
	if read == nil {
		t.Fatalf("the lock's path still reads after its directory became a file: %s", path)
	}
	if !strings.Contains(log.String(), "kept the git lock "+strconv.Quote(path)+",") ||
		!strings.Contains(log.String(), fmt.Sprintf(": its second read failed (%q)", read)) {
		t.Fatalf("the log holds no line keeping %s for its failed second read (%v); it holds:\n%s", path, read, log.String())
	}
}

// The sweep waits for no quiet container: a git or jj of the issue that holds no descriptor of
// the lock keeps nothing, since the roles of a pod run git and jj all day and a pass that stood
// down while one was running would never run at all.
func TestAClockPassRemovesALockWhileAnotherGitRunsInTheContainer(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	stale := c.lock("index.lock", "stale", time.Hour)
	git := exec.Command("git", "hash-object", "--stdin")
	stdin, err := git.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := git.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = stdin.Close()
		_ = git.Wait()
	})
	pid := git.Process.Pid
	var comm []byte
	var state string
	var listed, exited bool
	if !testwait.Holds(waitBound(t), testwait.Poll, func() bool {
		comm, err = os.ReadFile(filepath.Join("/proc", strconv.Itoa(pid), "comm"))
		state, _, _, listed = statStateParentAndGroup("/proc", pid)
		exited = listed && liveTask("/proc", pid, state) == 0
		return exited || (err == nil && strings.TrimSpace(string(comm)) == "git")
	}) {
		t.Fatalf("the row's own git reads its comm as %q (%v)", comm, err)
	}
	if exited {
		_ = git.Wait()
		t.Fatalf("the row's own git exited before the pass (%v): its stat reads state %q, its comm %q",
			git.ProcessState, state, comm)
	}
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, git.Process.Pid, os.Getpid()))
	s.pass(context.Background(), false)
	requireRemoved(t, log, stale)
}

// The sweep answers for one workspace's locks and leaves every other file of the volume where it
// is: another workspace of the same clone has a pod of its own deciding its locks. A sweep that
// walked it would remove a lock a live writer outside this container holds.
func TestTheSweepLeavesAnotherWorkspacesWorktreeEntryAlone(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	c := newLockClone(t)
	ours := c.worktreeLock("index.lock", "ours", time.Hour)
	other := filepath.Join(c.gitDir, "worktrees", "infra-2")
	c.plant(filepath.Join(other, "gitdir"), filepath.Join(filepath.Dir(c.dir), "infra-2", ".git")+"\n", 0)
	theirs := c.plant(filepath.Join(other, "index.lock"), "another pod's", time.Hour)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.pass(context.Background(), false)
	requireRemoved(t, log, ours)
	if swept(theirs) {
		t.Fatalf("the sweep removed %s, which is no lock of its workspace; its log:\n%s", theirs, log.String())
	}
	if strings.Contains(log.String(), theirs) {
		t.Fatalf("the sweep named %s in its log, which it never reads:\n%s", theirs, log.String())
	}

	t.Run("a git_target rewritten while the pod runs moves no pass", func(t *testing.T) {
		elsewhere := filepath.Join(t.TempDir(), "another-role")
		planted := []string{
			c.plant(filepath.Join(elsewhere, ".git", "refs", "heads", "main.lock"), "a sibling role's", time.Hour),
			c.plant(filepath.Join(elsewhere, "refs", "heads", "main.lock"), "a sibling role's", time.Hour),
		}
		c.write(filepath.Join(c.repo, "store", "git_target"), filepath.Join(elsewhere, ".git")+"\n")
		mine := c.lock("packed-refs.lock", "ours", time.Hour)
		t.Chdir(c.dir)
		log := &lockedBuffer{}
		s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
		s.proc = procRoot(t, os.Getpid())
		s.recheck = time.Millisecond
		s.pass(context.Background(), false)
		for _, path := range planted {
			if swept(path) {
				t.Fatalf("the sweep removed %s, which only the rewritten git_target named; its log:\n%s", path, log.String())
			}
		}
		if strings.Contains(log.String(), elsewhere) {
			t.Fatalf("the sweep named the rewritten git directory %s in its log:\n%s", elsewhere, log.String())
		}
		requireRemoved(t, log, mine)
	})

	t.Run("a git_target a role rewrote before a roles container restart moves no new sweep", func(t *testing.T) {
		type decoyed struct {
			*lockClone
			sibling, old, fresh string
		}
		restarted := func(t *testing.T) decoyed {
			t.Helper()
			d := decoyed{lockClone: newLockClone(t)}
			d.sibling = filepath.Join(t.TempDir(), "roles", "sibling")
			d.old = d.plant(filepath.Join(d.sibling, "refs", "heads", "old.lock"), "a sibling role's", time.Hour)
			d.fresh = d.plant(filepath.Join(d.sibling, "refs", "heads", "fresh.lock"), "a sibling role's", 0)
			d.write(filepath.Join(d.repo, "store", "git_target"), d.sibling+"\n")
			return d
		}
		untouched := func(t *testing.T, d decoyed, log *lockedBuffer) {
			t.Helper()
			for _, path := range []string{d.old, d.fresh} {
				if swept(path) {
					t.Fatalf("the restarted container's first pass removed %s, which only the rewritten git_target named; its log:\n%s", path, log.String())
				}
			}
			if strings.Contains(log.String(), d.sibling) {
				t.Fatalf("the sweep named the rewritten git directory %s in its log:\n%s", d.sibling, log.String())
			}
		}

		t.Run("through the launcher's own working directory", func(t *testing.T) {
			d := restarted(t)
			mine := d.lock("index.lock", "ours", time.Hour)
			t.Chdir(d.dir)
			log := &lockedBuffer{}
			s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
			s.proc = procRoot(t, os.Getpid())
			s.pass(context.Background(), true)
			untouched(t, d, log)
			requireRemoved(t, log, mine)
		})

		t.Run("through the workspace the first role start names", func(t *testing.T) {
			d := restarted(t)
			mine := d.lock("index.lock", "ours", time.Hour)
			t.Chdir(t.TempDir())
			log := &lockedBuffer{}
			s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
			s.proc = procRoot(t, os.Getpid())
			s.learn(context.Background(), d.dir)
			untouched(t, d, log)
			requireRemoved(t, log, mine)
		})
	})
}

// A worktree entry's gitdir is a file every role of the pod can write, and both the derivation
// (workspace.WorkspaceOf) and every pass's walk (workspace.GitLocksOf) read the gitdir of every
// entry under the clone's worktrees, not only this workspace's. A role that makes another entry's
// gitdir a link to /dev/zero, or a fifo, must neither end PID 1 nor stall it: a read of /dev/zero
// to its end runs the launcher out of memory, and a read of a fifo waits for a writer for ever
// with the sweep's lock held, so a role start that learns waits behind it. Such an entry names
// no workspace and is skipped (internal/workspace's gitWorktreeEntries, which reads it through
// readGitdir): the pass returns, removes this workspace's own stale locks as ever, leaves the
// entry's and writes nothing of it. A gitdir the launcher may not open at all (a `chmod 000`) is
// skipped the same way rather than refusing the pass: one role must not be able to switch the
// sweep off with a sibling's entry.
//
// Each of readGitdir's guards has a row here that fails with that guard alone reverted: the
// link that names this workspace's .git (O_NOFOLLOW: followed, the sibling is taken for this
// workspace's entry and its lock removed), the fifo a writer holds open (the regular-file check:
// read, it waits for ever), and the terabyte whose first bytes name this workspace (read without
// the bound, it runs away; read to the bound and not refused there, those bytes name this
// workspace and the sibling's lock is removed).
//
// The sweep is built where the launcher builds it, from its own working directory, after the
// entry is planted: that is a roles container restarting on a volume a role planted one on,
// whose derivation reads every entry before the launcher serves anything. A clock pass follows,
// which is what a running pod reads every minute.
//
// A read that runs away or waits fails the row and not the run: the derivation and the pass run
// in a goroutine whose answer the row waits for with testwait.Receive, which fails it by name
// before the test binary's deadline, and a read of /dev/zero, or of the gitdir past a mebibyte,
// is ended by endRunawayReads, which the row fails on. The row's unstick runs once as the row
// ends and lets go one read the fifo holds; a second read can then wait on until the binary ends.
func TestTheSweepSkipsAWorktreeEntryWhoseGitdirIsNoFileGitWrote(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	var writer *os.File
	for _, row := range []struct {
		name    string
		plant   func(t *testing.T, c *lockClone, gitdir string)
		unstick func(gitdir string)
	}{
		{
			name: "a gitdir that links to /dev/zero",
			plant: func(t *testing.T, _ *lockClone, gitdir string) {
				if err := os.Symlink("/dev/zero", gitdir); err != nil {
					t.Fatal(err)
				}
			},
			unstick: func(string) {},
		},
		{
			name: "a gitdir that is a fifo",
			plant: func(t *testing.T, _ *lockClone, gitdir string) {
				if err := syscall.Mkfifo(gitdir, 0o600); err != nil {
					t.Fatal(err)
				}
			},
			unstick: func(gitdir string) {
				if file, err := os.OpenFile(gitdir, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = file.Close()
				}
			},
		},
		{
			name: "a gitdir that is a fifo a writer holds open",
			plant: func(t *testing.T, _ *lockClone, gitdir string) {
				if err := syscall.Mkfifo(gitdir, 0o600); err != nil {
					t.Fatal(err)
				}
				file, err := os.OpenFile(gitdir, os.O_RDWR, 0)
				if err != nil {
					t.Fatal(err)
				}
				writer = file
				t.Cleanup(func() { _ = file.Close() })
			},
			unstick: func(string) { _ = writer.Close() },
		},
		{
			name: "a gitdir that is a directory",
			plant: func(t *testing.T, _ *lockClone, gitdir string) {
				if err := os.Mkdir(gitdir, 0o755); err != nil {
					t.Fatal(err)
				}
			},
			unstick: func(string) {},
		},
		{
			name: "a gitdir the launcher may not open",
			plant: func(t *testing.T, c *lockClone, gitdir string) {
				c.write(gitdir, filepath.Join(filepath.Dir(c.dir), "infra-2", ".git")+"\n")
				if err := os.Chmod(gitdir, 0); err != nil {
					t.Fatal(err)
				}
				if file, err := os.Open(gitdir); err == nil {
					_ = file.Close()
					t.Fatalf("%s is readable at mode 000, so this row would prove nothing (is the test running as root?)", gitdir)
				}
			},
			unstick: func(string) {},
		},
		{
			name: "a gitdir that links to a file naming this workspace",
			plant: func(t *testing.T, c *lockClone, gitdir string) {
				named := filepath.Join(t.TempDir(), "gitdir")
				c.write(named, filepath.Join(c.dir, ".git")+"\n")
				if err := os.Symlink(named, gitdir); err != nil {
					t.Fatal(err)
				}
			},
			unstick: func(string) {},
		},
		{
			name: "a gitdir of a terabyte whose first bytes name this workspace",
			plant: func(t *testing.T, c *lockClone, gitdir string) {
				c.write(gitdir, boundFillingGitdir(c))
				if err := os.Truncate(gitdir, 1<<40); err != nil {
					t.Fatal(err)
				}
			},
			unstick: func(string) {},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := newLockClone(t)
			ours := c.lock("index.lock", "ours", time.Hour)
			entry := c.worktreeLock("HEAD.lock", "ours", time.Hour)
			sibling := filepath.Join(c.gitDir, "worktrees", "infra-2")
			theirs := c.plant(filepath.Join(sibling, "index.lock"), "nobody's", time.Hour)
			gitdir := filepath.Join(sibling, "gitdir")
			row.plant(t, c, gitdir)
			t.Chdir(c.dir)
			log := &lockedBuffer{}
			proc := procRoot(t, os.Getpid())
			stop := make(chan struct{})
			ranAway := endRunawayReads(t, stop, gitdir)
			done := make(chan struct{})
			go func() {
				defer close(done)
				s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
				s.proc, s.recheck = proc, time.Millisecond
				s.pass(context.Background(), false)
			}()
			t.Cleanup(func() { row.unstick(gitdir) })
			testwait.Receive(t, "the derivation and a clock pass over "+gitdir, done)
			close(stop)
			if ended := <-ranAway; ended > 0 {
				t.Fatalf("the sweep read %s past where any gitdir ends, and %d such read(s) had to be ended at end of file; the sweep's log:\n%s", gitdir, ended, log.String())
			}
			requireRemoved(t, log, ours)
			requireRemoved(t, log, entry)
			if swept(theirs) {
				t.Fatalf("the sweep removed %s, which is no lock of its workspace; its log:\n%s", theirs, log.String())
			}
			if strings.Contains(log.String(), sibling) {
				t.Fatalf("the sweep wrote a line naming the entry it skips:\n%s", log.String())
			}
		})
	}
}

const gitdirBound = 4096 + 1

func boundFillingGitdir(c *lockClone) string {
	own := filepath.Join(c.dir, ".git")
	return strings.Repeat("/", gitdirBound-1-len(own)) + own + "\n"
}

func endRunawayReads(t *testing.T, stop <-chan struct{}, gitdir string) <-chan int {
	t.Helper()
	null, err := os.Open(os.DevNull)
	if err != nil {
		t.Fatal(err)
	}
	parent, err := filepath.EvalSymlinks(filepath.Dir(gitdir))
	if err != nil {
		t.Fatal(err)
	}
	gitdir = filepath.Join(parent, filepath.Base(gitdir))
	ended := make(chan int, 1)
	go func() {
		defer null.Close()
		count := 0
		ticker := time.NewTicker(time.Millisecond)
		defer ticker.Stop()
		for {
			select {
			case <-stop:
				ended <- count
				return
			case <-ticker.C:
			}
			fds, err := os.ReadDir("/proc/self/fd")
			if err != nil {
				continue
			}
			for _, fd := range fds {
				target, err := os.Readlink(filepath.Join("/proc/self/fd", fd.Name()))
				if err != nil || (target != "/dev/zero" && target != gitdir) {
					continue
				}
				number, err := strconv.Atoi(fd.Name())
				if err != nil {
					continue
				}
				if target == gitdir {
					if offset, err := unix.Seek(number, 0, unix.SEEK_CUR); err != nil || offset <= 1<<20 {
						continue
					}
				}
				if unix.Dup2(int(null.Fd()), number) == nil {
					count++
				}
			}
		}
	}()
	return ended
}

var unreadableGitdirs = []struct {
	name  string
	plant func(t *testing.T, c *lockClone, gitdir string)
	cause func(gitdir string) string
}{
	{
		name: "a fifo",
		plant: func(t *testing.T, _ *lockClone, gitdir string) {
			if err := syscall.Mkfifo(gitdir, 0o600); err != nil {
				t.Fatal(err)
			}
		},
		cause: func(gitdir string) string { return gitdir + " is a fifo" },
	},
	{
		name: "a symlink to a file naming this workspace",
		plant: func(t *testing.T, c *lockClone, gitdir string) {
			named := filepath.Join(t.TempDir(), "gitdir")
			c.write(named, filepath.Join(c.dir, ".git")+"\n")
			if err := os.Symlink(named, gitdir); err != nil {
				t.Fatal(err)
			}
		},
		cause: func(gitdir string) string { return gitdir + " is a symlink" },
	},
	{
		name:  "a file that fills the bound",
		plant: func(_ *testing.T, c *lockClone, gitdir string) { c.write(gitdir, boundFillingGitdir(c)) },
		cause: func(gitdir string) string { return gitdir + " is larger than 4096 bytes" },
	},
	{
		name: "a directory",
		plant: func(t *testing.T, _ *lockClone, gitdir string) {
			if err := os.Mkdir(gitdir, 0o755); err != nil {
				t.Fatal(err)
			}
		},
		cause: func(gitdir string) string { return gitdir + " is a directory" },
	},
	{
		name: "a file the launcher may not open",
		plant: func(t *testing.T, c *lockClone, gitdir string) {
			c.write(gitdir, filepath.Join(c.dir, ".git")+"\n")
			if err := os.Chmod(gitdir, 0); err != nil {
				t.Fatal(err)
			}
			if file, err := os.Open(gitdir); err == nil {
				_ = file.Close()
				t.Fatalf("%s is readable at mode 000, so this row would prove nothing (is the test running as root?)", gitdir)
			}
		},
		cause: func(gitdir string) string { return "open " + gitdir + ": permission denied" },
	},
	{
		name:  "missing",
		plant: func(*testing.T, *lockClone, string) {},
		cause: func(gitdir string) string { return "open " + gitdir + ": no such file or directory" },
	},
}

func (c *lockClone) breakGitdir(t *testing.T, plant func(*testing.T, *lockClone, string)) {
	t.Helper()
	gitdir := filepath.Join(c.worktree, "gitdir")
	if err := os.RemoveAll(gitdir); err != nil {
		t.Fatal(err)
	}
	plant(t, c, gitdir)
}

func (c *lockClone) repairGitdir(t *testing.T) {
	t.Helper()
	gitdir := filepath.Join(c.worktree, "gitdir")
	if err := os.RemoveAll(gitdir); err != nil {
		t.Fatal(err)
	}
	c.write(gitdir, filepath.Join(c.dir, ".git")+"\n")
}

func (c *lockClone) unreadableEntry(cause string) string {
	return fmt.Sprintf("the clone of %s: the git worktree entry %s, which %s names, cannot be read: %s",
		c.dir, c.worktree, filepath.Join(c.dir, ".git"), cause)
}

// This workspace's own worktree entry, the one its .git names, holds the workspace's index,
// HEAD and refs, and its gitdir is a file a role of the pod can make unreadable while the pod
// runs, as it can any other entry's. Passed over in silence, as a sibling's is, the entry's locks
// — an index.lock that wedges every role's git — would stay for the container's life with no
// line saying why. The pass names the entry and the cause instead, once while the entry stays
// unreadable rather than once a minute, and sweeps the clone's git directory on every pass all
// the same: the git directory's own stale lock goes each time. An entry readable again is swept
// again and forgotten, so a second break is a second line.
//
// The sweep is the launcher's own, built from its working directory while the entry is sound,
// which is a running pod whose role breaks the entry after the derivation. This is case C of
// internal/workspace's gitWorktreeEntries table, a gitdir gone ("missing") among its causes.
func TestTheSweepNamesThisWorkspacesUnreadableWorktreeEntryOnceAndSweepsTheRest(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	for _, bad := range unreadableGitdirs {
		t.Run(bad.name, func(t *testing.T) {
			c := newLockClone(t)
			t.Chdir(c.dir)
			log := &lockedBuffer{}
			s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
			if s.ws.Dir == "" {
				t.Fatalf("the launcher derived no workspace from a sound clone; its log:\n%s", log.String())
			}
			s.proc, s.recheck = procRoot(t, os.Getpid()), time.Millisecond
			c.breakGitdir(t, bad.plant)
			line := fmt.Sprintf("launcher: the git lock sweep: %q",
				c.unreadableEntry(bad.cause(filepath.Join(c.worktree, "gitdir")))+"; the pass swept only the clone's git directory")
			entry := c.worktreeLock("index.lock", "ours", time.Hour)
			for range 3 {
				stale := c.lock("index.lock", "stale", time.Hour)
				s.pass(context.Background(), false)
				requireSwept(t, log, stale)
				if swept(entry) {
					t.Fatalf("the sweep removed %s, under an entry it could not read; its log:\n%s", entry, log.String())
				}
			}
			requireLine(t, log, line)
			if count := strings.Count(log.String(), line); count != 1 {
				t.Fatalf("three passes wrote the entry's line %d times, want once:\n%s", count, log.String())
			}

			t.Run("a repaired entry is swept, and a second break is a second line", func(t *testing.T) {
				c.repairGitdir(t)
				s.pass(context.Background(), false)
				requireRemoved(t, log, entry)
				if count := strings.Count(log.String(), line); count != 1 {
					t.Fatalf("the pass that read the repaired entry wrote its line again (%d in all):\n%s", count, log.String())
				}
				c.breakGitdir(t, bad.plant)
				s.pass(context.Background(), false)
				if count := strings.Count(log.String(), line); count != 2 {
					t.Fatalf("the entry broken a second time was written %d times in all, want twice:\n%s", count, log.String())
				}
			})
		})
	}
}

// The same entry unreadable before the launcher starts — a roles container restarting on a
// volume where a role broke it — is case C of internal/workspace's gitWorktreeEntries table: the
// derivation accepts the workspace, since the clone is the layout's and nothing under that entry
// is walked, so the restarted container still sweeps the clone's git directory. Its first pass
// removes a stale .git/refs/heads/main.lock and names the entry and the cause, and the passes
// that follow write that line no more. A refusal here would leave the container with no
// workspace for its life, and nothing would sweep .git: the init container does not run again
// on a container restart. "Serves no git worktree of it" would be false too: the entry is in
// place, and what is wrong with it is what the line says. The first role start's derivation
// accepts the workspace the same way.
func TestTheDerivationNamesThisWorkspacesUnreadableWorktreeEntry(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	for _, bad := range unreadableGitdirs {
		t.Run(bad.name, func(t *testing.T) {
			line := func(c *lockClone) string {
				return fmt.Sprintf("launcher: the git lock sweep: %q",
					c.unreadableEntry(bad.cause(filepath.Join(c.worktree, "gitdir")))+"; the pass swept only the clone's git directory")
			}
			t.Run("through the launcher's own working directory", func(t *testing.T) {
				c := newLockClone(t)
				c.breakGitdir(t, bad.plant)
				entry := c.worktreeLock("index.lock", "ours", time.Hour)
				t.Chdir(c.dir)
				log := &lockedBuffer{}
				s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
				requireLine(t, log, fmt.Sprintf("launcher: the git lock sweep works the workspace %q, which is the launcher's own working directory, and its clone %q", c.dir, c.clone))
				if s.ws.Dir != c.dir {
					t.Fatalf("a launcher whose own worktree entry is unreadable gave its sweep the workspace %q, want %q; log:\n%s", s.ws.Dir, c.dir, log.String())
				}
				s.proc, s.recheck = procRoot(t, os.Getpid()), time.Millisecond
				for pass := range 3 {
					stale := c.lock("refs/heads/main.lock", "stale", time.Hour)
					s.pass(context.Background(), pass == 0)
					requireRemoved(t, log, stale)
					if swept(entry) {
						t.Fatalf("the sweep removed %s, under an entry it could not read; its log:\n%s", entry, log.String())
					}
				}
				requireLine(t, log, line(c))
				if count := strings.Count(log.String(), line(c)); count != 1 {
					t.Fatalf("three passes wrote the entry's line %d times, want once:\n%s", count, log.String())
				}
				if strings.Contains(log.String(), "serves no git worktree") {
					t.Fatalf("the sweep says the clone serves no worktree of a workspace whose entry is in place:\n%s", log.String())
				}
			})
			t.Run("through the workspace the first role start names", func(t *testing.T) {
				c := newLockClone(t)
				c.breakGitdir(t, bad.plant)
				stale := c.lock("refs/heads/main.lock", "stale", time.Hour)
				t.Chdir(t.TempDir())
				log := &lockedBuffer{}
				s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
				s.proc = procRoot(t, os.Getpid())
				s.learn(context.Background(), c.dir)
				requireLine(t, log, fmt.Sprintf("launcher: the git lock sweep works the workspace %q, which the first role start named, and its clone %q", c.dir, c.clone))
				requireRemoved(t, log, stale)
				requireLine(t, log, line(c))
				if strings.Contains(log.String(), "serves no git worktree") {
					t.Fatalf("the sweep says the clone serves no worktree of a workspace whose entry is in place:\n%s", log.String())
				}
			})
		})
	}
}

// A launcher told its workspace (Config.Workspace, --workspace), as a pod that mounts a virtual
// workspace tells it while its container works in /legion, sweeps that workspace's clone, not its
// working directory's. The control is the same launcher told nothing: its working directory, which
// is no workspace, gives it none, and it waits for the first role start.
func TestTheSweepWorksTheWorkspaceItIsToldOverItsWorkingDirectory(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	c := newLockClone(t)
	cwd := t.TempDir()
	t.Chdir(cwd)
	log := &lockedBuffer{}
	s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, c.dir)
	requireLine(t, log, fmt.Sprintf("launcher: the git lock sweep works the workspace %q, which --workspace names, and its clone %q", c.dir, c.clone))
	if s.ws.Dir != c.dir || s.ws.Clone != c.clone {
		t.Fatalf("a launcher told the workspace %s in the working directory %s sweeps %+v; log:\n%s", c.dir, cwd, s.ws, log.String())
	}

	control := &lockedBuffer{}
	untold := newGitLockSweep((&roleLog{stdout: control, stderr: control}).linef, procgroup.NoReaper, RoleCover{}, "")
	if untold.ws.Dir != "" || !strings.Contains(control.String(), fmt.Sprintf("the git lock sweep's working directory %q is no jj workspace it can sweep", cwd)) {
		t.Fatalf("the control, a launcher told no workspace in the working directory %s, sweeps %+v; log:\n%s", cwd, untold.ws, control.String())
	}
}

// A launcher told the virtual workspace of a pod that got a checkout in its place, which
// workspace-init left a symbolic link to that checkout (workspace.ProvisionVirtual), sweeps the
// checkout's clone: it follows that one link to that one checkout. The control is the same virtual
// workspace linked to a path that itself reaches the checkout: the derivation refuses it as a link,
// and the sweep waits for the first role start.
func TestTheSweepWorksAFallbackPodsCheckoutThroughItsWorkspaceLink(t *testing.T) {
	// Not parallel: it writes the package variables virtualRoot and virtualStateDir.
	c := newLockClone(t)
	useVirtualPaths(t, filepath.Join(t.TempDir(), "vws", "workspaces"), c.root)
	link := linkFallback(t, c.dir, c.dir)
	log := &lockedBuffer{}
	s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, link)
	if s.ws.Dir != c.dir || s.ws.Clone != c.clone {
		t.Fatalf("a launcher told the fallback's link %s sweeps %+v, want the checkout %s and its clone %s; log:\n%s", link, s.ws, c.dir, c.clone, log.String())
	}

	elsewhere := filepath.Join(t.TempDir(), "elsewhere")
	if err := os.Symlink(c.dir, elsewhere); err != nil {
		t.Fatal(err)
	}
	linkFallback(t, c.dir, elsewhere)
	control := &lockedBuffer{}
	refused := newGitLockSweep((&roleLog{stdout: control, stderr: control}).linef, procgroup.NoReaper, RoleCover{}, link)
	if refused.ws.Dir != "" || !strings.Contains(control.String(), link+" is a symlink") {
		t.Fatalf("the control, %s linked to %s, sweeps %+v; log:\n%s", link, elsewhere, refused.ws, control.String())
	}
}

var unusablePointers = []struct {
	name  string
	plant func(t *testing.T, c *lockClone, pointer string) (says string, unstick func())
}{
	{
		name: "a fifo",
		plant: func(t *testing.T, _ *lockClone, pointer string) (string, func()) {
			if err := syscall.Mkfifo(pointer, 0o600); err != nil {
				t.Fatal(err)
			}
			return "cannot be read: " + pointer + " is a fifo", func() {
				if file, err := os.OpenFile(pointer, os.O_WRONLY|syscall.O_NONBLOCK, 0); err == nil {
					_ = file.Close()
				}
			}
		},
	},
	{
		name: "a fifo a writer holds open",
		plant: func(t *testing.T, _ *lockClone, pointer string) (string, func()) {
			if err := syscall.Mkfifo(pointer, 0o600); err != nil {
				t.Fatal(err)
			}
			writer, err := os.OpenFile(pointer, os.O_RDWR, 0)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = writer.Close() })
			return "cannot be read: " + pointer + " is a fifo", func() { _ = writer.Close() }
		},
	},
	{
		name: "a symlink to a file naming this workspace's entry",
		plant: func(t *testing.T, c *lockClone, pointer string) (string, func()) {
			named := filepath.Join(t.TempDir(), "pointer")
			c.write(named, "gitdir: "+c.worktree+"\n")
			if err := os.Symlink(named, pointer); err != nil {
				t.Fatal(err)
			}
			return "cannot be read: " + pointer + " is a symlink", func() {}
		},
	},
	{
		name: "a symlink to /dev/zero",
		plant: func(t *testing.T, _ *lockClone, pointer string) (string, func()) {
			if err := os.Symlink("/dev/zero", pointer); err != nil {
				t.Fatal(err)
			}
			return "cannot be read: " + pointer + " is a symlink", func() {}
		},
	},
	{
		name: "a file larger than 4096 bytes naming this workspace's entry",
		plant: func(_ *testing.T, c *lockClone, pointer string) (string, func()) {
			c.write(pointer, "gitdir: "+c.worktree+"\n"+strings.Repeat(" ", gitdirBound))
			return "cannot be read: " + pointer + " is larger than 4096 bytes", func() {}
		},
	},
	{
		name: "missing",
		plant: func(_ *testing.T, _ *lockClone, pointer string) (string, func()) {
			return "cannot be read: open " + pointer + ": no such file or directory", func() {}
		},
	},
	{
		name: "a file that names no entry",
		plant: func(_ *testing.T, c *lockClone, pointer string) (string, func()) {
			const garbage = "ref: refs/heads/main\n"
			c.write(pointer, garbage)
			return fmt.Sprintf("names none: %s/.git names no git worktree: %q", c.dir, garbage), func() {}
		},
	},
	{
		name: "a file naming a directory outside the clone",
		plant: func(t *testing.T, c *lockClone, pointer string) (string, func()) {
			elsewhere := filepath.Join(t.TempDir(), "worktrees", lockCloneIssue)
			c.plant(filepath.Join(elsewhere, "gitdir"), filepath.Join(c.dir, ".git")+"\n", 0)
			c.write(pointer, "gitdir: "+elsewhere+"\n")
			return fmt.Sprintf("names %s, which is no entry under %s", elsewhere, filepath.Join(c.gitDir, "worktrees")), func() {}
		},
	},
}

func (c *lockClone) noEntryNames(says string) string {
	return "the clone of " + c.dir + ": no git worktree entry's gitdir names the workspace " + c.dir +
		", and its .git, which would name its entry, " + says
}

func (c *lockClone) breakPointer(t *testing.T, plant func(*testing.T, *lockClone, string) (string, func())) (says string, unstick func()) {
	t.Helper()
	pointer := filepath.Join(c.dir, ".git")
	if err := os.Remove(pointer); err != nil {
		t.Fatal(err)
	}
	return plant(t, c, pointer)
}

func withinBound(t *testing.T, log *lockedBuffer, watched string, unstick func(), fn func()) {
	t.Helper()
	stop := make(chan struct{})
	ranAway := endRunawayReads(t, stop, watched)
	done := make(chan struct{})
	go func() {
		defer close(done)
		fn()
	}()
	t.Cleanup(unstick)
	testwait.Receive(t, "the sweep over "+watched, done)
	close(stop)
	if ended := <-ranAway; ended > 0 {
		t.Fatalf("the sweep read past where any pointer ends, and %d such read(s) had to be ended at end of file; its log:\n%s", ended, log.String())
	}
}

// Case B of internal/workspace's gitWorktreeEntries table before the launcher starts: no entry's
// gitdir names this workspace (its own entry's is gone), and its .git names no entry the walk can
// take. The derivation refuses, naming the .git's own error, and not "serves no git worktree":
// what is wrong is that file. The first role start's derivation refuses with the same reason, and
// no lock is removed.
//
// The .git is read here, since no entry is the workspace's own, and only through the bounded
// read: a fifo read with a plain open waits for a writer for ever with the sweep's lock held, a
// link followed to /dev/zero runs away, and a link followed, or a file read past the bound,
// names this workspace's entry and turns the refusal into case C's acceptance.
func TestTheDerivationRefusesAPointerThatNamesNoEntryItCanRead(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	for _, bad := range unusablePointers {
		t.Run(bad.name, func(t *testing.T) {
			c := newLockClone(t)
			stale := c.lock("refs/heads/main.lock", "stale", time.Hour)
			if err := os.Remove(filepath.Join(c.worktree, "gitdir")); err != nil {
				t.Fatal(err)
			}
			says, unstick := c.breakPointer(t, bad.plant)
			reason := c.noEntryNames(says)
			t.Chdir(c.dir)
			log := &lockedBuffer{}
			proc := procRoot(t, os.Getpid())
			var s *gitLockSweep
			withinBound(t, log, filepath.Join(c.dir, ".git"), unstick, func() {
				s = newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
				s.proc, s.recheck = proc, time.Millisecond
				s.learn(context.Background(), c.dir)
			})
			requireLine(t, log, fmt.Sprintf("launcher: the git lock sweep's working directory %q is no jj workspace it can sweep (%q); it takes its workspace from the first role start",
				c.dir, reason))
			requireLine(t, log, fmt.Sprintf("launcher: the git lock sweep: %q", "the workspace "+c.dir+": "+reason))
			if s.ws.Dir != "" {
				t.Fatalf("a launcher whose .git names no entry gave its sweep the workspace %q; log:\n%s", s.ws.Dir, log.String())
			}
			if swept(stale) {
				t.Fatalf("a sweep that derived no workspace removed %s; log:\n%s", stale, log.String())
			}
			if strings.Contains(log.String(), "serves no git worktree") {
				t.Fatalf("the refusal says the clone serves no worktree, where what is wrong is the workspace's .git:\n%s", log.String())
			}
		})
	}
}

// Case B of the table while the pod runs: a role breaks this workspace's .git and its own entry's
// gitdir after the derivation. Each pass still sweeps the clone's git directory, its stale lock
// gone each time, leaves the entry's locks, and names the .git's error once rather than once a
// minute. Each pass is waited for as the derivation's row above waits (withinBound).
func TestTheSweepNamesAPointerThatNamesNoEntryOnceAndSweepsTheGitDirectory(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	for _, bad := range unusablePointers {
		t.Run(bad.name, func(t *testing.T) {
			c := newLockClone(t)
			t.Chdir(c.dir)
			log := &lockedBuffer{}
			s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
			if s.ws.Dir == "" {
				t.Fatalf("the launcher derived no workspace from a sound clone; its log:\n%s", log.String())
			}
			s.proc, s.recheck = procRoot(t, os.Getpid()), time.Millisecond
			entry := c.worktreeLock("index.lock", "ours", time.Hour)
			if err := os.Remove(filepath.Join(c.worktree, "gitdir")); err != nil {
				t.Fatal(err)
			}
			says, unstick := c.breakPointer(t, bad.plant)
			line := fmt.Sprintf("launcher: the git lock sweep: %q",
				c.noEntryNames(says)+"; the pass swept only the clone's git directory")
			for range 3 {
				stale := c.lock("index.lock", "stale", time.Hour)
				withinBound(t, log, filepath.Join(c.dir, ".git"), unstick, func() { s.pass(context.Background(), false) })
				requireRemoved(t, log, stale)
				if swept(entry) {
					t.Fatalf("the sweep removed %s, under an entry no gitdir names this workspace in; its log:\n%s", entry, log.String())
				}
			}
			requireLine(t, log, line)
			if count := strings.Count(log.String(), line); count != 1 {
				t.Fatalf("three passes wrote the .git's line %d times, want once:\n%s", count, log.String())
			}
		})
	}
}

// Case D of the table: this workspace's .git names a sibling's entry, whose gitdir is readable and
// names that sibling, and no entry's gitdir names this workspace (its own entry's is gone). The
// .git chooses the line and nothing else: the sibling's lock is kept, the clone's git directory is
// swept each pass, and the line says no entry's gitdir names the workspace, once. A walk that took
// the entry the .git names for this workspace's own would remove a lock of another workspace's
// pod.
func TestTheSweepKeepsTheLocksOfTheEntryItsPointerNamesWhenNoEntryIsItsOwn(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	c := newLockClone(t)
	t.Chdir(c.dir)
	log := &lockedBuffer{}
	s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
	if s.ws.Dir == "" {
		t.Fatalf("the launcher derived no workspace from a sound clone; its log:\n%s", log.String())
	}
	s.proc, s.recheck = procRoot(t, os.Getpid()), time.Millisecond
	ours := c.worktreeLock("index.lock", "ours", time.Hour)
	sibling := filepath.Join(c.gitDir, "worktrees", "infra-2")
	c.plant(filepath.Join(sibling, "gitdir"), filepath.Join(filepath.Dir(c.dir), "infra-2", ".git")+"\n", 0)
	theirs := c.plant(filepath.Join(sibling, "index.lock"), "another pod's", time.Hour)
	if err := os.Remove(filepath.Join(c.worktree, "gitdir")); err != nil {
		t.Fatal(err)
	}
	c.write(filepath.Join(c.dir, ".git"), "gitdir: "+sibling+"\n")
	line := fmt.Sprintf("launcher: the git lock sweep: %q", "the clone of "+c.dir+": no git worktree entry's gitdir names the workspace "+c.dir+
		", not even that of the entry "+sibling+", which its .git names; the pass swept only the clone's git directory")
	for range 3 {
		stale := c.lock("index.lock", "stale", time.Hour)
		s.pass(context.Background(), false)
		requireRemoved(t, log, stale)
		for _, path := range []string{theirs, ours} {
			if swept(path) {
				t.Fatalf("the sweep removed %s, under an entry whose gitdir names no workspace of its own; its log:\n%s", path, log.String())
			}
		}
	}
	requireLine(t, log, line)
	if count := strings.Count(log.String(), line); count != 1 {
		t.Fatalf("three passes wrote the line %d times, want once:\n%s", count, log.String())
	}
}

// Case A of the table: an entry's gitdir names this workspace, so the walk sweeps it and writes
// no line, whatever the workspace's .git says. A .git pointing at a sibling's entry whose gitdir
// cannot be read is no reason to name that entry, in the launcher's passes or in the init
// container's sweep (workspace.RemoveStaleGitLocks), which would otherwise write a line about
// another workspace's entry and say it swept only the git directory, having swept this
// workspace's entry too. And a .git no read could finish, a fifo among them, holds no pass. What
// the row proves is that a sound own entry writes no line and holds no pass; it does not prove the
// .git is never read, since a read of it through readGitdir would never block either.
func TestTheSweepReadsNoPointerWhileThisWorkspacesEntryIsSound(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	t.Run("a pointer at a sibling whose gitdir cannot be read", func(t *testing.T) {
		c := newLockClone(t)
		sibling := filepath.Join(c.gitDir, "worktrees", "infra-2")
		if err := os.MkdirAll(sibling, 0o755); err != nil {
			t.Fatal(err)
		}
		if err := syscall.Mkfifo(filepath.Join(sibling, "gitdir"), 0o600); err != nil {
			t.Fatal(err)
		}
		theirs := c.plant(filepath.Join(sibling, "index.lock"), "another pod's", time.Hour)
		c.write(filepath.Join(c.dir, ".git"), "gitdir: "+sibling+"\n")
		quiet := func(t *testing.T, text string) {
			t.Helper()
			for _, said := range []string{sibling, "the git lock sweep: ", "swept only"} {
				if strings.Contains(text, said) {
					t.Fatalf("the sweep wrote %q, of a workspace whose own entry it swept:\n%s", said, text)
				}
			}
			if swept(theirs) {
				t.Fatalf("the sweep removed %s, another workspace's lock:\n%s", theirs, text)
			}
		}

		t.Run("the launcher's passes", func(t *testing.T) {
			entry := c.worktreeLock("index.lock", "ours", time.Hour)
			t.Chdir(c.dir)
			log := &lockedBuffer{}
			s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
			s.proc, s.recheck = procRoot(t, os.Getpid()), time.Millisecond
			s.pass(context.Background(), true)
			requireRemoved(t, log, entry)
			entry = c.worktreeLock("index.lock", "ours", time.Hour)
			s.pass(context.Background(), false)
			requireRemoved(t, log, entry)
			quiet(t, log.String())
		})
		t.Run("the init container's sweep", func(t *testing.T) {
			entry := c.worktreeLock("index.lock", "ours", time.Hour)
			ws, err := workspace.WorkspaceOf(c.dir)
			if err != nil {
				t.Fatal(err)
			}
			var lines []string
			if err := workspace.RemoveStaleGitLocks(ws, time.Now(), func(line string) { lines = append(lines, line) }); err != nil {
				t.Fatalf("the init container's sweep failed: %v", err)
			}
			text := strings.Join(lines, "\n")
			if !swept(entry) {
				t.Fatalf("the init container's sweep left %s; it wrote:\n%s", entry, text)
			}
			quiet(t, text)
		})
	})

	for _, bad := range unusablePointers {
		t.Run("a pointer that is "+bad.name, func(t *testing.T) {
			c := newLockClone(t)
			entry := c.worktreeLock("index.lock", "ours", time.Hour)
			_, unstick := c.breakPointer(t, bad.plant)
			t.Chdir(c.dir)
			log := &lockedBuffer{}
			proc := procRoot(t, os.Getpid())
			var s *gitLockSweep
			withinBound(t, log, filepath.Join(c.dir, ".git"), unstick, func() {
				s = newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
				s.proc, s.recheck = proc, time.Millisecond
				s.pass(context.Background(), false)
			})
			if s.ws.Dir != c.dir {
				t.Fatalf("a launcher whose own entry is sound derived the workspace %q, want %q; log:\n%s", s.ws.Dir, c.dir, log.String())
			}
			requireRemoved(t, log, entry)
			if strings.Contains(log.String(), "the git lock sweep: ") {
				t.Fatalf("a pass over a workspace whose own entry is sound wrote a line of the walk:\n%s", log.String())
			}
		})
	}
}

// A clone whose git directory is a symbolic link is refused before anything is answered, and the
// pass removes nothing: git never creates one, and a link a process of the issue planted would
// put every removal of the pass somewhere outside the clone. The refusal is the pass's one line.
//
// The link is planted after the sweep has its directory, which is the order a pod has: the
// launcher derives the clone's git directory before it serves a role, and a process of the issue
// that plants a link does it while the pod runs, so what refuses the link is the walk of each
// pass and not the one derivation.
func TestTheSweepRefusesASymlinkedGitDirectory(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	stale := c.lock("index.lock", "stale", time.Hour)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	elsewhere := c.gitDir + "-real"
	if err := os.Rename(c.gitDir, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, c.gitDir); err != nil {
		t.Fatal(err)
	}
	s.pass(context.Background(), false)
	refusal := fmt.Sprintf("launcher: the git lock sweep: %q", fmt.Sprintf("the clone of %s: refusing the git worktrees of %s: %s is a symlink, which git never creates",
		c.dir, c.gitDir, c.gitDir))
	requireLine(t, log, refusal)
	if swept(stale) {
		t.Fatalf("the sweep removed %s through a symlinked git directory:\n%s", stale, log.String())
	}

	t.Run("the refusal is written once", func(t *testing.T) {
		s.pass(context.Background(), false)
		if count := strings.Count(log.String(), refusal); count != 1 {
			t.Fatalf("two passes wrote the refusal %d times:\n%s", count, log.String())
		}
	})
}

// The same for the worktrees directory, which is read as the git directory is: the entries under
// it are where the pass writes, and a link there would put its removals outside the clone just as
// surely.
func TestTheSweepRefusesASymlinkedWorktreesDirectory(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	stale := c.lock("index.lock", "stale", time.Hour)
	working := c.worktreeLock("HEAD.lock", "stale", time.Hour)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	worktrees := filepath.Join(c.gitDir, "worktrees")
	elsewhere := worktrees + "-real"
	if err := os.Rename(worktrees, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, worktrees); err != nil {
		t.Fatal(err)
	}
	s.pass(context.Background(), false)
	refusal := fmt.Sprintf("launcher: the git lock sweep: %q", fmt.Sprintf("the clone of %s: refusing the git worktrees of %s: %s is a symlink, which git never creates",
		c.dir, c.gitDir, worktrees))
	requireLine(t, log, refusal)
	for _, path := range []string{stale, working} {
		if swept(path) {
			t.Fatalf("the sweep removed %s through a symlinked worktrees directory:\n%s", path, log.String())
		}
	}

	t.Run("the refusal is written once", func(t *testing.T) {
		s.pass(context.Background(), false)
		if count := strings.Count(log.String(), refusal); count != 1 {
			t.Fatalf("two passes wrote the refusal %d times:\n%s", count, log.String())
		}
	})
}

// A clone directory a role replaced with a symlink after the sweep derived it is refused by the
// layout guard every pass runs before it walks (workspace.GitLocksOf, refuseSymlinkedLayout),
// and the pass removes nothing.
//
// What the derivation settles is the text of a path, which no role can write; the directories
// that text names are on the issue's volume, mounted read-write in the roles container, where
// every role writes as the pod's uid. A role can therefore rename the clone away and leave a
// link to a directory of its own where it stood, and nothing in the path the launcher derived
// says so. Without the guard the walk follows that link: the worktree entries it finds under it
// are no entry of this workspace, so the entries are skipped, but the git directory itself is
// walked all the same and every unheld lock over the guard's age under it is removed, with the
// layout's path in the line rather than the directory the removal happened in.
//
// The link is planted after the sweep has its workspace, which is the order a pod has: the
// launcher derives before it serves a role, and a role of the issue plants while the pod runs.
func TestTheSweepRefusesACloneReplacedWithASymlinkAfterTheDerivation(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	stale := c.lock("refs/heads/main.lock", "stale", time.Hour)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	elsewhere := c.clone + "-real"
	if err := os.Rename(c.clone, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, c.clone); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(elsewhere, ".git", "refs", "heads", "main.lock")
	if swept(planted) {
		t.Fatalf("the row's lock is not at %s, where the renamed clone holds it", planted)
	}
	s.pass(context.Background(), false)
	refusal := fmt.Sprintf("launcher: the git lock sweep: %q", fmt.Sprintf("the clone of %s: refusing workspace operation in %s: %s is a symlink, and no directory of the workspace layout below the state directory is one",
		c.dir, c.dir, c.clone))
	requireLine(t, log, refusal)
	for _, path := range []string{planted, stale} {
		if swept(path) {
			t.Fatalf("the sweep removed %s through a clone replaced with a symlink:\n%s", path, log.String())
		}
	}
	if strings.Contains(log.String(), "removed the git lock") {
		t.Fatalf("the refused pass removed a lock of the directory the link names:\n%s", log.String())
	}
	if count := strings.Count(log.String(), refusal); count != 1 {
		t.Fatalf("the pass wrote its refusal %d times:\n%s", count, log.String())
	}

	t.Run("the refusal is written once", func(t *testing.T) {
		s.pass(context.Background(), false)
		if count := strings.Count(log.String(), refusal); count != 1 {
			t.Fatalf("two passes wrote the refusal %d times:\n%s", count, log.String())
		}
	})
}

// A clone directory that is already a symlink when the launcher starts is refused by the
// derivation itself (workspace.WorkspaceOf, which runs the layout guard before it reads
// .git/worktrees), and the sweep is left with no workspace at all.
//
// Every pass guards again (workspace.GitLocksOf), so a sweep that took such a clone would still
// remove nothing; what the derivation's own guard settles is the step before that. Without it the
// derivation reads the worktree entries through the link — the clone's .git is no link itself, so
// nothing else refuses — finds this workspace's entry there and answers the clone, and the log
// then says the sweep works a clone it would refuse on every pass, rather than the one line that
// says why it has none.
func TestTheDerivationRefusesACloneThatIsASymlinkBeforeTheSweepStarts(t *testing.T) {
	// Not parallel: it changes the whole process's working directory.
	c := newLockClone(t)
	stale := c.lock("refs/heads/main.lock", "stale", time.Hour)
	elsewhere := c.clone + "-real"
	if err := os.Rename(c.clone, elsewhere); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, c.clone); err != nil {
		t.Fatal(err)
	}
	planted := filepath.Join(elsewhere, ".git", "refs", "heads", "main.lock")
	t.Chdir(c.dir)
	log := &lockedBuffer{}
	s := newGitLockSweep((&roleLog{stdout: log, stderr: log}).linef, procgroup.NoReaper, RoleCover{}, "")
	refusal := fmt.Sprintf("launcher: the git lock sweep's working directory %q is no jj workspace it can sweep (%q); it takes its workspace from the first role start",
		c.dir, fmt.Sprintf("refusing workspace operation in %s: %s is a symlink, and no directory of the workspace layout below the state directory is one", c.dir, c.clone))
	requireLine(t, log, refusal)
	if s.ws.Dir != "" || s.fromWorkDir {
		t.Fatalf("a launcher whose clone is a symlink gave its sweep the workspace %q (from its working directory: %v); log:\n%s", s.ws.Dir, s.fromWorkDir, log.String())
	}
	if strings.Contains(log.String(), "the git lock sweep works the workspace") {
		t.Fatalf("the sweep says it works a workspace whose clone is a symlink:\n%s", log.String())
	}
	s.pass(context.Background(), false)
	for _, path := range []string{planted, stale} {
		if swept(path) {
			t.Fatalf("a sweep with no workspace removed %s:\n%s", path, log.String())
		}
	}
}

// A removal that fails is one lock's problem and no one else's: the pass keeps that lock, with
// the failure as the condition that kept it, goes on to the next lock and ends as any other pass
// does. This runs in PID 1 of the roles container, where a failure that ended the process would
// cost the issue every role it serves.
func TestTheSweepGoesOnAfterALockItCannotRemove(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	refused := c.lock("index.lock", "one", time.Hour)
	next := c.lock("refs/heads/legion.lock", "two", time.Hour)
	log := &lockedBuffer{}
	s := c.sweep(log, procRoot(t, os.Getpid()))
	s.remove = func(path string) error {
		if path == refused {
			return &fs.PathError{Op: "remove", Path: path, Err: syscall.EROFS}
		}
		return os.Remove(path)
	}
	s.pass(context.Background(), false)
	requireKept(t, log, refused, fmt.Sprintf("it could not be removed: %q", fmt.Sprintf("remove %s: read-only file system", refused)))
	if swept(refused) {
		t.Fatalf("the sweep reported a removal that failed and the lock is gone:\n%s", log.String())
	}
	if strings.Contains(log.String(), "removed the git lock "+strconv.Quote(refused)+",") {
		t.Fatalf("the sweep wrote a removal line for a lock it could not remove:\n%s", log.String())
	}
	requireRemoved(t, log, next)

	t.Run("the next pass decides it again", func(t *testing.T) {
		s.remove = os.Remove
		s.pass(context.Background(), false)
		requireRemoved(t, log, refused)
	})
}

// The note a role reads when a git lock fails its command (workspace.StaleGitLockNote) tells the
// role what this sweep does, in words: the age a lock must pass before a pass removes it, how
// often a pass looks again, and the wait those two add up to. The note cannot read the two
// numbers — it lives in internal/workspace, which this package imports, so reading them from here
// would be an import cycle — so this row is what holds the text and the numbers together: a
// change of either number without a rewording of the note fails here, which is the only place it
// can fail.
func TestStaleGitLockNoteCarriesTheLaunchersSweepNumbers(t *testing.T) {
	t.Parallel()
	c := newLockClone(t)
	lock := c.lock("index.lock", "a killed writer's", 31*time.Minute)
	note := workspace.StaleGitLockNote(
		fmt.Sprintf("error: cannot lock ref 'refs/heads/main': Unable to create '%s': File exists.", lock), time.Now())
	if note == "" {
		t.Fatalf("the note for the planted lock %s is empty, want the note a role reads", lock)
	}
	if gitLockGuard%time.Minute != 0 || gitLockInterval != time.Minute {
		t.Fatalf("gitLockGuard is %s and gitLockInterval is %s: the note words them as whole minutes and as a minute (workspace.staleGitLockNoteText), so reword the note and this row",
			gitLockGuard, gitLockInterval)
	}
	guard := int(gitLockGuard / time.Minute)
	for _, want := range []string{
		fmt.Sprintf("more than %d minutes old", guard),
		"it looks again every minute",
		fmt.Sprintf("Run the command again in about %d minutes.", guard+int(gitLockInterval/time.Minute)),
	} {
		if !strings.Contains(note, want) {
			t.Errorf("the note is %q, want %q in it", note, want)
		}
	}
}
