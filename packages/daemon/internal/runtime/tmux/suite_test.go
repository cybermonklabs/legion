package tmux

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/testexec"

	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// standinLauncher starts a program that writes its pid and sleeps in the place of the agent of a backend.
func standinLauncher(t *testing.T, backend runtime.Backend) Launcher {
	t.Helper()
	program := filepath.Join(t.TempDir(), "agent")
	script := "#!/bin/sh\nprintf '%s\\n' \"$$\" > \"$LEGION_WORKSPACE/.standin-" + string(backend) + "-${LEGION_ROLE}-${LEGION_GENERATION}.pid\"\nexec sleep 300\n"
	if err := testexec.WriteFile(program, []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	if backend == runtime.BackendOmp {
		return NewOmpLauncher(nil, program, program)
	}
	return NewClaudeLauncher(ClaudeLaunch{Binary: "/bin/true", PluginDir: t.TempDir(), Bun: "/bin/true", Adapter: []string{program}, SkillInstaller: "/bin/true"})
}

func standinPIDFile(workspace string, backend runtime.Backend, spec runtime.SpawnSpec) string {
	return filepath.Join(workspace, fmt.Sprintf(".standin-%s-%s-%d.pid", backend, spec.Role, spec.Generation))
}

func readStandinPID(panePID int, path string) (int, bool) {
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

func TestReadinessRejectsASleepOutsideThePane(t *testing.T) {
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
	path := filepath.Join(t.TempDir(), "agent.pid")
	if err := os.WriteFile(path, []byte(strconv.Itoa(unrelatedPID)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if pid, ready := readStandinPID(panePID, path); ready {
		t.Errorf("readiness accepted unrelated sleep %d for pane process %d", pid, panePID)
	}
	if pid, ready := readStandinPID(os.Getpid(), path); !ready || pid != unrelatedPID {
		t.Fatalf("readiness = (%d, %t), want actual child %d", pid, ready, unrelatedPID)
	}
}
