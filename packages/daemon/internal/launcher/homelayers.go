package launcher

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"
)

// serveHomeLayersClear removes, in the background, what other pods left in the pods' home layers
// directory of this pod's volume. Each role keeps its home layer under its own pod's directory
// there (RoleCover.HomeLayers), so a role never mounts a layer of an earlier pod whatever is still
// there, and the roles start without waiting for the removal: on a volume that outlives its pod the
// earlier pod's layers would otherwise fill the disk, but a large one must not hold every role past
// the daemon's wait for its launch. The channel closes once the removal has ended, by finishing or
// because ctx ended.
func serveHomeLayersClear(ctx context.Context, cfg Config, guard *pidGuard, logf func(string, ...any)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		clearOtherPodsHomeLayers(ctx, cfg.cover(), cfg.MicroVM, guard, cfg.trimDeleteLaunch, logf)
	}()
	return done
}

// clearOtherPodsHomeLayers removes each entry of the pods' home layers directory but this pod's
// own. The removal is the volume trimmer's: a child of the launcher in namespaces of its own removes
// each entry through descriptors and follows no link a role left in it (startContainedRemover). It
// makes nothing on the volume, so a volume with no room left still loses what other pods left: a
// directory that is not there holds nothing to remove. When ctx ends the deleter is killed, and an
// entry it had not finished stays for the next pod's launcher. A removal that fails is logged.
func clearOtherPodsHomeLayers(ctx context.Context, cover RoleCover, microVM bool, guard *pidGuard, launch trimDeleteLauncher, logf func(string, ...any)) {
	root, own := cover.homeLayersRoot(), filepath.Base(cover.HomeLayers)
	handle, err := openVolumeDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		logf("launcher: home layers: cannot open %s: %v", root, err)
		return
	}
	defer func() { _ = handle.Close() }()
	entries, err := handle.ReadDir()
	if err != nil {
		logf("launcher: home layers: cannot read %s: %v", root, err)
		return
	}
	var stale []string
	for _, entry := range entries {
		if entry.Name() != own {
			stale = append(stale, entry.Name())
		}
	}
	if len(stale) == 0 || ctx.Err() != nil {
		return
	}
	dir := &sweepDir{root: ReclaimableRoot{Path: root}, handle: handle}
	remover, err := startContainedRemover(guard, microVM, launch, cover, []*sweepDir{dir})
	if err != nil {
		logf("launcher: home layers: cannot start the deleter for %d other pods' directories under %s: %v", len(stale), root, err)
		return
	}
	removing := make(chan struct{})
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		select {
		case <-ctx.Done():
			_ = remover.cmd.Process.Kill()
		case <-removing:
		}
	}()
	defer func() {
		close(removing)
		<-stopped
		remover.close()
	}()
	for _, name := range stale {
		if ctx.Err() != nil {
			logf("launcher: home layers: stopped before the directories other pods left under %s were all removed: the launcher is ending", root)
			return
		}
		if err := remover.removeAll(dir, name); err != nil {
			logf("launcher: home layers: the directory %s that another pod left: %v", filepath.Join(root, name), err)
			continue
		}
		logf("launcher: home layers: removed the directory %s that another pod left", filepath.Join(root, name))
	}
}
