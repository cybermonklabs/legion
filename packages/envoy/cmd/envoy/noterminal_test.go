package main

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/cmdtest"
)

// TestNoTerminalOpensNoPagerEditorOrSpinner is row E10 of cases13-E (parent R9, parent line 176).
// Each fake example of help --json runs with stdin, stdout and stderr not terminals and PAGER,
// EDITOR and VISUAL set to a program that writes a marker file: no marker appears, and stderr holds
// no carriage return, so no line is redrawn as a spinner frame. The control pipes text through
// $PAGER, as a pager call would, and the marker appears.
func TestNoTerminalOpensNoPagerEditorOrSpinner(t *testing.T) {
	t.Parallel()
	bin := cmdtest.Build(t, "envoy", "testhooks")
	ran := 0
	for path, list := range catalogueExamples(t, cmdtest.Build(t, "envoy")) {
		for _, e := range list {
			if e.Class != "fake" {
				continue
			}
			words, err := exampleWords(e.Command)
			if err != nil || len(words) < 2 {
				t.Errorf("%s: %v", e.Command, err)
				continue
			}
			ran++
			t.Run(path+"/"+e.Command, func(t *testing.T) {
				t.Parallel()
				marker, env := markerEnv(t)
				run := runWithEnv(t, bin, words[1:], env)
				if data, err := os.ReadFile(marker); !errors.Is(err, fs.ErrNotExist) {
					t.Errorf("%s ran a pager or an editor (exit %d): %q %v", e.Command, run.exit, data, err)
				}
				if strings.Contains(run.stderr, "\r") {
					t.Errorf("%s redraws a line on stderr: %q", e.Command, run.stderr)
				}
			})
		}
	}
	if ran == 0 {
		t.Fatal("help --json lists no fake example: UNKNOWN")
	}
	marker, env := markerEnv(t)
	control := exec.Command("/bin/sh", "-c", `printf 'help text\n' | $PAGER`)
	control.Env = env
	if out, err := control.CombinedOutput(); err != nil {
		t.Fatalf("the control pager call: %v %s", err, out)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("the control piped text through $PAGER and no marker appeared: %v", err)
	}
}

func markerEnv(t *testing.T) (string, []string) {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "marker")
	program := filepath.Join(dir, "mark")
	if err := os.WriteFile(program, []byte("#!/bin/sh\necho \"$0 $*\" >> '"+marker+"'\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	return marker, []string{"PATH=/usr/bin:/bin", "PAGER=" + program, "EDITOR=" + program, "VISUAL=" + program, "TERM=xterm-256color"}
}

func runWithEnv(t *testing.T, bin string, args, extra []string) exampleRun {
	t.Helper()
	work, home := t.TempDir(), t.TempDir()
	prepared := newExampleCall(t, work, true)
	cmd := exec.Command(bin, args...)
	cmd.Dir = work
	cmd.Env = append(extra, "TMPDIR="+t.TempDir(), "HOME="+home, "XDG_CONFIG_HOME="+filepath.Join(home, ".config"),
		"ENVOY_TEST_ANCESTRY=omp", "ENVOY_TEST_SOCKET_TIMEOUT=2s")
	for name, value := range prepared.rig.Env {
		cmd.Env = append(cmd.Env, name+"="+value)
	}
	cmd.Stdin = strings.NewReader(prepared.stdin)
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	run := exampleRun{call: call{stdout: stdout.String(), stderr: stderr.String()}}
	var exit *exec.ExitError
	switch {
	case errors.As(err, &exit):
		run.exit = exit.ExitCode()
	case err != nil:
		t.Fatalf("run envoy: %v", err)
	}
	return run
}
