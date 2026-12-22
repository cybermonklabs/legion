package launcher

import (
	"bytes"
	"context"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
)

const workspaceMoveEntries = 10000
const workspaceMoveBudget = 5 * time.Minute
const workspaceMoveRetryDelay = 5 * time.Minute
const WorkspaceMoveJJSubcommand = "workspace-move-jj"

type moveClient interface {
	Status(context.Context) (*vwsv1.StatusResult, error)
	MoveBase(context.Context, *vwsv1.MoveBaseRequest) (*vwsv1.MoveBaseResult, error)
}

type workspaceMover struct {
	client   moveClient
	dir      string
	managers []*manager
	logf     func(string, ...any)
	jj       func(context.Context, ...string) (string, error)
	// A reconnect may send starts while the old connection is still moving the mount.
	barrier    sync.RWMutex
	failed     error
	retryAfter time.Time
}

func serveWorkspaceMoves(ctx context.Context, cfg Config, managers []*manager) <-chan struct{} {
	done := make(chan struct{})
	if _, virtual := inVirtualRoot(cfg.Workspace); !virtual {
		close(done)
		return done
	}
	// The checkout fallback is a link, not a mount whose lower layer can move.
	if cfg.Workspace != fallbackCheckout(cfg.Workspace) {
		close(done)
		return done
	}
	m := &workspaceMover{client: vwsclient.New(filepath.Dir(vwsAdminDir)), dir: cfg.Workspace, managers: managers, logf: managers[0].logf}
	m.jj = func(ctx context.Context, args ...string) (string, error) {
		return moveJJInNamespace(ctx, managers[0], args)
	}
	for _, role := range managers {
		role.workspaceMove = m
	}
	go func() {
		defer close(done)
		tick := time.NewTicker(60 * time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				m.poll(ctx)
			}
		}
	}()
	return done
}

func (m *workspaceMover) poll(ctx context.Context) {
	if !m.barrier.TryRLock() {
		return
	}
	eligible := m.failed == nil && !time.Now().Before(m.retryAfter)
	m.barrier.RUnlock()
	if !eligible {
		return
	}
	bounded, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	status, err := m.client.Status(bounded)
	if err != nil {
		m.logf("launcher: workspace move status: %v", err)
		return
	}
	if status.GetState() != vwsv1.StatusResult_READY {
		return
	}
	for _, mount := range status.GetMounts() {
		if mount.GetWorkspacePath() != m.dir || mount.GetMode() == vwsv1.Mode_CHECKOUT || mount.GetUpperEntries() < workspaceMoveEntries {
			continue
		}
		owner := m.managers[0]
		owner.mu.Lock()
		writer, supported := owner.writer, owner.movesSupported
		owner.mu.Unlock()
		if writer == nil || !supported {
			return
		}
		base := mount.GetCommitId()
		var fork [20]byte
		if len(base) != len(fork) {
			return
		}
		output, err := m.forkPoint(bounded)
		if err != nil {
			m.logf("launcher: workspace move fork point: %v", err)
			return
		}
		id := strings.TrimSpace(output)
		if len(id) != hex.EncodedLen(len(fork)) {
			return
		}
		if _, err := hex.Decode(fork[:], []byte(id)); err != nil || bytes.Equal(fork[:], base) {
			return
		}
		// Status and the graph read can outlive a refusal. Order publication
		// against execute setting its retry deadline.
		if !m.barrier.TryRLock() {
			return
		}
		defer m.barrier.RUnlock()
		if m.failed != nil || time.Now().Before(m.retryAfter) {
			return
		}
		issue := strings.ToUpper(filepath.Base(m.dir))
		if err := writer.WriteFrameContext(bounded, shimwire.WorkspaceMoveWindow{Issue: issue, UpperEntries: mount.GetUpperEntries()}); err != nil {
			m.logf("launcher: request workspace move window: %v", err)
		}
		return
	}
}

func (m *workspaceMover) forkPoint(ctx context.Context) (string, error) {
	// Use the vws-status graph expression without snapshotting or reading the
	// carry record while roles are still running.
	return m.jj(ctx, "log", "--ignore-working-copy", "--color=never", "--no-graph", "-r",
		"fork_point(@ | trunk())", "-T", `commit_id ++ "\n"`)
}

func (m *workspaceMover) execute(ctx context.Context) (shimwire.WorkspaceMoved, error) {
	m.barrier.Lock()
	defer m.barrier.Unlock()
	if m.failed != nil {
		return shimwire.WorkspaceMoved{}, m.failed
	}
	if time.Now().Before(m.retryAfter) {
		return shimwire.WorkspaceMoved{}, nil
	}
	started := time.Now()
	var stopped sync.WaitGroup
	failures := make(chan error, len(m.managers))
	for _, role := range m.managers {
		stopped.Add(1)
		go func() {
			defer stopped.Done()
			role.mu.Lock()
			active := role.child
			role.mu.Unlock()
			if active != nil {
				failures <- role.endGeneration(active, role.cfg.StopGrace)
			}
		}()
	}
	stopped.Wait()
	close(failures)
	for err := range failures {
		if err != nil {
			m.failed = fmt.Errorf("workspace move could not end every role; roles stay stopped: %w", err)
			m.logf("launcher: workspace move: %v", m.failed)
			return shimwire.WorkspaceMoved{}, m.failed
		}
	}
	bounded, cancel := context.WithTimeout(ctx, workspaceMoveBudget)
	defer cancel()
	result, err := m.move(bounded)
	result.Seconds = time.Since(started).Seconds()
	if err != nil {
		m.logf("launcher: workspace move: %v", err)
		if m.failed != nil {
			return result, m.failed
		}
		// A safe refusal can persist. Give relaunched roles time to do work
		// before asking for another window that would stop their processes.
		m.retryAfter = time.Now().Add(workspaceMoveRetryDelay)
	}
	return result, nil
}

