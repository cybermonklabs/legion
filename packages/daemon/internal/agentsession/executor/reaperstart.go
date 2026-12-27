package executor

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/reaper"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

// ReaperName is the supervisor binary's name, cmd/legion-toolreap. It is a program of its own
// because it outlives the executor: a tool's parent must still be there when the executor that
// asked for it has gone.
const ReaperName = "legion-toolreap"

// reaperPath is the reaper binary this executor starts. An explicit setting wins; otherwise it is
// taken from beside this executable, as the helper is.
func (e *Executor) reaperPath() (string, error) {
	path := e.cfg.Reaper
	if path == "" {
		self, err := os.Executable()
		if err != nil {
			return "", fmt.Errorf("executor: find %s beside this executable: %w", ReaperName, err)
		}
		path = filepath.Join(filepath.Dir(self), ReaperName)
	}
	info, err := os.Stat(path)
	if err != nil {
		return "", fmt.Errorf("executor: the reaper binary: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", fmt.Errorf("executor: the reaper binary %s is not a file", path)
	}
	return path, nil
}

// startReaper starts this generation's reaper, or reattaches to one already listening on its
// socket, and binds the cgroup instance to it. The reaper is a separate process, so the tools it
// forks have it as their parent and it survives this executor's death.
func (e *Executor) startReaper(session uuid.UUID, generation int64, instance uint64) (*exec.Cmd, *reaper.Client, error) {
	dir := reaperDir(e.cfg.Dir, session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("executor: %w", err)
	}
	socket := filepath.Join(dir, "reap.sock")

	// A reaper of this generation may already be listening: this executor restarted and its
	// children outlived it. Reattaching is the whole point of the reaper being its own program.
	if client, err := reaper.Dial(socket, generation); err == nil {
		if err := client.Bind(instance); err != nil {
			_ = client.Close()
			return nil, nil, err
		}
		return nil, client, nil
	}
	path, err := e.reaperPath()
	if err != nil {
		return nil, nil, err
	}
	// A stale socket file from a reaper that died cannot be listened on again.
	if _, err := os.Stat(socket); err == nil {
		if err := os.Remove(socket); err != nil {
			return nil, nil, fmt.Errorf("executor: remove the stale reaper socket: %w", err)
		}
	}
	cmd := exec.Command(path, "--socket", socket, "--generation", strconv.FormatInt(generation, 10))
	cmd.Env = []string{}
	cmd.Dir = dir
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("executor: start %s: %w", ReaperName, err)
	}
	client, err := dialReaper(socket, generation, 5*time.Second)
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, nil, err
	}
	if err := client.Bind(instance); err != nil {
		_ = client.Close()
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, nil, err
	}
	return cmd, client, nil
}

// dialReaper waits for the reaper to answer on its socket, and gives up rather than waiting for
// a program that is not coming.
func dialReaper(socket string, generation int64, within time.Duration) (*reaper.Client, error) {
	deadline := time.Now().Add(within)
	var last error
	for {
		client, err := reaper.Dial(socket, generation)
		if err == nil {
			return client, nil
		}
		last = err
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("executor: the reaper did not answer on %s: %w", socket, last)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func reaperDir(root string, session uuid.UUID) string {
	return filepath.Join(sessionDir(root, session), "reaper")
}

// launchToolwrap asks this generation's reaper to fork the helper with the call's three streams.
// The reaper is the forking process, so the tool's parent is the reaper and the identity recorded
// for the fork right is the reaper's own.
func (e *Executor) launchToolwrap(gen *generation, attempt uuid.UUID, argv []string, dir string, stdio [3]*os.File) (reaper.Child, error) {
	if gen.launcher == nil {
		return reaper.Child{}, ErrNoReaperLaunch
	}
	if err := gen.launcher.Claim(attempt); err != nil && !errors.Is(err, reaper.ErrClaimed) {
		return reaper.Child{}, err
	}
	return gen.launcher.Launch(attempt, argv, dir, stdio)
}

var _ = toolwrap.ModeNamespace
