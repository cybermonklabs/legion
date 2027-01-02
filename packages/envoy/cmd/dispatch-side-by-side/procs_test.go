package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A process that does not end when its standard input closes is sent SIGQUIT before it is killed, so
// a Go test binary writes the stack of every goroutine to its log, which names the wait it is stuck in.
func TestAProcessThatDoesNotEndIsAskedForItsStacksBeforeItIsKilled(t *testing.T) {
	t.Parallel()
	log := filepath.Join(t.TempDir(), "stuck.log")
	stuck, err := startProcess("a stuck binary", "/bin/sh", t.TempDir(), log, nil,
		"-c", `trap 'echo "goroutine 1 [select]:"; exit 2' QUIT; echo trapped; while :; do sleep 0.05; done`)
	if err != nil {
		t.Fatal(err)
	}
	for written, _ := os.ReadFile(log); !strings.Contains(string(written), "trapped"); written, _ = os.ReadFile(log) {
		select {
		case <-t.Context().Done():
			t.Fatal("the stuck binary never set its trap")
		case <-time.After(10 * time.Millisecond):
		}
	}
	err = stuck.stop(100 * time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "did not end within 100ms") {
		t.Errorf("stop: %v, want it to say the binary did not end within its bound", err)
	}
	written, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	if !strings.Contains(string(written), "goroutine 1 [select]:") {
		t.Errorf("the stuck binary's log holds %q, want the stacks it writes on SIGQUIT", written)
	}
}

// A side's binary that exits otherwise than with its test passed, once its standard input closes,
// fails the run: a crash past the last request must not pass as the end of a clean run.
func TestASideThatEndsWithAFailureFailsTheRun(t *testing.T) {
	t.Parallel()
	start := func(name, exit string) *process {
		t.Helper()
		served, err := startProcess(name, "/bin/sh", t.TempDir(), filepath.Join(t.TempDir(), name+".log"), nil, "-c", "read line; exit "+exit)
		if err != nil {
			t.Fatal(err)
		}
		return served
	}
	clean := &both{processes: []*process{start("the base", "0"), start("the head", "0")}}
	if err := clean.stopSides(); err != nil {
		t.Errorf("both sides passed: %v, want no error", err)
	}
	crashed := &both{processes: []*process{start("the base", "0"), start("the head", "1")}}
	err := crashed.stopSides()
	if err == nil || !strings.Contains(err.Error(), "the head ended exit status 1") {
		t.Errorf("the head exited 1: %v, want an error naming the head and its exit", err)
	}
	if err := crashed.stopSides(); err != nil {
		t.Errorf("the sides stopped again: %v, want nothing left to stop", err)
	}
}

// A change that moves the tests leaves the base's recorder in one folder and the head's in another.
func TestEachCheckoutsRecorderIsFoundWhereItLies(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		held []string
		want string
	}{
		"beside the server":       {[]string{"internal/dispatch/api"}, "internal/dispatch/api"},
		"in a package of its own": {[]string{"internal/dispatch/api/tests/routes"}, "internal/dispatch/api/tests/routes"},
		"in Dispatch's module":    {[]string{"../../dispatch/internal/api/tests/routes"}, "../../dispatch/internal/api/tests/routes"},
		"nowhere":                 {nil, ""},
		"twice":                   {[]string{"internal/dispatch/api", "internal/dispatch/api/tests/routes"}, ""},
	} {
		root := t.TempDir()
		for _, folder := range tc.held {
			writeFile(t, filepath.Join(envoyDir(root), folder), recorderFile, "package routes_test\n")
		}
		if got, err := recorderDir(root); got != tc.want || (err == nil) != (tc.want != "") {
			t.Errorf("a recorder held %s: %q, %v; want %q", name, got, err, tc.want)
		}
	}
}