func (m *workspaceMover) move(ctx context.Context) (shimwire.WorkspaceMoved, error) {
	started := time.Now()
	if _, err := m.jj(ctx, "status"); err != nil {
		return shimwire.WorkspaceMoved{}, err
	}
	body, err := m.jj(ctx, "workspace", "vws-status", "--json")
	if err != nil {
		return shimwire.WorkspaceMoved{}, err
	}
	var status struct {
		Base  string   `json:"base_commit"`
		Fork  string   `json:"fork_point"`
		Carry []string `json:"carry"`
	}
	if err := json.Unmarshal([]byte(body), &status); err != nil {
		return shimwire.WorkspaceMoved{}, fmt.Errorf("read jj vws-status: %w", err)
	}
	commit, err := hex.DecodeString(status.Fork)
	if err != nil || len(commit) != 20 {
		return shimwire.WorkspaceMoved{}, fmt.Errorf("jj vws-status gave no fork point commit: %q", status.Fork)
	}
	if status.Fork == status.Base {
		// The graph or jj's recorded base can change before the granted window.
		// The generations have already stopped once, so delay the next request.
		m.retryAfter = time.Now().Add(workspaceMoveRetryDelay)
		return shimwire.WorkspaceMoved{Commit: status.Base}, nil
	}
	// jj can omit submodule entries from both the current tree and the mounted base.
	// Check both before replacing paths that the sidecar would discard.
	const unsafePaths = `if(file_type == "git-submodule" || file_type == "conflict", json(path) ++ "\n")`
	entries, err := m.jj(ctx, "file", "list", "--ignore-working-copy", "--color=never", "-T", unsafePaths)
	if err != nil {
		return shimwire.WorkspaceMoved{}, err
	}
	baseEntries, err := m.jj(ctx, "file", "list", "--ignore-working-copy", "--color=never", "-T", unsafePaths, "-r", status.Base)
	if err != nil {
		return shimwire.WorkspaceMoved{}, err
	}
	if err := movePathNames(ctx, m.dir, status.Carry, entries, baseEntries); err != nil {
		return shimwire.WorkspaceMoved{}, err
	}
	carry := make([][]byte, len(status.Carry))
	for i, path := range status.Carry {
		carry[i] = []byte(path)
	}
	moved, err := m.client.MoveBase(ctx, &vwsv1.MoveBaseRequest{WorkspacePath: m.dir, CommitId: commit, CarryPaths: carry})
	if err != nil {
		var refused *vwsclient.Error
		if errors.As(err, &refused) {
			if refused.Code == vwsv1.Error_BUSY && refused.Message == filepath.Clean(m.dir)+" is in use" {
				return shimwire.WorkspaceMoved{}, fmt.Errorf("%s: holder identity unavailable (other process namespace): %w", m.dir, err)
			}
			if refused.Code == vwsv1.Error_BUSY || refused.Code == vwsv1.Error_UNAVAILABLE {
				return shimwire.WorkspaceMoved{}, err
			}
		}
		m.failed = fmt.Errorf("the base move has an unknown outcome; roles stay stopped: %w", err)
		return shimwire.WorkspaceMoved{}, err
	}
	if _, err := m.jj(ctx, "workspace", "update-base", "--base", status.Fork); err != nil {
		m.failed = fmt.Errorf("the lower layer moved to %s but jj could not update its base; roles stay stopped: %w", status.Fork, err)
		return shimwire.WorkspaceMoved{}, m.failed
	}
	seconds := time.Since(started).Seconds()
	m.logf("launcher: workspace moved to %s in %.3fs (%d carried)", status.Fork, seconds, moved.GetCarried())
	return shimwire.WorkspaceMoved{Commit: status.Fork, Seconds: seconds, Carried: moved.GetCarried()}, nil
}

