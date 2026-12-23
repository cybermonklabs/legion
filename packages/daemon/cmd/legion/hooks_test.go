package main

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"testing"
)

//nolint:paralleltest // it sets environment variables of the whole process (legionState).
func TestConfigCheckReadsAHooksPromptFile(t *testing.T) {
	legionState(t)
	dir := t.TempDir()
	present, missing := filepath.Join(dir, "stuck.md"), filepath.Join(dir, "missing.md")
	if err := os.WriteFile(present, []byte("Say what is in your way.\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	config, _ := workflowConfig(t, 13370, hookNaming(present))
	var out, errb bytes.Buffer
	code := run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	if want := demoCheckConfigOK + tmuxCapabilityGaps + tmuxPauseUnavailable; code != 0 || out.String() != want || errb.Len() != 0 {
		t.Fatalf("a prompt file that is there: exit code = %d, stdout %q, stderr %q; want 0 and %q", code, out.String(), errb.String(), want)
	}

	config, _ = workflowConfig(t, 13370, hookNaming("missing.md"))
	beside := filepath.Join(filepath.Dir(config), "missing.md")
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	want := "legion config check: hook stuck prompt_file " + beside + " could not be read: open " + beside + ": no such file or directory\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("a missing prompt file named in a path's shape: exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}

	config, _ = workflowConfig(t, 13370, hookNaming(missing))
	out.Reset()
	errb.Reset()
	code = run(context.Background(), []string{"legion", "config", "check", "--config", config}, &out, &errb)
	want = "legion config check: hook stuck prompt_file names a file that could not be read: it does not exist\n"
	if code != 1 || out.Len() != 0 || errb.String() != want {
		t.Fatalf("a missing prompt file named in no path's shape: exit code = %d, stdout %q, stderr %q; want 1, nothing, and %q", code, out.String(), errb.String(), want)
	}
}

func hookNaming(promptFile string) string {
	return "hooks:\n  - name: stuck\n    on: work_back\n    every: 5\n    roles: [implementer]\n    prompt_file: " + promptFile + "\n"
}
