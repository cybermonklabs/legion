//go:build linux

package executor

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"syscall"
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
func (e *Executor) startReaper(session, incarnation uuid.UUID, generation int64, instance uint64, cgroup string) (*exec.Cmd, *reaper.Client, error) {
	dir := reaperDir(e.cfg.Dir, session)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, nil, fmt.Errorf("executor: %w", err)
	}
	// A unix socket path is limited to about 108 bytes, which a session directory under a long
	// root can exceed on its own. The socket therefore sits in one short directory named by the
	// first bytes of the session, not under the session's own path.
	socket, err := socketPath(e.cfg.Dir, session, incarnation, generation)
	if err != nil {
		return nil, nil, err
	}

	// A reaper of this generation may already be listening: this executor restarted and its
	// children outlived it. Reattaching is the whole point of the reaper being its own program.
	if client, err := reaper.Dial(socket, generation); err == nil {
		if err := client.Bind(instance, cgroup); err != nil {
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
	args := []string{"--socket", socket, "--generation", strconv.FormatInt(generation, 10)}
	if e.cfg.TrustReadOnlyUnmapped {
		args = append(args, "--trust-read-only-unmapped")
	}
	cmd := exec.Command(path, args...)
	cmd.Env = []string{}
	cmd.Dir = dir
	diagT := time.Now()
	if err := cmd.Start(); err != nil {
		return nil, nil, fmt.Errorf("executor: start %s: %w", ReaperName, err)
	}
	diagPhase("reaper.exec", diagT)
	diagT = time.Now()
	client, err := dialReaper(socket, generation, 5*time.Second)
	if err != nil {
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, nil, err
	}
	diagPhase("reaper.dial", diagT)
	diagT = time.Now()
	if err := client.Bind(instance, cgroup); err != nil {
		_ = client.Close()
		_ = cmd.Process.Kill()
		_, _ = cmd.Process.Wait()
		return nil, nil, err
	}
	diagPhase("reaper.bind", diagT)
	return cmd, client, nil
}

// diagPhase writes one timing sample for the e2e preload diagnosis. DIAGNOSTIC ONLY, never merge.
func diagPhase(name string, began time.Time) {
	_, _ = fmt.Fprintf(os.Stderr, "DIAGT %s %d\n", name, time.Since(began).Microseconds())
}

// diagCount writes one count sample for the e2e preload diagnosis. DIAGNOSTIC ONLY, never merge.
func diagCount(name string, n int) {
	_, _ = fmt.Fprintf(os.Stderr, "DIAGN %s %d\n", name, n)
}

// dialReaper waits for the reaper to answer on its socket, and gives up rather than waiting for
// a program that is not coming.
func dialReaper(socket string, generation int64, within time.Duration) (*reaper.Client, error) {
	deadline := time.Now().Add(within)
	var last error
	tries := 0
	for {
		tries++
		client, err := reaper.Dial(socket, generation)
		if err == nil {
			diagCount("reaper.dialtries", tries)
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
// for the fork right is the reaper's own. The attempt was claimed in the reaper before its right
// was consumed, so the launch only uses that claim.
func (e *Executor) launchToolwrap(gen *generation, attempt uuid.UUID, argv []string, dir string, stdio [3]*os.File, namespaced bool) (reaper.Child, error) {
	if gen.launcher == nil {
		return reaper.Child{}, ErrNoReaperLaunch
	}
	return gen.launcher.Launch(attempt, argv, dir, stdio, namespaced)
}

var _ = toolwrap.ModeNamespace

// socketPath is a short path for this generation's socket. A unix socket address holds about 108
// bytes, which a record directory under a long root exceeds on its own, so the socket cannot
// live beside the records. It lives under a directory named by a digest of the record directory
// instead: short, private to this executor's records, and the same after a restart, so a reaper
// that outlived its executor is found again rather than started twice.
//
// Each reaper has a directory of its own beneath that one, named by the session, the incarnation
// and the generation. The reaper keeps its durable records beside its socket — the instance it is
// bound to, the exits it saw, the reports it gave — so a directory shared by two reapers would
// hand one of them the other's binding. Two incarnations both open generation 1 of a session, and
// the later one must never find the earlier one's reaper, or its records, under its own name.
func socketPath(root string, session, incarnation uuid.UUID, generation int64) (string, error) {
	dir := reaperStateDir(root, session, incarnation, generation)
	base := filepath.Dir(dir)
	for _, d := range []string{base, dir} {
		if err := os.Mkdir(d, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return "", fmt.Errorf("executor: %w", err)
		}
		// The directory must be this executor's own: one another user made, or a link to one,
		// would let another process put a socket, or a record, where this executor looks for its
		// reaper's. Lstat reads the entry itself, so a symlink is refused rather than followed.
		info, err := os.Lstat(d)
		if err != nil {
			return "", fmt.Errorf("executor: %w", err)
		}
		st, ok := info.Sys().(*syscall.Stat_t)
		switch {
		case !info.IsDir():
			return "", fmt.Errorf("executor: the reaper socket directory %s is %s, not a directory", d, info.Mode().Type())
		case !ok || st.Uid != uint32(os.Geteuid()):
			return "", fmt.Errorf("executor: the reaper socket directory %s is not owned by this process's user %d", d, os.Geteuid())
		case info.Mode().Perm() != 0o700:
			return "", fmt.Errorf("executor: the reaper socket directory %s is mode %04o, not 0700", d, info.Mode().Perm())
		}
	}
	path := filepath.Join(dir, "reaper.sock")
	if len(path) >= 100 {
		return "", fmt.Errorf("executor: the reaper socket path %s is too long for a unix socket", path)
	}
	return path, nil
}

func reaperStateDir(root string, session, incarnation uuid.UUID, generation int64) string {
	digest := sha256.Sum256([]byte(root))
	base := filepath.Join(os.TempDir(), fmt.Sprintf("legion-reaper-%x", digest[:6]))
	// Session IDs are time-ordered, so their first bytes are shared by sessions made in the same
	// millisecond: the name is a digest of the whole session and incarnation instead.
	owner := sha256.Sum256(append(session[:], incarnation[:]...))
	return filepath.Join(base, fmt.Sprintf("%x-%d", owner[:9], generation))
}
