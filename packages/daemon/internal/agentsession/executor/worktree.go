package executor

import (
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
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

const worktreeTimeout = 60 * time.Second

// Worktree asks the source session's executor to make an explore fork's workspace.
// CallID is "fork:" followed by the fork session ID; Base must match the source's log.
type Worktree struct {
	Session uuid.UUID `json:"session"`
	CallID  string    `json:"call_id"`
	Base    string    `json:"base"`
	Fork    bool      `json:"fork"`
}

func (w Worktree) destination() (uuid.UUID, string, error) {
	if !w.Fork || w.Session == uuid.Nil {
		return uuid.Nil, "", errors.New("executor: Worktree needs a source session and the fork form")
	}
	id, _ := strings.CutPrefix(w.CallID, "fork:")
	fork, err := uuid.Parse(id)
	if err != nil || fork == uuid.Nil || fork == w.Session || w.CallID != "fork:"+fork.String() {
		return uuid.Nil, "", fmt.Errorf("executor: invalid fork call ID %q", w.CallID)
	}
	if !filepath.IsAbs(w.Base) || filepath.Clean(w.Base) != w.Base || w.Base == string(filepath.Separator) || strings.IndexByte(w.Base, 0) >= 0 {
		return uuid.Nil, "", fmt.Errorf("executor: the source workspace must be a clean absolute directory, got %q", w.Base)
	}
	return fork, sessionlog.ForkWorktreeDir(w.Base, fork), nil
}

// Worktree creates a sibling checkout at the source's Git HEAD or Jujutsu working copy.
// A repeated call returns only a checkout this executor recorded creating for the operation.
func (e *Executor) Worktree(ctx context.Context, w Worktree) (string, error) {
	fork, dest, err := w.destination()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeTimeout)
	defer cancel()
	e.mu.Lock()
	if err := e.ctx.Err(); err != nil {
		e.mu.Unlock()
		if lost := e.Err(); lost != nil {
			return "", lost
		}
		return "", err
	}
	e.wg.Add(1)
	e.mu.Unlock()
	defer e.wg.Done()
	stop := context.AfterFunc(e.ctx, cancel)
	defer stop()
	if e.cfg.Activity != nil {
		e.cfg.Activity(1)
		defer e.cfg.Activity(-1)
	}
	// A replacement driver may repeat this command while the first request is unwinding.
	s := e.session(fork)
	defer s.unlock()
	if err := ctx.Err(); err != nil {
		return "", err
	}
	if err := e.checkIdentity(); err != nil {
		return "", err
	}
	head, err := e.cfg.Log.Head(ctx, w.Session)
	if err != nil {
		return "", err
	}
	if ws := head.Spec.Workspace; ws == nil || ws.ExecutorID != e.cfg.ID || ws.Dir != w.Base {
		return "", fmt.Errorf("executor: %q is not the source session's workspace on this executor", w.Base)
	}
	if err := e.authorizeWorktreeFork(ctx, w.Session, fork); err != nil {
		return "", err
	}
	if err := e.makeWorktree(ctx, w, fork, dest); err != nil {
		return "", err
	}
	return dest, nil
}

func (e *Executor) authorizeWorktreeFork(ctx context.Context, source, fork uuid.UUID) error {
	head, err := e.cfg.Log.Head(ctx, fork)
	if err != nil {
		return err
	}
	if !head.WorktreePending || head.State != sessionlog.StateOpen || head.ClosePending ||
		head.Spec.Parent != nil || head.Spec.OneTurn || head.Spec.Fork == nil || head.Spec.Fork.Session != source {
		return fmt.Errorf("executor: session %s is not a pending explore fork of %s", fork, source)
	}
	return nil
}

// Worktree receipts stay in executor state, not in content the source can snapshot or the fork
// can replace. The root and version-control marker must still be the objects created by the call.
type worktreeReceipt struct {
	Request Worktree
	Marker  string
	Root    worktreeFile
	Repo    worktreeRepo
}

