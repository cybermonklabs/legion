package cmdtest

import (
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/testwait"
)

// buildChildEnv makes this test binary run TestBuildChild under Main when set to "main".
const buildChildEnv = "CMDTEST_BUILD_CHILD"

// TestMain runs a build row's child under Main and other tests without it.
func TestMain(m *testing.M) {
	if os.Getenv(buildChildEnv) == "main" {
		os.Exit(Main(m))
	}
	os.Exit(testwait.Run(m))
}

// waitGiveUpChildEnv tells a copy of this test binary that it runs a row's child (runFailingChild):
// the copy runs only the row -test.run names, so the variable selects that row's child part alone.
const waitGiveUpChildEnv = "CMDTEST_WAIT_GIVE_UP_CHILD"

// waitGiveUpGuard is the -timeout of a row's child (testwait.RunChild): a hang guard only, which a
// child whose wait never gives up, or never notes its process's exit, runs into, and never what
// decides the row. A child's whole run, its start and its process's start included, measured 0.018
// to 0.03 s (the three rows in an issue pod of 2 CPUs); two minutes is over four thousand times
// that, and a setup a loaded machine holds up to the child's give-up still reaches its step.
const waitGiveUpGuard = 2 * time.Minute

// runFailingChild runs test, the row's own top-level test, as a child of t with env set, requires the
// child to fail, and returns what it wrote.
func runFailingChild(t *testing.T, test string, env ...string) string {
	t.Helper()
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], waitGiveUpGuard, "^"+test+"$", env...)
	text := stdout + stderr
	if err == nil {
		t.Fatalf("the child was meant to fail its row; it passed:\n%s", text)
	}
	return text
}

// requireWaitGivesUp runs test's child (runFailingChild) and requires it to fail by name: its wait
// gives up at the shared wait's give-up, which the child takes as a step of its own once its process
// has started (testwait.SetUpDone), writing "testwait: <test>: gave up waiting for <what>", and its
// test fails, with no panic.
func requireWaitGivesUp(t *testing.T, test, what string) {
	t.Helper()
	text := runFailingChild(t, test, waitGiveUpChildEnv+"=1")
	if strings.Contains(text, "panic:") {
		t.Fatalf("the child panicked rather than failing its row by name:\n%s", text)
	}
	for _, want := range []string{"testwait: " + test + ": gave up waiting for " + what + " ", "--- FAIL: " + test + " ("} {
		if !strings.Contains(text, want) {
			t.Errorf("the child's output does not say %q:\n%s", want, text)
		}
	}
}

// WaitExit waits for the process to exit through the shared wait, with no bound of its own: a
// process that never exits fails the test at the shared wait's give-up, naming the process and
// what it waited after.
func TestWaitExitGivesUpAtTheSharedWaitNamingTheProcess(t *testing.T) {
	t.Parallel()
	if os.Getenv(waitGiveUpChildEnv) == "1" {
		process := Start(t, "the sleeping child", exec.Command("sleep", "3600"))
		testwait.SetUpDone(t)
		process.WaitExit(t, "its start")
		return
	}
	requireWaitGivesUp(t, "TestWaitExitGivesUpAtTheSharedWaitNamingTheProcess", "the sleeping child to exit after its start")
}

func TestProcessOutputSnapshotSignalsWritesAndExit(t *testing.T) {
	t.Parallel()
	cmd := exec.Command("sh", "-c", `read line; printf '%s' "$line"; read line || :`)
	input, err := cmd.StdinPipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = input.Close() })
	p := Start(t, "the child waiting for input", cmd)
	output, changed := p.Output.Snapshot()
	if output != "" {
		t.Fatalf("child had output before its input: %q", output)
	}
	if _, err := input.Write([]byte("ready\n")); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the child to write its partial line", changed)
	output, changed = p.Output.Snapshot()
	if output != "ready" {
		t.Fatalf("child output = %q, want ready", output)
	}
	if err := input.Close(); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the silent exit to wake the output observer", changed)
	select {
	case <-p.Exited:
	default:
		t.Fatal("the output observer woke without a write or an exit")
	}
}

// WaitForOutput waits for each line through the shared wait, with no bound of its own: a process
// that never logs the line, and never exits, fails the test at the shared wait's give-up, naming
// the process and the line.
func TestWaitForOutputGivesUpAtTheSharedWaitNamingTheLine(t *testing.T) {
	t.Parallel()
	if os.Getenv(waitGiveUpChildEnv) == "1" {
		process := Start(t, "the sleeping child", exec.Command("sleep", "3600"))
		testwait.SetUpDone(t)
		process.WaitForOutput(t, "ready")
		return
	}
	requireWaitGivesUp(t, "TestWaitForOutputGivesUpAtTheSharedWaitNamingTheLine", `the sleeping child to log "ready"`)
}

// WaitForOutput's failure for a process that exits before it logs the line names the caller's
// line, as a failure of a helper marked t.Helper does, so a test that waits on one process twice
// can tell which wait failed. The read inside testwait.Until only notes the exit; a t.Fatalf inside
// it would name cmdtest.go. The row runs itself again as a child of its own (runFailingChild), the
// run whose failure it reads: there, with waitGiveUpChildEnv set, it waits for a line from a
// process that exits at once and never logs it.
func TestWaitForOutputFailsAtItsCallersLineWhenTheProcessExitsFirst(t *testing.T) {
	t.Parallel()
	if os.Getenv(waitGiveUpChildEnv) == "1" {
		exiting := Start(t, "the exiting child", exec.Command("true"))
		exiting.WaitForOutput(t, "a line it never logs")
		return
	}
	text := runFailingChild(t, "TestWaitForOutputFailsAtItsCallersLineWhenTheProcessExitsFirst", waitGiveUpChildEnv+"=1")
	want := regexp.MustCompile(`(?m)^\s+cmdtest_test\.go:\d+: the exiting child exited before it logged "a line it never logs":`)
	if !want.MatchString(text) {
		t.Fatalf("the child's failure names no line of cmdtest_test.go, its caller's file; its output:\n%s", text)
	}
}
