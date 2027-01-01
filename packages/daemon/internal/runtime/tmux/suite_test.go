package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/testexec"

	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func standinClaudeLauncher(t *testing.T) Launcher {
	t.Helper()
	binary := filepath.Join(t.TempDir(), "claude")
	const script = `#!/bin/sh
printf '%s\n' "$$" > "$LEGION_WORKSPACE/.claude-standin-${LEGION_ROLE}-${LEGION_GENERATION}.pid"
exec sleep 300
`
	if err := testexec.WriteFile(binary, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	return NewClaudeLauncher(ClaudeLaunch{Binary: binary, PluginDir: t.TempDir(), Bun: "/bin/true"})
}

func standinClaudePIDFile(workspace string, spec runtime.SpawnSpec) string {
	return filepath.Join(workspace, fmt.Sprintf(".claude-standin-%s-%d.pid", spec.Role, spec.Generation))
}

func standinClaudePID(t *testing.T, panePID int, workspace string, spec runtime.SpawnSpec) int {
	t.Helper()
	path := standinClaudePIDFile(workspace, spec)
	return testwait.Until(t, "Claude Code stand-in for "+string(spec.Claim)+" to start", func() (int, bool) {
		return readStandinClaudePID(panePID, path)
	})
}

func readStandinClaudePID(panePID int, path string) (int, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 1 || pid == panePID || panePID <= 1 {
		return 0, false
	}
	argv := procCmdline(pid)
	return pid, len(argv) > 0 && filepath.Base(argv[0]) == "sleep" && isDescendantOf(pid, panePID)
}

func isDescendantOf(pid, root int) bool {
	for pid > 1 {
		raw, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
		if err != nil {
			return false
		}
		stat := string(raw)
		end := strings.LastIndexByte(stat, ')')
		if end < 0 {
			return false
		}
		fields := strings.Fields(stat[end+1:])
		if len(fields) < 2 {
			return false
		}
		parent, err := strconv.Atoi(fields[1])
		if err != nil || parent == pid {
			return false
		}
		if parent == root {
			return true
		}
		pid = parent
	}
	return false
}

func TestClaudeReadinessRejectsSleepOutsideThePane(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	startSleep := func() int {
		t.Helper()
		cmd := exec.CommandContext(ctx, "sleep", "300")
		if err := cmd.Start(); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		})
		// Start returns when the exec has closed the descriptors marked close-on-exec. The kernel sets where
		// the new program's arguments start and end after that, and /proc/<pid>/cmdline reads empty until then.
		testwait.Eventually(t, "sleep "+strconv.Itoa(cmd.Process.Pid)+" to show its arguments", func() bool {
			argv := procCmdline(cmd.Process.Pid)
			return len(argv) > 0 && filepath.Base(argv[0]) == "sleep"
		})
		return cmd.Process.Pid
	}
	panePID, unrelatedPID := startSleep(), startSleep()
	path := filepath.Join(t.TempDir(), "claude.pid")
	if err := os.WriteFile(path, []byte(strconv.Itoa(unrelatedPID)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pid, ready := readStandinClaudePID(panePID, path); ready {
		t.Errorf("readiness accepted unrelated sleep %d for pane process %d", pid, panePID)
	}
	if pid, ready := readStandinClaudePID(os.Getpid(), path); !ready || pid != unrelatedPID {
		t.Fatalf("readiness = (%d, %t), want actual child %d", pid, ready, unrelatedPID)
	}
}