type worktreeRepo struct {
	File    worktreeFile
	Pointer string
}

type worktreeFile struct {
	Device uint64
	Inode  uint64
}

func worktreeFileID(info fs.FileInfo) worktreeFile {
	st := info.Sys().(*syscall.Stat_t)
	return worktreeFile{Device: uint64(st.Dev), Inode: st.Ino}
}

func (e *Executor) makeWorktree(ctx context.Context, w Worktree, fork uuid.UUID, dest string) error {
	uid := uint32(os.Geteuid())
	if e.cfg.User != nil {
		uid = e.cfg.User.UID
	}
	if _, err := worktreeDirectory(w.Base, uid); err != nil {
		return err
	}
	parent := filepath.Dir(dest)
	_, parentErr := worktreeDirectory(parent, uid)
	if parentErr != nil && !errors.Is(parentErr, fs.ErrNotExist) {
		return parentErr
	}
	state, err := filepath.EvalSymlinks(e.cfg.Dir)
	if err != nil {
		return err
	}
	if _, err := worktreeDirectory(state, uint32(os.Geteuid())); err != nil {
		return err
	}
	receiptPath := filepath.Join(state, ".fork-"+filepath.Base(dest)+".json")
	data, err := os.ReadFile(receiptPath)
	switch {
	case err == nil:
		var receipt worktreeReceipt
		if err := json.Unmarshal(data, &receipt); err != nil {
			return fmt.Errorf("executor: read worktree receipt: %w", err)
		}
		if receipt.Request != w || (receipt.Marker != ".git" && receipt.Marker != ".jj") {
			return fmt.Errorf("executor: worktree %q belongs to another operation", dest)
		}
		root, repo, err := worktreeObjects(dest, receipt.Marker, uid)
		if err != nil {
			return err
		}
		if root != receipt.Root || repo != receipt.Repo {
			return fmt.Errorf("executor: worktree %q no longer matches its creation receipt", dest)
		}
		return nil
	case !errors.Is(err, fs.ErrNotExist):
		return fmt.Errorf("executor: read worktree receipt: %w", err)
	}
	if _, err := os.Lstat(dest); !errors.Is(err, fs.ErrNotExist) {
		if err != nil {
			return err
		}
		return fmt.Errorf("executor: worktree destination %q already exists without a matching creation receipt", dest)
	}

	marker, repoDir, err := findWorktreeRepo(w.Base, uid)
	if err != nil {
		return err
	}
	source, _, err := openWorktreeDirectory(repoDir, uid, false)
	if err != nil {
		return err
	}
	defer source.Close()
	var revision string
	if marker == ".jj" {
		revision, err = e.worktreeJJ(ctx, source, nil, "log", "--no-graph", "-r", "@", "-T", "commit_id")
	} else {
		revision, err = e.worktreeGit(ctx, source, nil, "rev-parse", "--verify", "HEAD")
	}
	if err != nil {
		return err
	}
	// A commit ID, never a path, option or arbitrary revision expression, crosses commands.
	revision = strings.TrimSpace(revision)
	var hash [32]byte
	if len(revision) != 40 && len(revision) != 64 {
		return fmt.Errorf("executor: %s did not return one commit ID for %q", marker, w.Base)
	}
	if _, err := hex.Decode(hash[:], []byte(revision)); err != nil {
		return fmt.Errorf("executor: %s did not return one commit ID for %q", marker, w.Base)
	}
	// Jujutsu may spend time snapshotting. Check that the fork still wants a workspace
	// before we reserve the destination and start the checkout.
	if err := e.authorizeWorktreeFork(ctx, w.Session, fork); err != nil {
		return err
	}
	if parentErr != nil {
		// A simultaneous fork of this source may have created its shared parent.
		if err := e.makeWorktreeDirectory(ctx, parent, uid); err != nil {
			if _, check := worktreeDirectory(parent, uid); check != nil {
				return err
			}
		}
	}
	if _, err := worktreeDirectory(parent, uid); err != nil {
		return err
	}
	// Reserve the empty directory ourselves. Git accepts an existing empty directory, so merely
	// testing for absence before calling it would let us adopt someone else's directory.
	if err := e.makeWorktreeDirectory(ctx, dest, uid); err != nil {
		return err
	}
	checkout, reserved, err := openWorktreeDirectory(dest, uid, true)
	if err != nil {
		return err
	}
	defer checkout.Close()
	// Both VCSs canonicalize this inherited descriptor into their persistent checkout metadata.
	// A rename cannot point the in-progress checkout at an unrelated symlink target.
	const pinnedDestination = "/proc/self/fd/4/."
	if marker == ".jj" {
		_, err = e.worktreeJJ(ctx, source, checkout, "workspace", "add", "--name", filepath.Base(dest), "-r", revision, "--", pinnedDestination)
	} else {
		_, err = e.worktreeGit(ctx, source, checkout, "worktree", "add", "--detach", "--", pinnedDestination, revision)
	}
	if err != nil {
		return err
	}
	root, repo, err := worktreeObjects(dest, marker, uid)
	if err != nil {
		return err
	}
	if root != worktreeFileID(reserved) {
		return fmt.Errorf("executor: worktree destination %q was replaced during creation", dest)
	}
	if err := e.checkIdentity(); err != nil {
		return err
	}
	// Write proof before returning a success to the driver. If this executor dies before
	// recording proof, the next call refuses the existing path instead of adopting it.
	return saveWorktreeReceipt(receiptPath, worktreeReceipt{Request: w, Marker: marker, Root: root, Repo: repo})
}

