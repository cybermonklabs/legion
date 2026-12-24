package launcher

import (
	"path/filepath"
)

// clearOtherPodsHomeLayers removes what another pod left in the pods' home layers directory of this
// pod's volume, before any role of this pod starts. Each role keeps its home layer under its own
// pod's directory there (RoleCover.HomeLayers), so a role never mounts a layer of an earlier pod
// whatever this finds; on a volume that outlives its pod the earlier pod's layers would otherwise
// fill the disk. The removal is the volume trimmer's: a child of the launcher in namespaces of its
// own removes each entry through descriptors and follows no link a role left in it
// (startContainedRemover). A removal that fails is logged, and the roles start all the same.
func clearOtherPodsHomeLayers(cover RoleCover, microVM bool, guard *pidGuard, logf func(string, ...any)) {
	root, own := cover.homeLayersRoot(), filepath.Base(cover.HomeLayers)
	if root != "" {
		return
	}
	if err := makeUnlinked(root); err != nil {
		logf("launcher: home layers: cannot make %s: %v", root, err)
		return
	}
	handle, err := openVolumeDir(root)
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
	if len(stale) == 0 {
		return
	}
	dir := &sweepDir{root: ReclaimableRoot{Path: root}, handle: handle}
	remover, err := startContainedRemover(guard, microVM, cover, []*sweepDir{dir})
	if err != nil {
		logf("launcher: home layers: cannot start the deleter for %d other pods' directories under %s: %v", len(stale), root, err)
		return
	}
	defer remover.close()
	for _, name := range stale {
		if err := remover.removeAll(dir, name); err != nil {
			logf("launcher: home layers: the directory %s that another pod left: %v", filepath.Join(root, name), err)
			continue
		}
		logf("launcher: home layers: removed the directory %s that another pod left", filepath.Join(root, name))
	}
}
