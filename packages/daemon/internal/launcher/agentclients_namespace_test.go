//go:build linux

package launcher

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"net"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/legionacp"
	"github.com/sjawhar/legion/daemon/internal/agentrun"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
)

const (
	openSocketsEnv = "LEGION_LAUNCHER_TEST_OPEN_SOCKETS"
	openFilesEnv   = "LEGION_LAUNCHER_TEST_OPEN_FILES"
)

func init() { mainHelpers[openSocketsEnv] = openSockets }

func openSockets() {
	for _, root := range filepath.SplitList(os.Getenv(openSocketsEnv)) {
		_ = filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
			if err != nil || entry.Type()&fs.ModeSocket != 0 {
				fmt.Printf("%s %s\n", filepath.Base(path), openSocket(path))
			}
			return nil
		})
	}
	if dir := os.Getenv(openFilesEnv); dir != "" {
		fmt.Printf("%s %s\n", filepath.Base(dir), openFiles(dir))
	}
}

func openSocket(path string) string {
	if err := os.Chdir(filepath.Dir(path)); err != nil {
		return "refused"
	}
	conn, err := net.Dial("unix", filepath.Base(path))
	if err != nil {
		return "refused"
	}
	_ = conn.Close()
	return "opened"
}

// openFiles opens each file that dir, a /proc/<pid>/fd directory, lists. It answers "opened" when one
// opens, "refused" when dir cannot be listed or no file in it opens, and "unknown" when dir lists no
// file, so that an empty list is not read as a refusal. Each open is read-only and nonblocking and
// takes no controlling terminal, so that a pipe or a terminal in the list cannot hold the probe.
func openFiles(dir string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return "refused"
	}
	if len(entries) == 0 {
		return "unknown"
	}
	for _, entry := range entries {
		file, err := os.OpenFile(filepath.Join(dir, entry.Name()), os.O_RDONLY|syscall.O_NONBLOCK|syscall.O_NOCTTY, 0)
		if err == nil {
			_ = file.Close()
			return "opened"
		}
	}
	return "refused"
}

func TestTheSocketOfTheClientsIsHidden(t *testing.T) {
	t.Parallel()
	for name, microVM := range map[string]bool{"microVM": true, "gVisor": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			if microVM {
				requireNamespaceParents(t)
			}
			r := newRoleCommandRig(t)
			r.m.cfg.MicroVM = microVM
			r.m.private = filepath.Join(r.cover.RolesDir, r.role, RolePrivateDir)
			dir := generationDir(r.m.private, 5)
			if err := os.MkdirAll(dir, 0o700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(filepath.Join(dir, "role.md"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			state := t.TempDir()
			settings, _, err := r.m.agentSettings(shimwire.LauncherStart{Generation: 5, Agent: &shimwire.LauncherAgentOrder{
				Program: shimwire.AgentProgramClaudeCode, Role: r.role, Beside: [][]string{{"/bin/true"}},
				RoleTextFile: filepath.Join(generationDir(filepath.Join(r.m.cfg.fixedRoot(), RolePrivateDir), 5), "role.md"),
			}}, []string{"XDG_STATE_HOME=" + state}, dir, "")
			if err != nil {
				t.Fatal(err)
			}
			onlyMode := filepath.Join(dir, "mode.sock")
			program := r.m.besideEnvironment(nil, settings)
			beside := shimwire.EnvValue(program, besideSocketVariable)
			kept := filepath.Join(shimwire.EnvValue(program, legionacp.StateVariable), "kept.sock")
			for _, path := range []string{settings.Clients, onlyMode, beside, kept} {
				listener, err := net.Listen("unix", path)
				if err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = listener.Close() })
				if err := os.Chmod(path, 0o600); err != nil {
					t.Fatal(err)
				}
			}
			conn, err := net.Dial("unix", settings.Clients)
			if err != nil {
				t.Fatalf("a process outside the role cannot open the socket: %v", err)
			}
			_ = conn.Close()

			self, err := os.Executable()
			if err != nil {
				t.Fatal(err)
			}
			paths := []string{
				r.cover.FixedRoot, r.cover.RolesDir, state,
				settings.Clients,
				fmt.Sprintf("/proc/%d/root%s", os.Getpid(), settings.Clients),
				kept,
				shimwire.EnvValue(settings.Environment, besideSocketVariable),
			}
			files := fmt.Sprintf("/proc/%d/fd", os.Getpid())
			ctx, cancel := context.WithTimeout(t.Context(), waitBound(t))
			defer cancel()
			active := &child{generation: 5, unproven: make(chan struct{}), done: make(chan struct{}), agentSpawned: make(chan struct{})}
			process, err := (&agentHost{m: r.m, generation: 5, active: active}).Start(ctx, agentrun.Command{
				Argv: []string{
					"/usr/bin/env", openSocketsEnv + "=" + strings.Join(paths, string(filepath.ListSeparator)), openFilesEnv + "=" + files, self,
				},
				Environment: os.Environ(),
			})
			if err != nil {
				t.Fatal(err)
			}
			said := make(chan string, 1)
			go func() {
				text, _ := io.ReadAll(process)
				said <- string(text)
			}()
			defer func() {
				if err := process.End(ctx); err != nil {
					t.Error(err)
				}
			}()
			select {
			case text := <-said:
				want := []string{"envoy.sock opened", "mode.sock opened", "acp.sock refused", "acp.sock refused", "kept.sock refused", "envoy.sock opened", "fd refused"}
				if got := strings.Split(strings.TrimSpace(text), "\n"); !slices.Equal(got, want) {
					t.Fatalf("the agent program found %q, want %q; the launcher's log: %s", got, want, r.m.log.stderr.(*lockedBuffer).String())
				}
			case <-time.After(waitBound(t)):
				t.Fatal("the agent program did not end")
			}
		})
	}
}
