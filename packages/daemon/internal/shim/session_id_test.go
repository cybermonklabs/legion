//go:build linux

package shim_test

import (
	"fmt"
	"os"
	"regexp"
	"slices"
	"strings"
	"testing"
)

// uuidV4 is the form of a session id the shim chooses: a random (version 4) UUID, which Oh My Pi's
// --session-id takes.
var uuidV4 = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

// virtualWorkspace is a role's LEGION_WORKSPACE in a virtual-mode pod, under workspace.VirtualRoot.
const virtualWorkspace = "/vws/workspaces/acme/widgets/legion-208"

// The agent is told the session id the shim starts Oh My Pi with, as LEGION_SESSION_ID, which jj's
// vws working copy and pi-legion's hook send on each call to the pod's vwsd: the id of
// `--session-id <id>`, of `--resume <id>` and of `--resume=<id>`, and the id a session file's name
// holds, Oh My Pi's `<timestamp>_<id>.jsonl` or Claude Code's `<id>.jsonl`, where the launcher put
// the file in place of the id (internal/runtime/sandbox's agentArgv, internal/launcher's
// resumeArgv). A fresh launch in a virtual-mode pod, whose argv names no session, gets one the
// shim chooses: Oh My Pi is started with `--session-id <id>` and the agent is told that id. The
// controls are the same fresh launch outside a virtual-mode pod, whose argv the shim leaves as it
// is and whose agent is told no id, even where the shim's own environment carries a value, which
// names no session of this agent's.
func TestShimSetsSessionID(t *testing.T) {
	t.Parallel()
	const id = "0193f2a4-5b6c-7d8e-9fa0-b1c2d3e4f5a6"
	for _, tc := range []struct {
		name      string
		args, env []string
		// want is the id the agent is told: chosen, a UUID the shim chose and passed with
		// --session-id; "" none.
		want string
	}{
		{"a fresh session under an id the launch chose", []string{"--session-id", id}, nil, id},
		{"a resume by the id the launch chose", []string{"--resume", id}, nil, id},
		{"a resume whose id Oh My Pi resolves itself", []string{"--resume=" + id}, nil, id},
		{"a resume of the file the launcher found for the id",
			[]string{"--resume=/home/legion/.omp/agent/sessions/--legion--/2026-12-19T18-02-11-201Z_" + id + ".jsonl"}, nil, id},
		{"a resume of a Claude Code transcript", []string{"--resume=/var/run/legion/claude/projects/-legion/" + id + ".jsonl"}, nil, id},
		{"a session id that replaces one the shim's environment carries", []string{"--session-id", id}, []string{"LEGION_SESSION_ID=stale"}, id},
		{"a resume in a virtual-mode pod keeps its own id", []string{"--resume", id}, []string{"LEGION_WORKSPACE=" + virtualWorkspace}, id},
		{"a fresh session in a virtual-mode pod", nil, []string{"LEGION_WORKSPACE=" + virtualWorkspace}, "chosen"},
		{"control: a fresh session outside a virtual-mode pod", nil, nil, ""},
		{"control: a fresh session in a checkout pod, with a value the shim's environment carries",
			nil, []string{"LEGION_WORKSPACE=/legion/workspaces/acme/widgets/legion-208", "LEGION_SESSION_ID=stale"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			path := socketPath(t)
			daemon := listen(t, path)
			child := newOMP(t, tc.env...)
			cfg := config(t, path, child)
			cfg.Argv = append(append(cfg.Argv, "--mode", "rpc"), tc.args...)
			sh := run(t, cfg, newClock())
			pid := daemon.accept(t).open(t)
			started := commandLine(t, pid)

			got, set := child.environment(t)["LEGION_SESSION_ID"]
			switch tc.want {
			case "":
				if set || !slices.Equal(started, cfg.Argv) {
					t.Fatalf("the agent was started on %q and told LEGION_SESSION_ID=%q (set %v), want %q and no id; log:\n%s", started, got, set, cfg.Argv, sh.log)
				}
			case "chosen":
				if !uuidV4.MatchString(got) || !slices.Equal(started, append(slices.Clone(cfg.Argv), "--session-id", got)) {
					t.Fatalf("the agent was started on %q and told LEGION_SESSION_ID=%q, want a UUID the shim chose, passed after %q with --session-id; log:\n%s", started, got, cfg.Argv, sh.log)
				}
			default:
				if got != tc.want || !slices.Equal(started, cfg.Argv) {
					t.Fatalf("the agent was started on %q and told LEGION_SESSION_ID=%q (set %v), want %q and %q; log:\n%s", started, got, set, cfg.Argv, tc.want, sh.log)
				}
			}
			sh.stop(t)
		})
	}
}

// commandLine is the command line of the running process pid, read from its /proc entry.
func commandLine(t *testing.T, pid int) []string {
	t.Helper()
	raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/cmdline", pid))
	if err != nil {
		t.Fatalf("read the agent's command line: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(raw), "\x00"), "\x00")
}