func saveWorktreeReceipt(path string, receipt worktreeReceipt) error {
	f, err := os.OpenFile(path, os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600)
	if err != nil {
		return fmt.Errorf("executor: create worktree receipt: %w", err)
	}
	writeErr := json.NewEncoder(f).Encode(receipt)
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return fmt.Errorf("executor: save worktree receipt: %w", err)
	}
	return nil
}

// Descend without following links, and return a descriptor for the verified directory.
// Root and the executor can own ancestors, but other users must not be able to replace them.
func openWorktreeDirectory(path string, uid uint32, ownLeaf bool) (*os.File, fs.FileInfo, error) {
	const flags = syscall.O_RDONLY | syscall.O_CLOEXEC | syscall.O_DIRECTORY | syscall.O_NOFOLLOW
	dir, err := os.Open("/")
	if err != nil {
		return nil, nil, err
	}
	rest := strings.TrimPrefix(path, "/")
	for rest != "" {
		var part string
		part, rest, _ = strings.Cut(rest, "/")
		fd, err := syscall.Openat(int(dir.Fd()), part, flags, 0)
		dir.Close()
		if err != nil {
			return nil, nil, fmt.Errorf("executor: unsafe worktree path %q: %w", path, err)
		}
		dir = os.NewFile(uintptr(fd), part)
		info, err := dir.Stat()
		if err != nil {
			dir.Close()
			return nil, nil, err
		}
		mode, owner := info.Mode(), info.Sys().(*syscall.Stat_t).Uid
		if rest == "" && ownLeaf {
			if owner != uid || mode.Perm()&0o022 != 0 {
				dir.Close()
				return nil, nil, fmt.Errorf("executor: worktree directory %q must belong to tool user %d and not be writable by others", path, uid)
			}
		} else if (owner != uid && owner != uint32(os.Geteuid()) && owner != 0) || (mode.Perm()&0o022 != 0 && mode&os.ModeSticky == 0) {
			dir.Close()
			return nil, nil, fmt.Errorf("executor: worktree ancestor %q (component %q) is not protected from replacement", path, part)
		}
		if rest == "" {
			return dir, info, nil
		}
	}
	info, err := dir.Stat()
	if err != nil {
		dir.Close()
		return nil, nil, err
	}
	return dir, info, nil
}

func worktreeDirectory(path string, uid uint32) (fs.FileInfo, error) {
	f, info, err := openWorktreeDirectory(path, uid, true)
	if f != nil {
		f.Close()
	}
	return info, err
}

