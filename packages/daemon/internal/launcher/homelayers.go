package launcher

import (
	"context"
	"errors"
	"io/fs"
	"path/filepath"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
)

// serveHomeLayersClear removes, in the background, what other pods left in the pods' home layers
// directory of this pod's volume. Each role keeps its home layer under its own pod's directory
// there (RoleCover.HomeLayers), so a role never mounts a layer of an earlier pod whatever is still
// there, and the roles start without waiting for the removal: on a volume that outlives its pod the
// earlier pod's layers would otherwise fill the disk, but a large one must not hold every role past
// the daemon's wait for its launch. The channel closes once the removal has ended, by finishing or
// because ctx ended.
//
// The controller's volume outlives its pods too, and its /tmp and /var/tmp are under its own pod's
// directory there (RoleCover.roleTemp), so those of its earlier pods go in the same way.
func serveHomeLayersClear(ctx context.Context, cfg Config, guard *pidGuard, logf func(string, ...any)) <-chan struct{} {
	done := make(chan struct{})
	go func() {
		defer close(done)
		cover := cfg.cover()
		clearOtherPods(ctx, cover, cover.HomeLayers, "home layers", cfg.MicroVM, guard, cfg.trimDeleteLaunch, logf)
		if cfg.controllerPod() {
			clearOtherPods(ctx, cover, filepath.Dir(cover.roleTemp(string(claim.RoleController))), "temporary files", cfg.MicroVM, guard, cfg.trimDeleteLaunch, logf)
		}
	}()
	return done
}

// clearOtherPods removes each entry beside mine, which is this pod's own directory in one that has a
// directory for each pod. The removal is the volume trimmer's: a child of the launcher in namespaces
// of its own removes each entry through descriptors and follows no link a role left in it
// (startContainedRemover). It
// goes on where the volume has no room for a directory that it would cover (containCovered), so a full
// volume still loses what other pods left. When ctx ends the deleter is killed, and an
// entry it had not finished stays for the next pod's launcher. A removal that fails is logged.
func clearOtherPods(ctx context.Context, cover RoleCover, mine, what string, microVM bool, guard *pidGuard, launch trimDeleteLauncher, logf func(string, ...any)) {
	root, own := filepath.Split(filepath.Clean(mine))
	root = filepath.Clean(root)
	handle, err := openVolumeDir(root)
	if errors.Is(err, fs.ErrNotExist) {
		return
	}
	if err != nil {
		logf("launcher: %s: cannot open %s: %v", what, root, err)
		return
	}
	defer func() { _ = handle.Close() }()
	entries, err := handle.ReadDir()
	if err != nil {
		logf("launcher: %s: cannot read %s: %v", what, root, err)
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
		logf("launcher: %s: cannot start the deleter for %d other pods' directories under %s: %v", what, len(stale), root, err)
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
			logf("launcher: %s: stopped before the directories other pods left under %s were all removed: the launcher is ending", what, root)
			return
		}
		if err := remover.removeAll(dir, name); err != nil {
			logf("launcher: %s: the directory %s that another pod left: %v", what, filepath.Join(root, name), err)
			continue
		}
		logf("launcher: %s: removed the directory %s that another pod left", what, filepath.Join(root, name))
	}
}
