package cmdtest

import (
	"os"
	"os/exec"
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
	os.Exit(m.Run())
}

// waitGiveUpChildEnv tells a copy of this test binary that the row it runs is the child that reads
// how a Process's wait gives up (requireWaitGivesUp): the row's own test runs the child's part when
// it is set.
const waitGiveUpChildEnv = "CMDTEST_WAIT_GIVE_UP_CHILD"

// waitGiveUpGuard is the -timeout of a give-up child (testwait.RunChild): a hang guard only, which
// a child whose wait never gives up runs into, and never what decides the row. A child's whole run,
// its start and its sleep's start included, measured 0.02 to 0.03 s (the two rows in an issue pod
// of 2 CPUs); two minutes is over four thousand times that, and a setup a loaded machine holds up
// to the child's give-up still reaches its step.
const waitGiveUpGuard = 2 * time.Minute

// requireWaitGivesUp runs test, the row's own top-level test, as a child of t with
// waitGiveUpChildEnv set, and requires the child to fail by name: its wait gives up at the shared
// wait's give-up, which the child takes as a step of its own once its process has started
// (testwait.SetUpDone), writing "testwait: <test>: gave up waiting for <what>", and its test fails,
// with no panic.
func requireWaitGivesUp(t *testing.T, test, what string) {
	t.Helper()
	stdout, stderr, err := testwait.RunChild(t, os.Args[0], waitGiveUpGuard, "^"+test+"$", waitGiveUpChildEnv+"=1")
	text := stdout + stderr
	if err == nil {
		t.Fatalf("the child was meant to fail its row; it passed:\n%s", text)
	}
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