func findWorktreeRepo(base string, uid uint32) (marker, root string, err error) {
	var git string
	for dir := base; ; dir = filepath.Dir(dir) {
		for _, marker := range [...]string{".jj", ".git"} {
			if marker == ".git" && git != "" {
				continue
			}
			info, err := os.Lstat(filepath.Join(dir, marker))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return "", "", err
			}
			if info.Sys().(*syscall.Stat_t).Uid != uid || !(info.IsDir() || marker == ".git" && info.Mode().IsRegular()) {
				return "", "", fmt.Errorf("executor: %s at %q is not valid tool-owned repository metadata", marker, dir)
			}
			if marker == ".jj" {
				return marker, dir, nil
			}
			git = dir
		}
		if filepath.Dir(dir) == dir {
			break
		}
	}
	if git != "" {
		return ".git", git, nil
	}
	return "", "", fmt.Errorf("the source's workspace %s is in no git or jj repository, so the fork cannot get a worktree of its own", base)
}

func worktreeObjects(dest, marker string, uid uint32) (worktreeFile, worktreeRepo, error) {
	root, err := worktreeDirectory(dest, uid)
	if err != nil {
		return worktreeFile{}, worktreeRepo{}, err
	}
	metadata := filepath.Join(dest, marker)
	repo, err := os.Lstat(metadata)
	if err != nil {
		return worktreeFile{}, worktreeRepo{}, err
	}
	if repo.Sys().(*syscall.Stat_t).Uid != uid || (marker == ".git" && !repo.Mode().IsRegular()) || (marker == ".jj" && !repo.IsDir()) {
		return worktreeFile{}, worktreeRepo{}, fmt.Errorf("executor: unexpected repository metadata in worktree %q", dest)
	}
	pointer := metadata
	if marker == ".jj" {
		pointer = filepath.Join(metadata, "repo")
	}
	// The pointer must also match: its owner can repoint an otherwise unchanged file to a
	// different repository without replacing either inode.
	f, err := os.OpenFile(pointer, os.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK, 0)
	if err != nil {
		return worktreeFile{}, worktreeRepo{}, err
	}
	defer f.Close()
	info, err := f.Stat()
	if err != nil {
		return worktreeFile{}, worktreeRepo{}, err
	}
	if !info.Mode().IsRegular() || info.Sys().(*syscall.Stat_t).Uid != uid {
		return worktreeFile{}, worktreeRepo{}, fmt.Errorf("executor: invalid repository pointer %q", pointer)
	}
	const maxPointer = 8 << 10
	data, err := io.ReadAll(io.LimitReader(f, maxPointer+1))
	if err != nil {
		return worktreeFile{}, worktreeRepo{}, err
	}
	if len(data) == 0 || len(data) > maxPointer {
		return worktreeFile{}, worktreeRepo{}, fmt.Errorf("executor: invalid repository pointer %q", pointer)
	}
	return worktreeFileID(root), worktreeRepo{File: worktreeFileID(repo), Pointer: string(data)}, nil
}

func (e *Executor) makeWorktreeDirectory(ctx context.Context, dir string, uid uint32) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	parent, _, err := openWorktreeDirectory(filepath.Dir(dir), uid, false)
	if err != nil {
		return err
	}
	defer parent.Close()
	if e.cfg.User == nil {
		return syscall.Mkdirat(int(parent.Fd()), filepath.Base(dir), 0o700)
	}
	_, err = e.worktreeCommand(ctx, dir, "mkdir", []*os.File{parent}, "-m", "700", "--", "/proc/self/fd/3/"+filepath.Base(dir))
	return err
}

func worktreeDescriptors(source, destination *os.File) []*os.File {
	if destination != nil {
		return []*os.File{source, destination}
	}
	return []*os.File{source}
}