// WalkDir does not follow links. Only entries the sidecar carries whole can be skipped.
func movePathNames(ctx context.Context, root string, carry []string, entryLists ...string) error {
	preserved := map[string]struct{}{".jj": {}, ".git": {}}
	for _, path := range carry {
		preserved[path] = struct{}{}
	}
	possibleSubmodules := make(map[string]struct{})
	for _, entries := range entryLists {
		dec := json.NewDecoder(strings.NewReader(entries))
		for {
			var path string
			if err := dec.Decode(&path); err != nil {
				if errors.Is(err, io.EOF) {
					break
				}
				return fmt.Errorf("read jj submodule and conflict paths: %w", err)
			}
			if path == "." || !fs.ValidPath(path) || strings.ContainsRune(path, 0) {
				return fmt.Errorf("invalid jj submodule or conflict path %q", path)
			}
			possibleSubmodules[path] = struct{}{}
		}
	}
	root = filepath.Clean(root)
	prefix := strings.TrimRight(root, string(filepath.Separator)) + string(filepath.Separator)
	return filepath.WalkDir(root, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return fmt.Errorf("inspect workspace names before base move: %w", err)
		}
		if err := ctx.Err(); err != nil {
			return err
		}
		if path == root {
			return nil
		}
		rel := strings.TrimPrefix(path, prefix)
		if _, ok := preserved[rel]; ok {
			if entry.IsDir() {
				return filepath.SkipDir
			}
			return nil
		}
		name := entry.Name()
		if !utf8.ValidString(name) {
			return fmt.Errorf("refuse base move: invalid UTF-8 filename %q", path)
		}
		if name == ".git" || name == ".jj" {
			return fmt.Errorf("refuse base move: nested working-copy metadata at %q", path)
		}
		if _, ok := possibleSubmodules[rel]; ok && entry.IsDir() {
			f, err := os.Open(path)
			if err != nil {
				return fmt.Errorf("inspect submodule or conflict %q: %w", path, err)
			}
			children, err := f.ReadDir(1)
			closeErr := f.Close()
			if err != nil && !errors.Is(err, io.EOF) || closeErr != nil {
				return fmt.Errorf("inspect submodule or conflict %q: %w", path, errors.Join(err, closeErr))
			}
			if len(children) != 0 {
				return fmt.Errorf("refuse base move: populated submodule or conflict directory %q", path)
			}
			return filepath.SkipDir
		}
		return nil
	})
}

// Each jj runs behind the role covers, without the launcher's tokens or admin socket. The admin
// call stays in the launcher; jj reads role-written configuration and must never inherit it.
func moveJJInNamespace(ctx context.Context, m *manager, args []string) (string, error) {
	self, err := os.Executable()
	if err != nil {
		return "", err
	}
	argv := append([]string{"launcher", WorkspaceMoveJJSubcommand}, m.cfg.cover().flags()...)
	if m.cfg.MicroVM {
		argv = append(argv, "--"+MicroVMFlag)
	}
	argv = append(argv, "--workspace", m.cfg.Workspace, "--")
	argv = append(argv, args...)
	attr, err := roleNamespaceAttr(m.cfg.MicroVM)
	if err != nil {
		return "", err
	}
	cmd := exec.CommandContext(ctx, self, argv...)
	cmd.SysProcAttr = attr
	cmd.WaitDelay = workspaceReadSetup
	stdout, stderr := newAnswerBuffer(workspaceReadAnswerBytes), newAnswerBuffer(workspaceReadAnswerBytes)
	cmd.Stdout, cmd.Stderr = stdout, stderr
	if _, err := m.guard.start(cmd); err != nil {
		return "", err
	}
	defer m.guard.done(cmd.Process.Pid)
	var user *os.File
	if m.cfg.MicroVM {
		user, err = holdRoleNamespace(cmd.Process.Pid)
		if err != nil {
			_ = endUnheldRoleInit(cmd.Process.Pid)
			_ = cmd.Wait()
			return "", err
		}
		defer user.Close()
	}
	waited := cmd.Wait()
	if user != nil {
		waited = errors.Join(waited, sweepUserNamespace(user))
	}
	if waited != nil {
		return "", fmt.Errorf("jj %v: %w: %s", args, waited, stderr.buf.String())
	}
	if stdout.over() || stderr.over() {
		return "", errors.New("workspace move jj exceeded the answer size")
	}
	return stdout.buf.String(), nil
}

// WorkspaceMoveJJ is the contained child of the launcher. uid 1000 in the nested namespace is
// the workspace owner; locked covers prevent commands named by jj configuration reaching secrets.
func WorkspaceMoveJJ(cover RoleCover, microVM bool, dir string, args []string, out, stderr io.Writer) error {
	if err := cover.validate(WorkspaceMoveJJSubcommand); err != nil {
		return err
	}
	if !filepath.IsAbs(dir) {
		return errors.New("workspace move needs an absolute workspace")
	}
	if err := requireLaunched(WorkspaceMoveJJSubcommand, microVM); err != nil {
		return err
	}
	home, release, err := containWorkspaceRead(cover, dir, microVM)
	if err != nil {
		return err
	}
	defer release()
	if err := guardRead(dir); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(home, readUserConfig), nil, 0600); err != nil {
		return err
	}
	cmd := exec.Command("jj", append(append([]string{}, launcherReadConfig...), args...)...)
	cmd.Dir, cmd.Env, cmd.Stdout, cmd.Stderr = dir, launcherReadEnv(home), out, stderr
	done, err := nestedReadStarter(cmd)
	if err != nil {
		return err
	}
	defer done()
	return cmd.Wait()
}
