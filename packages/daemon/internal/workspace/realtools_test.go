package workspace

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func realTool(t *testing.T, name string) string {
	t.Helper()
	path, err := exec.LookPath(name)
	if err != nil {
		t.Fatalf("this row drives a real %s: %v", name, err)
	}
	return path
}

const lockPoll = 200 * time.Microsecond

func whenLockAppears(lock string, done <-chan struct{}) <-chan time.Time {
	appeared := make(chan time.Time, 1)
	go func() {
		ticker := time.NewTicker(lockPoll)
		defer ticker.Stop()
		for {
			if _, err := os.Stat(lock); err == nil {
				appeared <- time.Now()
				return
			}
			select {
			case <-done:
				return
			case <-ticker.C:
			}
		}
	}()
	return appeared
}

func locksUnder(t *testing.T, dir string) []string {
	t.Helper()
	var locks []string
	err := filepath.WalkDir(dir, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			if os.IsNotExist(err) {
				return nil
			}
			return err
		}
		if entry.IsDir() || !strings.HasSuffix(entry.Name(), ".lock") {
			return nil
		}
		relative, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		locks = append(locks, relative)
		return nil
	})
	if err != nil {
		t.Fatalf("read the lock files left under %s: %v", dir, err)
	}
	return locks
}

const slowCleanFilter = ": >../clean-filter-started; sleep 300; cat"

