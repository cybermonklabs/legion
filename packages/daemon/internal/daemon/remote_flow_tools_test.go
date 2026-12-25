package daemon

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

func TestFlowEntryJobGenerateStateEvents(t *testing.T) {
	t.Parallel()
	module, err := filepath.Abs("../..")
	if err != nil {
		t.Fatal(err)
	}
	out := os.Getenv("LEGION_GO_JOB_ARTIFACTS")
	if !filepath.IsAbs(out) {
		t.Fatal("LEGION_GO_JOB_ARTIFACTS must be an absolute directory in the cluster Job")
	}
	flowJobExec(t, module, "go", "test", "./internal/daemon", "-run", "^TestStateEventsGolden$", "-update")
	flowJobExec(t, module, "go", "test", "./internal/daemon", "-run", "^TestStateEventsGolden$", "-count=2")
	flowJobExec(t, filepath.Join(module, "../.."), "tar", "-cf", filepath.Join(out, "state-events.tar"), "packages/contracts/fixtures/daemon-api")
}

func flowJobExec(t *testing.T, dir, exe string, args ...string) {
	t.Helper()
	cmd := exec.CommandContext(t.Context(), exe, args...)
	cmd.Dir = dir
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("%s %v: %v\n%s", exe, args, err, out)
	}
	t.Logf("%s %v: exit 0\n%s", exe, args, out)
}
