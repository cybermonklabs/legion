package conflicts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/commitid"
)

var maintainEvery int64 = 32768

var storeBudget int64 = 2 << 30

var storePackLimit = 1024

var clonePackLimit = 256

var storeCheckEvery int64 = 128

const maintainTimeout = 30 * time.Minute

const maintenanceTrash = "maintenance-trash"

var keepFetchedRefs = 1024

func (r *repository) worked(ctx context.Context) {
	r.workedN(ctx, 1)
}

func (r *repository) workedN(ctx context.Context, n int64) {
	if n <= 0 {
		return
	}
	after := r.work.Add(n)
	if at := r.maintainAt.Load(); at > 0 {
		if after >= at && r.maintainAt.CompareAndSwap(at, 0) {
			r.startMaintenance(ctx)
			return
		}
	} else if every := maintainEvery; every > 0 && (after-n)/every != after/every {
		r.startMaintenance(ctx)
		return
	}
	if every := storeCheckEvery; every > 0 && (after-n)/every != after/every && !r.maintaining.Load() && (r.storeOver() || r.clonePacksOver()) {
		r.startMaintenance(ctx)
	}
}

var errOverBudget = errors.New("over the store budget")

func (r *repository) storeOver() bool {
	if packCount(filepath.Join(r.store(), "pack")) > storePackLimit {
		return true
	}
	var volume syscall.Statfs_t
	if syscall.Statfs(r.dir, &volume) == nil && int64(volume.Blocks-volume.Bfree)*int64(volume.Bsize) <= storeBudget {
		return false
	}
	used := int64(0)
	for _, dir := range []string{comparisonStore, maintenanceTrash} {
		n, over := diskUse(filepath.Join(r.dir, dir), storeBudget-used)
		if over {
			return true
		}
		used += n
	}
	return false
}

func diskUse(dir string, limit int64) (used int64, over bool) {
	err := filepath.WalkDir(dir, func(_ string, entry fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		info, err := entry.Info()
		if err != nil {
			return nil
		}
		if used += (info.Size() + 4095) &^ 4095; limit >= 0 && used > limit {
			return errOverBudget
		}
		return nil
	})
	return used, errors.Is(err, errOverBudget)
}

func (r *repository) clonePacksOver() bool {
	return packCount(filepath.Join(r.dir, "objects", "pack")) > clonePackLimit
}

func packCount(dir string) int {
	entries, _ := os.ReadDir(dir)
	n := 0
	for _, entry := range entries {
		if strings.HasSuffix(entry.Name(), ".pack") {
			n++
		}
	}
	return n
}

func (r *repository) startMaintenance(ctx context.Context) {
	r.maintenanceMu.RLock()
	defer r.maintenanceMu.RUnlock()
	if r.maintenanceEnd.Err() != nil {
		return
	}
	if !r.maintaining.CompareAndSwap(false, true) {
		slog.Info("merge window: a maintenance pass is due while another runs, so none starts", "repository", r.dir)
		return
	}
	started := time.Now()
	r.maintenance.Go(func() {
		defer r.maintaining.Store(false)
		maintainCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), maintainTimeout)
		defer cancel()
		defer context.AfterFunc(r.maintenanceEnd, cancel)()
		held, droppedStore, err := r.maintain(maintainCtx)
		pass := MaintenancePass{Started: started, HeldSeconds: held.Seconds(), TotalSeconds: time.Since(started).Seconds(), DroppedStore: droppedStore}
		if err != nil {
			pass.Error = err.Error()
			slog.Warn("merge window: a maintenance pass failed", "repository", r.dir, "error", err, "held_seconds", pass.HeldSeconds, "total_seconds", pass.TotalSeconds, "dropped_store", droppedStore)
		} else {
			slog.Info("merge window: maintenance pass", "repository", r.dir, "held_seconds", pass.HeldSeconds, "total_seconds", pass.TotalSeconds, "dropped_store", droppedStore)
		}
		r.recordPass(pass)
	})
}

func (r *repository) dropStore(trash string) error {
	r.clearKept()
	store := r.store()
	if trash == "" || os.Rename(store, filepath.Join(trash, comparisonStore)) != nil {
		if err := os.RemoveAll(store); err != nil {
			return fmt.Errorf("delete the comparison store: %w", err)
		}
	}
	return r.ensureStore()
}

func (r *repository) maintain(ctx context.Context) (held time.Duration, droppedStore bool, err error) {
	droppedStore = r.storeOver()
	if droppedStore {
		storeBytes, _ := diskUse(r.store(), -1)
		trashBytes, _ := diskUse(filepath.Join(r.dir, maintenanceTrash), -1)
		slog.Info("merge window: a maintenance pass drops the comparison store", "repository", r.dir, "store_bytes", storeBytes, "trash_bytes", trashBytes, "store_packs", packCount(filepath.Join(r.store(), "pack")))
	}
	trashes := filepath.Join(r.dir, maintenanceTrash)
	trash := ""
	if os.MkdirAll(trashes, 0o700) == nil {
		if made, mkErr := os.MkdirTemp(trashes, "pass-"); mkErr == nil {
			trash = made
		}
	}
	if trash != "" {
		defer func() { err = errors.Join(err, os.RemoveAll(trash)) }()
	}
	g := gitRunner{repo: r, dir: r.dir}
	var rolled []listedPack
	packs, err := r.pruneFetchedRefs(ctx, g, trash)
	if err == nil {
		r.hooks.runBeforeRepack()
		rolled, err = r.writeRollUp(ctx, g, trashes, packs)
	}
	if err != nil && !droppedStore {
		return 0, false, err
	}
	held, dropErr := r.dropRolled(trash, rolled, droppedStore)
	return held, droppedStore, errors.Join(err, dropErr)
}

