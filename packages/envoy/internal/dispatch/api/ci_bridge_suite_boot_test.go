package api

import (
	"os/exec"
	"path/filepath"
	"testing"
)

func TestCIBridgeSuiteBoot(t *testing.T) {
	t.Parallel()
	root, err := filepath.Abs("../../../../..")
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.CommandContext(t.Context(), "bun", "install", "--frozen-lockfile", "--ignore-scripts")
	cmd.Dir = root
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("install the locked CLI and contract test dependencies: %v\n%s", err, out)
	}
}
