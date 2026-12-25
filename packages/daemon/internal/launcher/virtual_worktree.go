package launcher

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/vwsclient"
	"github.com/sjawhar/legion/daemon/internal/vwsclient/vwsv1"
	"github.com/sjawhar/legion/daemon/internal/workspace"
	"golang.org/x/sys/unix"
)

const maxVirtualGitWorktrees = 2
const worktreeOperationTimeout = 3 * time.Minute

const worktreeInventoryName = "legion-virtual-worktrees.json"

type worktreeBroker struct {
	mu      sync.Mutex
	primary workspace.Workspace
	dir     string
	vws     *vwsclient.Client
	clean   func(context.Context, workspace.GitWorktreeRecord) (bool, error)
}

func serveWorktreeBroker(ctx context.Context, cfg Config, guard *pidGuard, logf func(string, ...any)) func() {
	if _, virtual := inVirtualRoot(cfg.Workspace); !virtual || !cfg.MicroVM || cfg.RolesDir == "" || fallbackCheckout(cfg.Workspace) != cfg.Workspace {
		return func() {}
	}
	primary, err := workspace.WorkspaceOf(cfg.Workspace)
	if err != nil {
		logf("launcher: virtual Git worktrees unavailable: %v", err)
		return func() {}
	}
	broker := &worktreeBroker{
		primary: primary, dir: filepath.Join(primary.Clone, ".git"), vws: vwsclient.New(vwsclient.RunDir),
		clean: func(ctx context.Context, row workspace.GitWorktreeRecord) (bool, error) {
			return gitWorktreeCleanInNamespace(ctx, guard, cfg, row)
		},
	}
	if err := broker.restore(ctx, logf); err != nil {
		logf("launcher: virtual Git worktree recovery: %v", err)
	}
	listener, err := listenWorktreeBroker(workspace.GitWorktreeSocket)
	if err != nil {
		logf("launcher: virtual Git worktrees unavailable: %v", err)
		return func() {}
	}
	httpServer := &http.Server{Handler: broker, ReadHeaderTimeout: 5 * time.Second,
		ReadTimeout: 5 * time.Second, WriteTimeout: worktreeOperationTimeout + 5*time.Second,
		BaseContext: func(net.Listener) context.Context { return ctx }}
	go func() { _ = httpServer.Serve(listener) }()
	return func() { _ = httpServer.Close() }
}

func listenWorktreeBroker(path string) (*net.UnixListener, error) {
	if info, err := os.Lstat(path); err == nil && info.Mode()&os.ModeSocket != 0 {
		if err := os.Remove(path); err != nil {
			return nil, err
		}
	}
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: path, Net: "unix"})
	if err != nil {
		return nil, err
	}
	if err := os.Chmod(path, 0600); err != nil {
		_ = listener.Close()
		return nil, err
	}
	return listener, nil
}

