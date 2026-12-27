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

func pruning(store supervise.Store, dir string, log *slog.Logger) supervise.Store {
	return pruningStore{Store: store, dir: dir, log: log}
}

type pruningStore struct {
	supervise.Store
	dir string
	log *slog.Logger
}

func (s pruningStore) PutClaim(ctx context.Context, c supervise.Claim) (bool, error) {
	over, err := s.Store.PutClaim(ctx, c)
	if err != nil {
		return false, err
	}
	supervise.AfterTurnCommit(ctx, func(context.Context) { s.written(c) })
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
	supervise.AfterTurnCommit(ctx, func(context.Context) { s.written(c) })
	return over, nil
}

func (s pruningStore) RetireDelivery(ctx context.Context, c supervise.Claim, deliveryID string) (bool, error) {
	over, err := s.Store.RetireDelivery(ctx, c, deliveryID)
	if err != nil {
		return false, err
	}
	supervise.AfterTurnCommit(ctx, func(context.Context) { s.written(c) })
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
		if (isDir && !runtime.IsClaimDir(entry.Name())) || !remove(entry.Name(), isDir) {
			continue
		}
		path := filepath.Join(resolved, entry.Name())
		if isDir {
			if err := rolefile.RemoveTree(path); err != nil {
				what := "secrets: remove a pane's gh directory"
				if !strings.HasSuffix(entry.Name(), claim.GHDirSuffix) {
					what = "secrets: remove a pane's agent-secrets directory"
				}
				log.Error(what, "dir", entry.Name(), "error", err)
			}
			continue
		}
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			log.Error("secrets: remove a pane secret file", "file", entry.Name(), "error", err)
		}
	}
}
