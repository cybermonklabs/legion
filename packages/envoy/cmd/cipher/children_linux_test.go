package main

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"testing"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/envoy/internal/cipher/secretstore/gcp/gcptest"
	"github.com/sjawhar/envoy/internal/shellword"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/testexec"
)

const childSignalHelper = "AGENT_SECRETS_CHILD_SIGNAL_HELPER"

// TestChildSignalHelper is the process TestASignalKillsAnyRunningChildsGroup signals: it runs an
// `op` stand-in through runChild, a script whose child names itself in the pid file and holds its
// output, and never answers. It prints RETURNED should runChild return.
//
//nolint:paralleltest // in its child run it changes the process's signal handling (runChild, watchSignalsWhileChildRuns, signal.Notify)
func TestChildSignalHelper(t *testing.T) {
	pidFile := os.Getenv(childSignalHelper)
	if pidFile == "" {
		t.Skip("subprocess helper")
	}
	op := filepath.Join(filepath.Dir(pidFile), "op")
	script := "#!/bin/sh\n" +
		`/bin/sh -c 'echo $$ >"` + pidFile + `"; exec sleep 3600' &` + "\n" +
		"wait\n"
	if err := testexec.WriteFile(op, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	err := runChild(exec.CommandContext(context.Background(), op))
	fmt.Println("RETURNED", err)
}

// TestASignalKillsAnyRunningChildsGroup: an interrupt that ends agent-secrets while a store's
// child runs - here an `op` stand-in, not gcloud - ends it by SIGINT and kills the child's whole
// group, the grandchild that held its output among them.
func TestASignalKillsAnyRunningChildsGroup(t *testing.T) {
	t.Parallel()
	child := gcptest.GcloudChild{PidFile: filepath.Join(t.TempDir(), "child.pid")}
	t.Cleanup(func() { child.CleanUp(t) })
	cmd := exec.Command("env", "--default-signal=INT", os.Args[0], "-test.run=^TestChildSignalHelper$", "-test.count=1")
	cmd.Env = append(os.Environ(), childSignalHelper+"="+child.PidFile)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(waited) }()
	t.Cleanup(func() { _ = cmd.Process.Kill(); <-waited })
	testwait.Until(t, "the stand-in's child to name its pid and run (the pid it named, 0 for none)", func() (int, bool) {
		select {
		case <-waited:
			t.Fatalf("agent-secrets ended before the stand-in's child was seen running; the helper said %q", out.String())
		default:
		}
		pid := child.Pid()
		if pid == 0 {
			return 0, false
		}
		running, err := child.Runs(pid)
		return pid, err == nil && running
	})
	if err := cmd.Process.Signal(os.Interrupt); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "agent-secrets' end by the interrupt while the stand-in ran", waited)
	h := &signInHelper{cmd: cmd, out: &out, waited: waited}
	h.requireEndedByInterrupt(t)
	child.RequireGone(t)
}

// TestAChildLivesWhileOtherThreadsEndDuringItsRun: a child runChild runs lives on while other
// threads of this process end, even one the scheduler would otherwise put on the thread that
// started it. The kernel sends the parent-death signal of the process runChild starts, the child's
// supervisor, which then kills the child's whole group (procgroup), when the thread that started
// it ends, not when this process does, and the Go runtime ends a thread when a goroutine locked to
// it returns locked. runChild holds the thread from the start until the wait, so no other
// goroutine runs there meanwhile. The row parks runChild right after the start (onChildStep),
// with one processor so the scheduler hands the starting thread to whatever runs next, then ends
// threads (goroutines that lock their thread and return) until each is gone, and only then lets
// the run go on: without that hold the first such goroutine runs on the starting thread, its end
// sends the signal, and the child is killed before it can answer. A start on the process's main
// thread, which the runtime parks instead of ending, could not show this, so the row starts the
// run again until it starts elsewhere.
func TestAChildLivesWhileOtherThreadsEndDuringItsRun(t *testing.T) {
	// Not parallel: it sets the process's processor count (runtime.GOMAXPROCS); it sets a package variable the package's other tests read (onChildStep).
	defer runtime.GOMAXPROCS(runtime.GOMAXPROCS(1))
	restore := onChildStep
	t.Cleanup(func() { onChildStep = restore })
	for attempt := 1; ; attempt++ {
		if childLivedWhileThreadsEnded(t) {
			return
		}
		if attempt == 5 {
			t.Fatal("each of 5 runs started the child from the process's main thread, so none could show the hold")
		}
	}
}

