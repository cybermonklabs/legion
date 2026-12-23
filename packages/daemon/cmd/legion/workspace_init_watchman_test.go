package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
)

// If this test fails because it is brittle, delete it.
// An issue pod's provision turns watchman on as jj's file monitor for the issue's clone, and as the
// last jj command it runs: every snapshot of its own (the checkout's among them) runs before the
// setting exists, since workspace-init has no watchman to ask. A role's jj then reads the setting
// from the repository's configuration in its config home; where the socket it is told answers
// nothing, which is a pod whose watchman is down or missing, jj walks the tree as it does without
// watchman, finds an edit and exits 0.
func TestWorkspaceInitTurnsOnWatchmanAsTheLastThingItDoes(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stderr %q", code, stderr)
	}
	if !strings.Contains(stdout, "workspace-init: step jj-fsmonitor took ") {
		t.Errorf("the provision logged no jj-fsmonitor step:\n%s", stdout)
	}
	ws := v.workspace("LEGION-42")
	jj := func(sock string, args ...string) string {
		t.Helper()
		command := exec.Command(v.realJJ, args...)
		command.Dir = ws
		command.Env = fixtureenv.Isolated(t.TempDir())
		for name, value := range v.env {
			command.Env = append(command.Env, name+"="+value)
		}
		if sock != "" {
			command.Env = append(command.Env, "WATCHMAN_SOCK="+sock)
		}
		output, err := command.CombinedOutput()
		if err != nil {
			t.Fatalf("jj %q: %v: %s", args, err, output)
		}
		return strings.TrimSpace(string(output))
	}
	if got := jj("", "config", "get", "fsmonitor.backend"); got != "watchman" {
		t.Errorf("fsmonitor.backend = %q in the issue's workspace, want watchman", got)
	}
	calls := v.jjCalls(t)
	if len(calls) == 0 || !strings.Contains(calls[len(calls)-1], "config set --repo fsmonitor.backend watchman") {
		t.Errorf("the provision's last jj command is not the one that sets the file monitor; its jj commands:\n%s", strings.Join(calls, "\n"))
	}
	for _, call := range calls[:max(len(calls)-1, 0)] {
		if strings.Contains(call, "fsmonitor") {
			t.Errorf("the provision named the file monitor before its last jj command: %q", call)
		}
	}
	if err := os.WriteFile(filepath.Join(ws, "planted.txt"), []byte("an edit no watchman saw\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := jj(filepath.Join(t.TempDir(), "no-such-sock"), "diff", "--summary"); !strings.Contains(got, "A planted.txt") {
		t.Errorf("a role's jj told a socket nothing serves reads %q, want the new planted.txt", got)
	}
}

// A provision whose jj cannot set the file monitor still succeeds: it says so in one line, and jj
// in the workspace walks the tree, as it did before watchman.
func TestWorkspaceInitSucceedsWhenTheFileMonitorCannotBeSet(t *testing.T) {
	t.Parallel()
	v := newIssueVolume(t).withRemote(t, "main")
	v.provisionEnv()
	v.env["WINIT_FAIL_FSMONITOR"] = "Error: Failed to write the repository's configuration"

	code, stdout, stderr := v.run(v.args("LEGION-42"))
	if code != 0 {
		t.Fatalf("exit %d, stdout %q, stderr %q; want a provision that succeeds", code, stdout, stderr)
	}
	for _, want := range []string{
		"workspace-init: jj-fsmonitor did not make watchman jj's file monitor (",
		"Error: Failed to write the repository's configuration",
		"workspace-init: step jj-fsmonitor took ",
		"workspace-init: " + v.workspace("LEGION-42") + " on legion/LEGION-42 from main",
	} {
		if !strings.Contains(stdout, want) {
			t.Errorf("the provision's log holds no %q:\n%s", want, stdout)
		}
	}
	command := exec.Command(v.realJJ, "config", "get", "fsmonitor.backend")
	command.Dir = v.workspace("LEGION-42")
	command.Env = fixtureenv.Isolated(t.TempDir())
	for name, value := range v.env {
		command.Env = append(command.Env, name+"="+value)
	}
	if output, err := command.CombinedOutput(); err != nil || strings.TrimSpace(string(output)) != "none" {
		t.Errorf("fsmonitor.backend reads %q (%v) after a provision that could not set it, want jj's default none", output, err)
	}
}
