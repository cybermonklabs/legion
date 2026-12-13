package wrapped

import (
	"flag"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func userEnv(t *testing.T) {
	t.Helper()
	if got := os.Getenv("WRAPPER_USER_ENV"); got != "kept" {
		t.Fatalf("user env = %q, want kept", got)
	}
}

func TestTools(t *testing.T) {
	userEnv(t)
	goTool, err := exec.LookPath("go")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(goTool, os.Getenv("TEST_SRCDIR")+string(filepath.Separator)) {
		t.Fatalf("go = %q, want the declared runfile, not the host's Go", goTool)
	}
	if output, err := exec.Command(goTool, "version").CombinedOutput(); err != nil {
		t.Fatalf("declared Go did not run: %v: %s", err, output)
	}
	// The real post-test checker requires this line in the inner's retained output.
	println("declared tool and user env reached the inner")
}

func TestNoTools(t *testing.T) {
	userEnv(t)
	for _, variable := range []string{"LEGION_TOOL_PATH", "LEGION_WRAPPED_TEST", "LEGION_TOOL_FILES", "LEGION_TOOL_DIRS"} {
		if got := os.Getenv(variable); got != "" {
			t.Errorf("part inherited %s=%q although it names no tools", variable, got)
		}
	}
}

// TestFullDeadline runs in full_deadline_test, whose deadline is 480 s: deadline.sh exports it as
// TEST_TIMEOUT, from which rules_go sets the Go timeout that t.Deadline() reports and the tests'
// waits budget from, so the tests have the whole deadline.
func TestFullDeadline(t *testing.T) {
	userEnv(t)
	if got := os.Getenv("TEST_TIMEOUT"); got != "480" {
		t.Fatalf("TEST_TIMEOUT = %q, want 480, the deadline deadline.sh exports", got)
	}
	if got := flag.Lookup("test.timeout").Value.String(); got != "8m0s" {
		t.Fatalf("Go timeout = %q, want 8m0s, the whole 480 s deadline", got)
	}
}
