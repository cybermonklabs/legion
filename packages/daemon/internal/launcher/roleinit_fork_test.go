//go:build linux

package launcher

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/sjawhar/envoy/testexec"
)

func TestAProgramCopiedIntoARolesConfigHomeWhileTheProcessForksRuns(t *testing.T) {
	t.Parallel()
	start := time.Now()
	var prepareTime, copyTime, execTime time.Duration
	var copied, executed int
	var bodyEnd time.Time
	t.Cleanup(func() {
		t.Logf("fork-copy phases: prepare=%s copies=%d copy=%s runs=%d exec=%s cleanup=%s total=%s",
			prepareTime, copied, copyTime, executed, execTime, time.Since(bodyEnd), time.Since(start))
	})
	defer func() { bodyEnd = time.Now() }()
	dir := t.TempDir()
	shared := filepath.Join(dir, "shared")
	if err := os.MkdirAll(filepath.Join(shared, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := testexec.WriteFile(filepath.Join(shared, "bin", "tool"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	prepareTime = time.Since(start)
	testexec.RunsBeside(t, 400, func(index int) error {
		copyStart := time.Now()
		own, err := ownConfigHome(shared, filepath.Join(dir, fmt.Sprintf("own-%d", index)), nil)
		copyTime += time.Since(copyStart)
		if err != nil {
			return fmt.Errorf("make the role's config home: %w", err)
		}
		copied++
		execStart := time.Now()
		err = exec.Command(filepath.Join(own, "bin", "tool")).Run()
		execTime += time.Since(execStart)
		if err != nil {
			return fmt.Errorf("run the copied program: %w", err)
		}
		executed++
		return nil
	})
}