// childLivedWhileThreadsEnded runs one run of TestAChildLivesWhileOtherThreadsEndDuringItsRun. It
// answers false, having let the run end, where the run started on the main thread.
func childLivedWhileThreadsEnded(t *testing.T) bool {
	t.Helper()
	dir := t.TempDir()
	goAhead, answered := filepath.Join(dir, "go"), filepath.Join(dir, "answered")
	// A stub with no child: where it is killed before it answers, nothing of it is left. It waits
	// for the go-ahead, and gives up when this test's process is gone.
	stub := filepath.Join(dir, "op")
	script := "#!/bin/sh\nwhile [ ! -e " + shellword.Word(goAhead) + " ]; do kill -0 " + strconv.Itoa(os.Getpid()) + " 2>/dev/null || exit 1; sleep 0.01; done\n" +
		"echo yes >" + shellword.Word(answered) + "\nexit 0\n"
	if err := testexec.WriteFile(stub, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	startedOn, release := make(chan int, 1), make(chan struct{})
	onChildStep = func(step string) {
		if step == childStarted {
			startedOn <- unix.Gettid()
			<-release
		}
	}
	released := false
	letGo := func() error {
		released = true
		close(release)
		return os.WriteFile(goAhead, nil, 0o600)
	}
	// A run that fails before its go-ahead would leave runChild parked at the start, holding
	// runningChildren's lock, and every later runChild or killRunningChildren of the binary waiting
	// on it until go test's alarm.
	t.Cleanup(func() {
		if released {
			return
		}
		if err := letGo(); err != nil {
			t.Errorf("write the go-ahead of a run that failed: %v", err)
		}
	})
	done := make(chan error, 1)
	go func() { done <- runChild(exec.CommandContext(context.Background(), stub)) }()
	letItEnd := func() error {
		if err := letGo(); err != nil {
			t.Fatal(err)
		}
		return testwait.Receive(t, "the run to end after its go-ahead", done)
	}
	starter := testwait.Receive(t, "the run to start its child", startedOn)
	if starter == os.Getpid() {
		_ = letItEnd()
		return false
	}
	ended := endThreads(t, 8)
	err := letItEnd()
	if _, statErr := os.Stat(answered); statErr != nil {
		t.Fatalf("the child was killed before it could answer (%v; the run answered %v): the thread that started it, %d, was among the threads that ended while the run waited (%t), and the parent-death signal went with it", statErr, err, starter, slices.Contains(ended, starter))
	}
	return true
}

// endThreads ends n threads of this process, one after another: each is a goroutine that locks its
// thread and returns locked, which the runtime ends the thread for. It answers their thread ids,
// once /proc no longer lists any of them. One that lands on the process's main thread unlocks it
// before it returns: the runtime would park that thread rather than end it, and lose it for the
// rest of the test binary's run.
func endThreads(t *testing.T, n int) []int {
	t.Helper()
	ids := make([]int, 0, n)
	for range n {
		id := make(chan int)
		go func() {
			runtime.LockOSThread()
			tid := unix.Gettid()
			if tid == os.Getpid() {
				runtime.UnlockOSThread()
				tid = 0
			}
			id <- tid
		}()
		if tid := <-id; tid != 0 {
			ids = append(ids, tid)
		}
	}
	testwait.Until(t, "the ended threads to leave /proc (the first still listed)", func() (int, bool) {
		for _, tid := range ids {
			if _, err := os.Stat(fmt.Sprintf("/proc/self/task/%d", tid)); err == nil {
				return tid, false
			}
		}
		return 0, true
	})
	return ids
}
