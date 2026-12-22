package testbin

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// The bundle LEGION_TEST_DISPATCH_JS names is the real `dispatch` command: the Bun on PATH (the
// declared bun tool under Bazel) runs it, and it prints the command's usage. It runs with a home of
// the test's own and no other variable, so no configuration or credential of the machine's reaches
// it.
func TestDispatchJSIsTheDispatchCommand(t *testing.T) {
	bundle := DispatchJS(t)
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("no bun on PATH to run %s with: %v", bundle, err)
	}
	help := exec.Command(bun, bundle, "--help")
	help.Dir = t.TempDir()
	help.Env = []string{"HOME=" + help.Dir, "PATH=" + filepath.Dir(bun) + ":/usr/bin:/bin"}
	out, err := help.CombinedOutput()
	if err != nil {
		t.Fatalf("bun %s --help: %v\n%s", bundle, err, out)
	}
	if !strings.Contains(string(out), "Usage: dispatch") {
		t.Fatalf("bun %s --help printed no `Usage: dispatch`, so the bundle is not the dispatch command:\n%s", bundle, out)
	}
}