func (e *Executor) worktreeGit(ctx context.Context, source, destination *os.File, args ...string) (string, error) {
	return e.worktreeCommand(ctx, source.Name(), "git", worktreeDescriptors(source, destination),
		append([]string{"-C", "/proc/self/fd/3", "-c", "core.hooksPath=/dev/null", "-c", "core.fsmonitor=false"}, args...)...)
}

func (e *Executor) worktreeJJ(ctx context.Context, source, destination *os.File, args ...string) (string, error) {
	return e.worktreeCommand(ctx, source.Name(), "jj", worktreeDescriptors(source, destination),
		append([]string{"--repository", "/proc/self/fd/3", `--config=core.fsmonitor="none"`}, args...)...)
}

func (e *Executor) worktreeCommand(ctx context.Context, dir, tool string, files []*os.File, args ...string) (string, error) {
	var cmd *exec.Cmd
	mode := ""
	if e.namespaced {
		mode = toolwrap.ModeHelperNamespace
	} else if e.cfg.User != nil {
		mode = toolwrap.ModeHelperSupervisor
	}
	if mode != "" {
		if e.cfg.Toolwrap == "" {
			return "", errors.New("executor: worktree isolation requires toolwrap")
		}
		var cleanup func()
		var err error
		cmd, cleanup, err = worktreeSupervisor(ctx, e.cfg.Toolwrap, mode, e.cfg.User, files, tool, args...)
		if err != nil {
			return "", err
		}
		defer cleanup()
	} else {
		cmd = exec.CommandContext(ctx, tool, args...)
		cmd.ExtraFiles = files
		cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
		cmd.Cancel = func() error {
			err := syscall.Kill(-cmd.Process.Pid, syscall.SIGKILL)
			if errors.Is(err, syscall.ESRCH) {
				return os.ErrProcessDone
			}
			return err
		}
		cmd.WaitDelay = 2 * time.Second
	}
	// Git and Jujutsu enter the repository themselves, after the child switches to the tool
	// user. Starting with Cmd.Dir set to the source could traverse it as the executor user.
	cmd.Dir = "/"
	// Do not pass the executor's credentials, a tool call's Env, or execution-affecting
	// Git/Jujutsu environment variables. Commands never go through a shell.
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "LANG=C", "GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=/dev/null", "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "JJ_CONFIG=/dev/null"}
	out, err := cmd.Output()
	if ctx.Err() != nil && err != nil {
		return "", ctx.Err()
	}
	if err != nil {
		var exit *exec.ExitError
		if errors.As(err, &exit) {
			return "", fmt.Errorf("executor: %s in %q: %w: %s", tool, dir, err, strings.TrimSpace(string(exit.Stderr)))
		}
		return "", fmt.Errorf("executor: %s in %q: %w", tool, dir, err)
	}
	return string(out), nil
}

func worktreeSupervisor(ctx context.Context, binary, mode string, user *toolwrap.Identity, files []*os.File, tool string, args ...string) (*exec.Cmd, func(), error) {
	identity, err := json.Marshal(user)
	if err != nil {
		return nil, nil, err
	}
	read, lifetime, err := os.Pipe()
	if err != nil {
		return nil, nil, fmt.Errorf("executor: opening worktree helper lifetime pipe: %w", err)
	}
	cmd := exec.CommandContext(ctx, binary, append([]string{mode, strconv.Itoa(len(files)), string(identity), tool}, args...)...)
	cmd.ExtraFiles = append(append(make([]*os.File, 0, len(files)+1), files...), read)
	cmd.SysProcAttr = &syscall.SysProcAttr{}
	if mode == toolwrap.ModeHelperNamespace {
		cmd.SysProcAttr = toolwrap.NamespaceAttrs()
	}
	// Only this executor holds the write end. EOF means cancellation or death;
	// unlike Pdeathsig, it is independent of the Go thread that launched the child.
	cmd.Cancel = lifetime.Close
	cmd.WaitDelay = toolwrap.KillBound + 2*time.Second
	return cmd, func() {
		_ = lifetime.Close()
		_ = read.Close()
	}, nil
}