func (b *worktreeBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, trees, err := b.handle(w, r)
	reply := workspace.GitWorktreeReply{Trees: trees}
	if err != nil {
		reply.Error = err.Error()
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(reply)
}

func (b *worktreeBroker) handle(w http.ResponseWriter, r *http.Request) (int, []workspace.GitWorktreeRecord, error) {
	if r.URL.Path != "/" || r.Method != http.MethodPost {
		return http.StatusBadRequest, nil, errors.New("invalid virtual worktree request")
	}
	var req workspace.GitWorktreeRequest
	decoder := json.NewDecoder(http.MaxBytesReader(w, r.Body, workspace.GitWorktreeRPCMaxRequest))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&req); err != nil {
		return http.StatusBadRequest, nil, err
	}
	if _, err := decoder.Token(); err != io.EOF {
		return http.StatusBadRequest, nil, errors.New("expected one virtual worktree request")
	}
	switch req.Operation {
	case "add":
		if !hexOf(req.Commit, 40) || req.ID != "" || !filepath.IsAbs(req.Alias) || strings.ContainsAny(req.Alias, "\x00\n\r") {
			return http.StatusBadRequest, nil, errors.New("a virtual worktree needs a 40-hex commit and an absolute alias")
		}
	case "remove":
		if !hexOf(req.ID, 32) || req.Commit != "" || req.Alias != "" {
			return http.StatusBadRequest, nil, errors.New("remove needs only the broker's worktree ID")
		}
	case "list", "room":
		if req != (workspace.GitWorktreeRequest{Operation: req.Operation}) {
			return http.StatusBadRequest, nil, errors.New("inventory requests take no worktree selector")
		}
	default:
		return http.StatusBadRequest, nil, errors.New("unknown virtual worktree operation")
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(r.Context()), worktreeOperationTimeout)
	defer cancel()
	rows, err := b.load()
	if err != nil {
		return http.StatusInternalServerError, nil, err
	}
	if req.Operation == "list" {
		return http.StatusOK, rows, nil
	}
	if req.Operation == "add" || req.Operation == "room" {
		if err := b.checkCapacity(ctx, rows); err != nil {
			if errors.Is(err, workspace.ErrGitWorktreeCapacity) {
				return http.StatusConflict, nil, err
			}
			return http.StatusServiceUnavailable, nil, err
		}
	}
	if req.Operation == "room" {
		return http.StatusOK, nil, nil
	}
	if req.Operation == "add" {
		row, err := b.add(ctx, rows, req)
		if err != nil {
			return http.StatusUnprocessableEntity, nil, err
		}
		return http.StatusOK, []workspace.GitWorktreeRecord{row}, nil
	}
	if err := b.remove(ctx, rows, req.ID); err != nil {
		return http.StatusUnprocessableEntity, nil, err
	}
	return http.StatusOK, nil, nil
}

func (b *worktreeBroker) mountPath(id string) string {
	return filepath.Join(filepath.Dir(b.primary.Dir), workspace.VirtualGitWorktreeName(filepath.Base(b.primary.Dir), id))
}

func (b *worktreeBroker) checkCapacity(ctx context.Context, rows []workspace.GitWorktreeRecord) error {
	active, err := b.live(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		active[row.Mount] = row.Commit
	}
	if len(active) >= maxVirtualGitWorktrees {
		return fmt.Errorf("%w (%d secondary mounts)", workspace.ErrGitWorktreeCapacity, maxVirtualGitWorktrees)
	}
	return nil
}

func (b *worktreeBroker) live(ctx context.Context) (map[string]string, error) {
	status, err := b.vws.Status(ctx)
	if err != nil {
		return nil, err
	}
	if status.GetState() != vwsv1.StatusResult_READY {
		return nil, fmt.Errorf("vwsd is %s: %s", status.GetState(), status.GetReason())
	}
	active := make(map[string]string)
	prefix := b.mountPath("")
	for _, mount := range status.GetMounts() {
		path := mount.GetWorkspacePath()
		if id, ok := strings.CutPrefix(path, prefix); ok && hexOf(id, 32) {
			active[path] = hex.EncodeToString(mount.GetCommitId())
		}
	}
	return active, nil
}

func (b *worktreeBroker) add(ctx context.Context, rows []workspace.GitWorktreeRecord, req workspace.GitWorktreeRequest) (workspace.GitWorktreeRecord, error) {
	var entropy [16]byte
	if _, err := rand.Read(entropy[:]); err != nil {
		return workspace.GitWorktreeRecord{}, err
	}
	id := hex.EncodeToString(entropy[:])
	row := workspace.GitWorktreeRecord{ID: id, Alias: filepath.Clean(req.Alias), Mount: b.mountPath(id), Commit: strings.ToLower(req.Commit)}
	if err := b.save(append(rows, row)); err != nil {
		return row, err
	}
	if err := b.mount(ctx, row); err != nil {
		var refused *vwsclient.Error
		if errors.As(err, &refused) {
			// A transport failure might have lost the answer to a successful mount.
			err = errors.Join(err, b.save(rows))
		}
		return row, fmt.Errorf("mount commit %s: %w", row.Commit, err)
	}
	return row, nil
}

