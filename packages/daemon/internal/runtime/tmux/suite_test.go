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

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/runtimetest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestRuntimeSuite(t *testing.T) {
	t.Parallel()
	if _, err := exec.LookPath("tmux"); err != nil {
		t.Fatalf("the runtime suite needs a real tmux: %v", err)
	}
	runtimetest.Run(t, func(t *testing.T, backend runtime.Backend) runtimetest.Fixture {
		r := newRig(t, func(o *Options) {
			o.Clock = clock.Real()
			if backend == runtime.BackendClaude {
				o.Launchers[backend] = standinClaudeLauncher(t)
			}
		})
		return runtimetest.Fixture{
			Runtime:   r.rt,
			StopGrace: r.rt.stopGrace,
			Spec: func(role claim.Role, generation uint64) runtime.SpawnSpec {
				spec := r.spec("LEGION-6", "LEGION-6", role)
				spec.Generation = generation
				r.daemon.mu.Lock()
				boot := r.daemon.claims[spec.BootToken]
				boot.generation = generation
				r.daemon.claims[spec.BootToken] = boot
				r.daemon.mu.Unlock()
				return spec
			},
			AwaitStarted: func(spec runtime.SpawnSpec, loc runtime.Locator) runtime.Backend {
				pane := panePid(t, loc)
				pidFile := standinClaudePIDFile(r.workspace(spec.Issue), spec)
				return testwait.Until(t, "an agent of "+string(spec.Claim)+" to start", func() (runtime.Backend, bool) {
					if _, ok := readStandinClaudePID(pane, pidFile); ok {
						return runtime.BackendClaude, true
					}
					if _, ok := r.daemon.readyRegistration(spec.BootToken); ok {
						return runtime.BackendOmp, true
					}
					return "", false
				})
			},
		}
	})
}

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
