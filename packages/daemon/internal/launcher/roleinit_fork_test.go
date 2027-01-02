//go:build linux

package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"
)

func TestAProgramCopiedIntoARolesConfigHomeWhileTheProcessForksRuns(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared")
	if err := os.MkdirAll(filepath.Join(shared, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(shared, "bin", "tool"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	testexec.RunsBeside(t, 400, func(index int) error {
		own, err := ownConfigHome(shared, filepath.Join(dir, fmt.Sprintf("own-%d", index)), nil)
		if err != nil {
			return fmt.Errorf("make the role's config home: %w", err)
		}
		if err := exec.Command(filepath.Join(own, "bin", "tool")).Run(); err != nil {
			return fmt.Errorf("run the copied program: %w", err)
		}
		return nil
	})
}