func (b *worktreeBroker) remove(ctx context.Context, rows []workspace.GitWorktreeRecord, id string) error {
	index := slices.IndexFunc(rows, func(row workspace.GitWorktreeRecord) bool { return row.ID == id })
	if index < 0 {
		return fmt.Errorf("unknown virtual worktree %q", id)
	}
	row := rows[index]
	active, err := b.live(ctx)
	if err != nil {
		return err
	}
	if active[row.Mount] != row.Commit {
		return fmt.Errorf("the virtual worktree %q has no matching live mount", row.Alias)
	}
	clean, err := b.clean(ctx, row)
	if err != nil {
		return fmt.Errorf("check %s before unmounting: %w", row.Alias, err)
	}
	if !clean {
		return fmt.Errorf("%q contains modified or untracked files", row.Alias)
	}
	if err := b.vws.Unmount(ctx, row.Mount); err != nil {
		return err
	}
	return b.save(slices.Delete(rows, index, index+1))
}

func (b *worktreeBroker) mount(ctx context.Context, row workspace.GitWorktreeRecord) error {
	commit, err := hex.DecodeString(row.Commit)
	if err != nil {
		return err
	}
	_, err = b.vws.Mount(ctx, &vwsv1.MountRequest{WorkspacePath: row.Mount, Repo: b.primary.Repo.String(),
		CommitId: commit, Listing: vwsv1.Listing_WHOLE, Uid: uint32(os.Getuid()), Gid: uint32(os.Getgid()), Workspace: filepath.Base(row.Mount)})
	return err
}

func (b *worktreeBroker) restore(ctx context.Context, logf func(string, ...any)) error {
	rows, err := b.load()
	if err != nil || len(rows) == 0 {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, worktreeOperationTimeout)
	defer cancel()
	mounted, err := b.live(ctx)
	if err != nil {
		return err
	}
	for _, row := range rows {
		switch held := mounted[row.Mount]; held {
		case row.Commit:
		case "":
			if len(mounted) >= maxVirtualGitWorktrees {
				logf("launcher: virtual Git worktree %s for %s has no free mount slot", row.Mount, row.Alias)
				continue
			}
			if err := b.mount(ctx, row); err != nil {
				logf("launcher: virtual Git worktree %s for %s could not be restored: %v", row.Mount, row.Alias, err)
				continue
			}
			mounted[row.Mount] = row.Commit
		default:
			logf("launcher: virtual Git worktree %s for %s holds %s, expected %s", row.Mount, row.Alias, held, row.Commit)
			continue
		}
		if _, err := os.Stat(filepath.Join(row.Mount, ".git")); err != nil {
			logf("launcher: virtual Git worktree %s for %s has incomplete Git metadata: %v", row.Mount, row.Alias, err)
		}
	}
	return nil
}

func (b *worktreeBroker) load() ([]workspace.GitWorktreeRecord, error) {
	data, err := rolefile.Read(filepath.Join(b.dir, worktreeInventoryName), 1<<20)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var rows []workspace.GitWorktreeRecord
	if err := json.Unmarshal(data, &rows); err != nil {
		return nil, err
	}
	if len(rows) > maxVirtualGitWorktrees {
		return nil, fmt.Errorf("the virtual worktree inventory contains %d entries, limit %d", len(rows), maxVirtualGitWorktrees)
	}
	ids := make(map[string]bool, len(rows))
	for _, row := range rows {
		if !hexOf(row.ID, 32) || !hexOf(row.Commit, 40) || row.Mount != b.mountPath(row.ID) || !filepath.IsAbs(row.Alias) || ids[row.ID] {
			return nil, fmt.Errorf("invalid virtual worktree inventory entry %q", row.ID)
		}
		ids[row.ID] = true
	}
	return rows, nil
}

func (b *worktreeBroker) save(rows []workspace.GitWorktreeRecord) error {
	dir, err := rolefile.OpenDirectory(unix.AT_FDCWD, b.dir, b.dir)
	if err != nil {
		return err
	}
	defer unix.Close(dir)
	tmp := ".virtual-worktrees-" + rand.Text()
	fd, err := rolefile.Openat(dir, tmp, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0600)
	if err != nil {
		return err
	}
	defer unix.Unlinkat(dir, tmp, 0)
	f := os.NewFile(uintptr(fd), tmp)
	if err := json.NewEncoder(f).Encode(rows); err != nil {
		_ = f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return unix.Renameat(dir, tmp, dir, worktreeInventoryName)
}

func hexOf(s string, n int) bool {
	if len(s) != n {
		return false
	}
	_, err := hex.DecodeString(s)
	return err == nil
}
