package daemon

import (
	"context"
	"errors"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// pruning is store with a claim's secret files — and its gh directory (runtime.GHConfigDir) —
// removed whenever the claim is written with no process — queued, failed, or between
// one launch and the next. The runtime writes a pane's files and never removes them; the daemon,
// which knows when a claim's process ends, does. A launch writes its files after the claim is
// persisted without a locator, so a relaunch's own files are never the ones removed.
func pruning(store supervise.Store, dir string, log *slog.Logger) supervise.Store {
	return pruningStore{Store: store, dir: dir, log: log}
}

type pruningStore struct {
	supervise.Store
	dir string
	log *slog.Logger
}

// Every method that writes a claim is wrapped, so a claim written without a locator loses its
// files whichever write carried it; each answers the over mark the write left, as the store does.
func (s pruningStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	over, err := s.Store.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	s.written(c)
	return over, nil
}

func (s pruningStore) AdmitClaim(ctx context.Context, c supervise.Claim) (supervise.Claim, error) {
	bound, err := s.Store.AdmitClaim(ctx, c)
	if err != nil {
		return supervise.Claim{}, err
	}
	s.written(bound)
	return bound, nil
}

func (s pruningStore) PutClaimAndDelivery(ctx context.Context, c supervise.Claim, d supervise.Delivery) (bool, error) {
	over, err := s.Store.PutClaimAndDelivery(ctx, c, d)
	if err != nil {
		return false, err
	}
	s.written(c)
	return over, nil
}

func (s pruningStore) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	over, err := s.Store.RetireDelivery(ctx, c, deliveryID)
	if err != nil {
		return false, err
	}
	s.written(c)
	return over, nil
}

func (s pruningStore) ReleaseHolds(ctx context.Context, c supervise.Claim, holds []supervise.Hold) ([]supervise.Hold, bool, error) {
	freed, over, err := s.Store.ReleaseHolds(ctx, c, holds)
	if err != nil {
		return nil, false, err
	}
	s.written(c)
	return freed, over, nil
}

func (s pruningStore) written(c supervise.Claim) {
	if c.Locator == nil {
		removeSecretFiles(s.dir, s.log, func(name string, dir bool) bool { return runtime.ClaimOwns(c.Token, name, dir) })
	}
}

// pruneAllBut is boot's half: every file in the secrets directory that no claim with a process
// owns (runtime.ClaimOwns) goes, a claim's gh directory with it — what a daemon killed between
// clearing a locator and removing its files left. The daemon's own Dispatch token file outlives
// every claim.
func pruneAllBut(dir string, claims []supervise.Claim, log *slog.Logger) {
	removeSecretFiles(dir, log, func(name string, isDir bool) bool {
		if name == runtime.DispatchTokenFileName {
			return false
		}
		for _, c := range claims {
			if c.Locator != nil && runtime.ClaimOwns(c.Token, name, isDir) {
				return false
			}
		}
		return true
	})
}

// removeSecretFiles removes every file of dir that remove selects, and every directory it selects
// whose name ends in `-gh` — a claim's directory of gh files (runtime.GHConfigDir), which goes
// with the claim's other files, whole; remove is told whether the entry is a directory, since a
// claim owns its gh directory as a directory alone (runtime.ClaimOwns). A directory not made yet
// holds nothing; a file that will not go is logged and left for the next prune, never a failed
// write. Every other subdirectory is never a pane's: the daemon's own provider-env directory
// (config.ProviderEnvDir) lives here, and outlives every claim.
//
// Under the tmux runtime a claim's gh directory is one its pane's own user can write, so its
// removal follows no link and waits on no fifo (rolefile.RemoveTree): a link the pane plants in it
// is unlinked and what it names is never opened, and an entry the removal cannot take, such as a
// link under a directory the pane made 0555, is logged and left, with the gh directory holding
// it, for the next prune. dir sits under the operator's state directory, which may be reached
// through a link, and may be a link itself, so it is resolved once (filepath.EvalSymlinks) before
// it is read, and RemoveTree, which refuses a parent that is a link, takes the directory that link
// names.
func removeSecretFiles(dir string, log *slog.Logger, remove func(name string, dir bool) bool) {
	resolved, err := filepath.EvalSymlinks(dir)
	var entries []os.DirEntry
	if err == nil {
		entries, err = os.ReadDir(resolved)
	}
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		log.Error("secrets: list the pane secret files", "dir", dir, "error", err)
		return
	}
	for _, entry := range entries {
		isDir := entry.IsDir()
		if (isDir && !strings.HasSuffix(entry.Name(), claim.GHDirSuffix)) || !remove(entry.Name(), isDir) {
			continue
		}
		path := filepath.Join(resolved, entry.Name())
		if isDir {
			if err := rolefile.RemoveTree(path); err != nil {
				log.Error("secrets: remove a pane's gh directory", "dir", entry.Name(), "error", err)
			}
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Error("secrets: remove a pane secret file", "file", entry.Name(), "error", err)
		}
	}
}