//nolint:paralleltest // it sets exitedHook, a package variable every runner's command calls.
func TestARealGitStoppedAtItsBudgetLeavesNoLock(t *testing.T) {
	git := realTool(t, "git")
	root := t.TempDir()
	repository := filepath.Join(root, "repository")
	runSetup(t, root, fixturegit.InitWorkTree(repository, "main")...)
	filterStarted := filepath.Join(root, "clean-filter-started")
	runSetup(t, repository, "git", "config", "filter.slow.clean", slowCleanFilter)
	for name, content := range map[string]string{
		".gitattributes": "* filter=slow\n",
		"work.txt":       "the one file this git adds\n",
	} {
		if err := os.WriteFile(filepath.Join(repository, name), []byte(content), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	budget, timeout := time.Second, testwait.Remaining(t)
	fake, ctx := fakeBudget(t, budget)
	done := make(chan struct{})
	defer close(done)
	appeared := whenLockAppears(filepath.Join(repository, ".git", "index.lock"), done)
	run := NewRunner(procgroup.NoReaper, timeout, map[string]string{"git": git}).(execRunner)
	run.graceNow = fake.Now

	var ended atomic.Pointer[os.ProcessState]
	hook := func(command Command, state *os.ProcessState) {
		if command.Dir == repository && slices.Equal(command.Argv, []string{"git", "add", "work.txt"}) {
			ended.Store(state)
		}
	}
	exitedHook.Store(&hook)
	t.Cleanup(func() { exitedHook.Store(nil) })
	started := time.Now()
	answered := inFlight(func() runAnswer {
		result, err := run.Run(ctx, Command{Dir: repository, Argv: []string{"git", "add", "work.txt"}, Timeout: timeout})
		return runAnswer{result, err}
	})
	awaitRunning(t, "the git's .git/index.lock", func() bool { return len(appeared) > 0 }, answered)
	t.Logf("the git had taken .git/index.lock %s after its start; the row then ended its %s budget", (<-appeared).Sub(started), budget)
	awaitRunning(t, "the start of the git's clean filter ("+filterStarted+")", fileExists(filterStarted), answered)
	t.Logf("the git's clean filter started %s after its start; the row ends its %s budget now", time.Since(started), budget)
	fake.Advance(budget)
	ran := testwait.Receive(t, "the git add once its budget ended", answered)
	result, err := ran.result, ran.err
	elapsed := time.Since(started)

	if err != nil {
		t.Fatalf("Run = %v after %s, want no error: a git its own budget stopped is a timeout, not a command that could not be run", err, elapsed)
	}
	if !result.TimedOut {
		t.Errorf("Run = exit %d, TimedOut false after %s; want timed out: the budget, not the filter, ended this git", result.ExitCode, elapsed)
	}
	if locks := locksUnder(t, filepath.Join(repository, ".git")); len(locks) > 0 {
		t.Errorf("the git left %v under .git after %s, want none: the budget ended only once the git's handler covered its lock, so its SIGTERM should have removed it, and every later git and jj of this repository fails on a lock left behind", locks, elapsed)
	}
	state := ended.Load()
	status, ok := waitStatus(state)
	if !ok || !status.Signaled() || status.Signal() != syscall.SIGTERM {
		t.Errorf("the git ended %v after %s, want it ended by its SIGTERM: the stop sends SIGKILL only to a group that outlived its %s grace, and a git the SIGKILL ended ran no handler for its lock", state, elapsed, procgroup.StopGrace)
	}
}

func waitStatus(state *os.ProcessState) (syscall.WaitStatus, bool) {
	if state == nil {
		return 0, false
	}
	status, ok := state.Sys().(syscall.WaitStatus)
	return status, ok
}

const jjWorkingCopyFiles = 5000

const jjSnapshotAttempts = 3

//nolint:paralleltest // its poll must see a lock jj holds for about 6 ms (jjSnapshotAttempts), and the commands of tests run beside it in this process would keep the poll off a core more often.
func TestARealJJStoppedAtItsBudgetIsRecorded(t *testing.T) {
	jj := realTool(t, "jj")
	root := t.TempDir()
	work := filepath.Join(root, "work")
	runSetup(t, root, fixturegit.JJInit(work, true)...)
	content := []byte(strings.Repeat("the working copy this jj snapshots\n", 2))

	var missed []time.Duration
	for attempt := range jjSnapshotAttempts {
		batch := filepath.Join(work, fmt.Sprintf("batch-%d", attempt))
		if err := os.MkdirAll(batch, 0o755); err != nil {
			t.Fatal(err)
		}
		for file := range jjWorkingCopyFiles {
			if err := os.WriteFile(filepath.Join(batch, fmt.Sprintf("file-%04d.txt", file)), content, 0o644); err != nil {
				t.Fatal(err)
			}
		}
		elapsed, seen := stoppedAtTheIndexLock(t, jj, work, (attempt+1)*jjWorkingCopyFiles)
		if seen {
			return
		}
		missed = append(missed, elapsed)
	}
	t.Fatalf("%d snapshots of this workspace, each over %d files more than the one before it, ended without this row seeing .git/index.lock (they took %v): every one was over before the poll at %s saw the lock, so nothing was stopped while jj held it",
		jjSnapshotAttempts, jjWorkingCopyFiles, missed, lockPoll)
}

func stoppedAtTheIndexLock(t *testing.T, jj, work string, files int) (time.Duration, bool) {

	budget := time.Minute
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan struct{})
	defer close(done)
	appeared := whenLockAppears(filepath.Join(work, ".git", "index.lock"), done)
	type outcome struct {
		out     string
		err     error
		elapsed time.Duration
	}
	returned := make(chan outcome, 1)

	started := time.Now()
	go func() {
		out, err := RunCommand(ctx, procgroup.NoReaper, budget, started, setupEnvironment(), work, nil, []string{jj, "status"})
		returned <- outcome{out: out, err: err, elapsed: time.Since(started)}
	}()
	var took time.Time
	select {
	case took = <-appeared:
	case ended := <-returned:
		return ended.elapsed, false
	}
	cancel()
	cancelled := time.Now()

	bound := procgroup.StopGrace + procgroup.WaitDelay + time.Second
	var ended outcome
	select {
	case ended = <-returned:
	case <-time.After(bound):
		t.Fatalf("`jj status` was still running %s after the cancel, past the %s grace, the %s wait delay and a second of margin: the stop never ended it", time.Since(cancelled), procgroup.StopGrace, procgroup.WaitDelay)
	}
	t.Logf("`jj status` over %d files took .git/index.lock %s in, the cancel landed there, and the run returned %s later, %s in all",
		files, took.Sub(started), ended.elapsed-took.Sub(started), ended.elapsed)
	t.Logf("RunCommand = %q, %v", ended.out, ended.err)
	indexLock := filepath.Join(".git", "index.lock")
	if _, err := os.Stat(filepath.Join(work, indexLock)); err == nil {
		t.Logf("this stop left %s: a later git or jj of this workspace fails on it until the sweep removes it", indexLock)
	} else {
		t.Logf("this stop left no %s: the jj it reached removed the lock it held", indexLock)
	}
	t.Logf("lock files left in the workspace: %v", locksUnder(t, work))
	return ended.elapsed, true
}
