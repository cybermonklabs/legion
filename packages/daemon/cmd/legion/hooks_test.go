package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/app/legiontest"
)

//nolint:paralleltest // legiontest.LegionState changes the process environment.
func TestConfigCheckReadsAHooksPromptFile(t *testing.T) {
	legiontest.LegionState(t)
	dir := t.TempDir()
	present, missing := filepath.Join(dir, "stuck.md"), filepath.Join(dir, "missing.md")
	if err := os.WriteFile(present, []byte("Say what is in your way.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	config, _ := workflowConfig(t, 13370, legiontest.HookNaming(present))
	var out, errb bytes.Buffer
	code := runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	if want := demoCheckConfigOK + tmuxCapabilityGaps + tmuxPauseUnavailable; code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("a prompt file that is there: exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}

	config, _ = workflowConfig(t, 13370, legiontest.HookNaming("missing.md"))
	beside := filepath.Join(filepath.Dir(config), "missing.md")
	out.Reset()
	errb.Reset()
	code = runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	want := "legion config check: hook stuck prompt_file " + beside + " could not be read: open " + beside + ": no such file or directory\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("a missing prompt file named in a path's shape: exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}

	config, _ = workflowConfig(t, 13370, legiontest.HookNaming(missing))
	out.Reset()
	errb.Reset()
	code = runDaemon(t, context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	want = "legion config check: hook stuck prompt_file names a file that could not be read: it does not exist\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("a missing prompt file named in no path's shape: exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}