func (r *repository) writeRollUp(ctx context.Context, g gitRunner, trashes string, packs []listedPack) (rolled []listedPack, err error) {
	rolled = rollUp(packs)
	if len(rolled) == 0 {
		return nil, nil
	}
	picked := make(map[string]bool, len(rolled))
	for _, p := range rolled {
		picked[p.base] = true
	}
	var stdin bytes.Buffer
	for _, p := range packs {
		if !picked[p.base] {
			stdin.WriteByte('^')
		}
		stdin.WriteString(filepath.Base(p.base))
		stdin.WriteString(".pack\n")
	}
	tmp, err := os.MkdirTemp(trashes, "roll-up-")
	if err != nil {
		return nil, err
	}
	defer func() { err = errors.Join(err, os.RemoveAll(tmp)) }()
	out, err := g.execute(ctx, stdin.Bytes(), false, "pack-objects", "--stdin-packs", "--delta-base-offset", "-q", "--", filepath.Join(tmp, "pack"))
	if err != nil {
		return nil, err
	}
	hash := strings.TrimSpace(string(out))
	if !commitid.Valid(hash) {
		return nil, fmt.Errorf("git pack-objects named no pack it wrote: %q", hash)
	}
	name := "pack-" + hash
	installed := filepath.Join(r.dir, "objects", "pack", name)
	if _, err := os.Stat(installed + ".idx"); err == nil {
		if f, mkErr := os.OpenFile(installed+".promisor", os.O_WRONLY|os.O_CREATE|os.O_EXCL, 0o600); mkErr == nil {
			if closeErr := f.Close(); closeErr != nil {
				return nil, closeErr
			}
		} else if !errors.Is(mkErr, os.ErrExist) {
			return nil, mkErr
		}
		return slices.DeleteFunc(rolled, func(p listedPack) bool { return p.base == installed }), nil
	} else if !errors.Is(err, os.ErrNotExist) {
		return nil, err
	}
	written := filepath.Join(tmp, name)
	if err := os.WriteFile(written+".promisor", nil, 0o600); err != nil {
		return nil, err
	}
	var renamed []string
	for _, ext := range []string{".pack", ".rev", ".promisor", ".idx"} {
		if ext == ".rev" {
			if _, statErr := os.Stat(written + ext); errors.Is(statErr, os.ErrNotExist) {
				continue
			}
		}
		if renameErr := os.Rename(written+ext, installed+ext); renameErr != nil {
			for _, path := range renamed {
				renameErr = errors.Join(renameErr, os.Remove(path))
			}
			return nil, renameErr
		}
		renamed = append(renamed, installed+ext)
	}
	return rolled, nil
}

func (r *repository) pruneFetchedRefs(ctx context.Context, g gitRunner, trash string) ([]listedPack, error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	if err := r.collectTrash(trash); err != nil {
		return nil, err
	}
	out, err := g.run(ctx, nil, "for-each-ref", "--sort=-refname", "--format=%(refname)", "--", fetchedRefs)
	if err != nil {
		return nil, err
	}
	if refs := strings.Fields(string(out)); len(refs) > keepFetchedRefs {
		var deletes bytes.Buffer
		for _, ref := range refs[keepFetchedRefs:] {
			fmt.Fprintf(&deletes, "delete %s\n", ref)
		}
		if _, err := g.run(ctx, deletes.Bytes(), "update-ref", "--stdin"); err != nil {
			return nil, err
		}
	}
	if _, err := g.run(ctx, nil, "pack-refs", "--all", "--prune"); err != nil {
		return nil, err
	}
	return r.listPacks()
}

func (r *repository) collectTrash(trash string) error {
	trashes := filepath.Join(r.dir, maintenanceTrash)
	entries, err := os.ReadDir(trashes)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	for _, entry := range entries {
		name := entry.Name()
		if trash == "" {
			if err := os.RemoveAll(filepath.Join(trashes, name)); err != nil {
				return err
			}
		} else if name != filepath.Base(trash) {
			if err := os.Rename(filepath.Join(trashes, name), filepath.Join(trash, name)); err != nil {
				return err
			}
		}
	}
	return nil
}

func (r *repository) dropRolled(trash string, rolled []listedPack, store bool) (time.Duration, error) {
	r.fetch.Lock()
	defer r.fetch.Unlock()
	asked := time.Now()
	r.objects.Lock()
	var err error
	for _, pack := range rolled {
		cur, statErr := os.Stat(pack.base + ".pack")
		if errors.Is(statErr, os.ErrNotExist) {
			continue
		}
		if statErr != nil {
			err = errors.Join(err, statErr)
			continue
		}
		if !os.SameFile(pack.info, cur) {
			continue
		}
		for _, ext := range packExtensions {
			err = errors.Join(err, discardPackFile(pack.base+ext, trash))
		}
	}
	remnants, listErr := r.packRemnants()
	err = errors.Join(err, listErr)
	for _, path := range remnants {
		err = errors.Join(err, discardPackFile(path, trash))
	}
	if store {
		err = errors.Join(err, r.dropStore(trash))
	}
	r.objects.Unlock()
	return time.Since(asked), err
}

func discardPackFile(path, trash string) error {
	if trash != "" && os.Rename(path, filepath.Join(trash, filepath.Base(path))) == nil {
		return nil
	}
	if err := os.Remove(path); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}
