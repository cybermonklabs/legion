package workspace

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// PackDir is what the launcher reads of a clone's objects/pack.
type PackDir struct {
	// Packs counts the packs a repack can join: each with its index, and neither kept, cruft nor a
	// repack's temporary one.
	Packs int
	// Promisor says a promisor remote sent one of the packs, so the clone is a partial one.
	Promisor bool
	// Repacking says a repack's temporary pack is there: a running repack's, or one a killed one left.
	Repacking bool
	// Temporaries are the files git writes a pack through (PartialPack).
	Temporaries []string
}

// ReadPackDir reads the pack directory of the workspace's clone, which is empty where the clone
// has none.
func ReadPackDir(workspace Workspace) (PackDir, error) {
	if _, err := guardWorkspace(workspace.Dir, workspace.Clone, false); err != nil {
		return PackDir{}, err
	}
	dir, err := packDirOf(filepath.Join(workspace.Clone, ".git"))
	if err != nil || dir == "" {
		return PackDir{}, err
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return PackDir{}, fmt.Errorf("read the packs of %s: %w", workspace.Clone, err)
	}
	var packs PackDir
	files := make(map[string]bool, len(entries))
	for _, entry := range entries {
		files[entry.Name()] = true
	}
	for _, entry := range entries {
		name := entry.Name()
		switch stem, isPack := strings.CutSuffix(name, ".pack"); {
		case PartialPack(name):
			if entry.Type().IsRegular() {
				packs.Temporaries = append(packs.Temporaries, filepath.Join(dir, name))
			}
		case strings.HasSuffix(name, ".promisor"):
			packs.Promisor = true
		case isPack && strings.HasPrefix(name, ".tmp-"):
			packs.Repacking = true
		case isPack && files[stem+".idx"] && !files[stem+".keep"] && !files[stem+".mtimes"]:
			packs.Packs++
		}
	}
	return packs, nil
}

// PartialPack reports whether a file name in objects/pack is a tmp_* file, which index-pack and
// pack-objects write a pack through and git never reads, so a stale one can go. repack's
// .tmp-<pid>-pack-* is none: once it has its index git reads it as any other pack, and a later
// repack can leave an object to it alone.
func PartialPack(name string) bool {
	return strings.HasPrefix(name, "tmp_")
}

// packDirOf is the objects/pack of a git directory, or "" where there is none. git removes files
// there, so a link on the way to it is refused.
func packDirOf(gitDir string) (string, error) {
	path := gitDir
	for _, name := range []string{"", "objects", "pack"} {
		path = filepath.Join(path, name)
		info, err := os.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return "", nil
		case err != nil:
			return "", fmt.Errorf("read the pack directory: %w", err)
		case !info.IsDir():
			return "", fmt.Errorf("refusing the pack directory under %s: %s is no directory", gitDir, path)
		}
	}
	return path, nil
}

// promisorKey is a line of a git configuration that makes a remote a promisor one:
// remote.<name>.promisor, remote.<name>.partialclonefilter or extensions.partialClone.
var promisorKey = regexp.MustCompile(`(?im)^\s*(\[.*\]\s*)?(promisor|partialclone(filter)?)\s*(=|$)`)

// namesPromisor reports whether the clone's own configuration names a promisor remote. A line that
// matches and makes none, such as promisor = false, costs a rewrite of every pack, which drops no
// object either.
func namesPromisor(gitDir string) (bool, error) {
	path := filepath.Join(gitDir, "config")
	file, err := rolefile.OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY, 0)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return false, nil
	case err != nil:
		return false, fmt.Errorf("read the configuration of %s: %w", gitDir, err)
	}
	defer file.Close()
	config, err := rolefile.ReadBounded(file, path, packConfigLimit)
	if err != nil {
		return false, fmt.Errorf("read the configuration of %s: %w", gitDir, err)
	}
	return promisorKey.Match(config), nil
}

// repackConfig overrides what the clone's own configuration, which every role writes, could
// otherwise set: what runs, what the join costs, and which packs it may delete.
var repackConfig = [][2]string{
	{"core.hooksPath", "/dev/null"},
	{"core.fsmonitor", "false"},
	{"core.sharedRepository", "false"},
	// git removes a multi-pack index naming a pack it deletes only while it reads one.
	{"core.multiPackIndex", "true"},
	{"core.fsync", "committed"},
	{"core.bigFileThreshold", "32m"},
	{"pack.threads", "1"},
	{"pack.deltaCacheSize", "64m"},
	{"pack.packSizeLimit", "0"},
	{"repack.packKeptObjects", "false"},
}

// RepackCommand is the git that joins the packs of the clone, which packs describes, run as
// PackRefsCommand's is. It drops no object, reachable or not. In two cases it rewrites every pack,
// with -k keeping the unreachable objects, and is no geometric repack:
//   - the clone has a promisor remote, as a pack's marker or the clone's configuration says, where
//     git 2.47's pack-objects refuses --stdin-packs;
//   - a repack's temporary pack is there, which a geometric repack can leave objects to alone, and
//     which the repack that wrote it deletes when it fails.
func RepackCommand(workspace Workspace, packs PackDir) (args, env []string, dir string, err error) {
	gitDir, err := guardPackClone(workspace)
	if err != nil {
		return nil, nil, "", err
	}
	if _, err := packDirOf(gitDir); err != nil {
		return nil, nil, "", err
	}
	whole := packs.Promisor || packs.Repacking
	if !whole {
		if whole, err = namesPromisor(gitDir); err != nil {
			return nil, nil, "", err
		}
	}
	args = []string{"--git-dir=" + gitDir, "--no-pager"}
	for _, pair := range slices.Concat(packWindowConfig, repackConfig) {
		args = append(args, "-c", pair[0]+"="+pair[1])
	}
	args = append(args, "repack", "-d", "-l", "-n", "-q", "--no-write-bitmap-index")
	if whole {
		args = append(args, "-a", "-k")
	} else {
		args = append(args, "--geometric=2")
	}
	return args, slices.Concat(isolatedGitConfig, []string{"GIT_NO_LAZY_FETCH=1"}), workspace.Clone, nil
}
