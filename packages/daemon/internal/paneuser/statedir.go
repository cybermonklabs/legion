package paneuser

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log/slog"
	"os"
	"path/filepath"
	"slices"

	"golang.org/x/sys/unix"

	"github.com/cybermonklabs/legion/packages/daemon/internal/rolefile"
)

func PaneStateDir(stateDir string) string { return filepath.Join(stateDir, "panes") }

func CredentialsDir(stateDir string) string {
	return filepath.Join(PaneStateDir(stateDir), "credentials")
}

var daemonUID = os.Getuid()

type LayoutDir struct {
	Path       string
	PaneWrites bool
}

func PrepareStateDir(stateDir string, modes Modes, layout []LayoutDir, log *slog.Logger) error {
	if err := makeDir(stateDir, 0o700); err != nil {
		return err
	}
	if err := modes.Apply(stateDir, modes.Root()); err != nil {
		return err
	}
	if !modes.paneUser {
		return nil
	}
	paneWrites := map[string]bool{}
	asides := NewStepLog(Entries{
		Log: log, Level: slog.LevelWarn,
		Message: "legion daemon: a pane left an entry where the daemon makes a directory of its own; it is renamed aside to make way for the daemon's directory, and the boot goes on. Look at what is under the aside name and remove it (docs/deployment.md, \"Running panes as their own user\")",
		Summary: "legion daemon: the boot renamed aside more entries a pane left where it makes directories of its own than it names with a line each, and counts the rest here; it renamed aside every one of them. Look for the names ending in .pane-<UTC time> beside the state directory's own directories, and remove them (docs/deployment.md, \"Running panes as their own user\")",
	})
	defer asides.End()
	for _, dir := range layout {
		mode := modes.Dir()
		if dir.PaneWrites {
			mode = modes.SharedDir()
		}
		if paneWrites[filepath.Dir(dir.Path)] {
			makeDirUnderPaneWritable(dir.Path, mode, modes, log, asides)
		} else if err := modes.MakeDir(dir.Path, mode); err != nil {
			return err
		}
		if dir.PaneWrites {
			paneWrites[dir.Path] = true
		}
	}
	return nil
}

func makeDirUnderPaneWritable(path string, mode fs.FileMode, modes Modes, log *slog.Logger, asides *StepLog) {
	err := makeDirNoFollow(path, daemonUID, modes.Group(), mode, func(aside, stood string) {
		asides.Line("path", path, "aside", aside, "stood", stood)
	})
	if err != nil {
		log.Warn("legion daemon: the boot could not make a directory of its own inside a directory the pane user writes, and goes on without it; what needs it fails when it runs, naming it. Look at what stands at the path and remove it if a pane left it (docs/deployment.md, \"Running panes as their own user\")",
			"path", path, "error", err)
	}
}

func makeDir(path string, mode fs.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}

func EarlierClone(root string, depth int, account Account, log *slog.Logger) (string, int) {
	dir, fd := openRoot(root)
	if dir == nil {
		return "", 0
	}
	defer dir.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || int(stat.Uid) != daemonUID {
		return "", 0
	}
	passes := NewStepLog(Entries{
		Log: log, Level: slog.LevelWarn,
		Message: "legion daemon: the boot passed an entry below the state directory's clones and workspaces that it does not take for a clone an earlier daemon made; the entry is left where it stands, nothing a symlink there leads to is read, and the boot goes on. Look at it, and remove it if a pane left it (docs/deployment.md, \"Running panes as their own user\")",
		Summary: "legion daemon: the boot passed more entries below the row than it names with a line each, and counts the rest here; it passed every one of them and left each where it stands. Look at the row, and remove what a pane left there (docs/deployment.md, \"Running panes as their own user\")",
		Attrs:   []any{"row", root},
	})
	defer passes.End()
	return earlierCloneBelow(dir, fd, root, depth, account, func(path, stood string) { passes.Line("path", path, "stood", stood) })
}

const walkBatch = 256

func earlierCloneBelow(dir *os.File, fd int, path string, depth int, account Account, passed func(path, stood string)) (clone string, owner int) {
	eachName(dir, path, passed, func(name string) bool {
		clone, owner = earlierCloneAt(fd, name, filepath.Join(path, name), depth, account, passed)
		return clone != ""
	})
	return clone, owner
}

func earlierCloneAt(parent int, name, path string, depth int, account Account, passed func(path, stood string)) (string, int) {
	dir, fd := directoryBelow(parent, name, path, passed, func(stat unix.Stat_t) bool {
		switch {
		case int(stat.Uid) == account.UID:
			return false
		case int(stat.Uid) != daemonUID:
			passed(path, kindStanding(stat))
			return false
		}
		return stat.Mode&unix.S_ISGID == 0
	})
	if dir == nil {
		return "", 0
	}
	defer dir.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil || !madeBeforeThePaneUser(stat, account) {
		return "", 0
	}
	if depth > 1 {
		return earlierCloneBelow(dir, fd, path, depth-1, account, passed)
	}
	for _, marker := range []string{".jj", ".git"} {
		var held unix.Stat_t
		if unix.Fstatat(fd, marker, &held, unix.AT_SYMLINK_NOFOLLOW) == nil && held.Mode&unix.S_IFMT == unix.S_IFDIR && int(held.Uid) == daemonUID {
			return path, int(held.Uid)
		}
	}
	passed(path, fmt.Sprintf("%s that holds no .jj or .git of that user's", kindStanding(stat)))
	return "", 0
}

func madeBeforeThePaneUser(stat unix.Stat_t, account Account) bool {
	return stat.Mode&unix.S_IFMT == unix.S_IFDIR && int(stat.Uid) != account.UID && int(stat.Uid) == daemonUID && stat.Mode&unix.S_ISGID == 0
}

func SharedClones(root string, passed func(path, why string)) []string {
	dir, fd := openRoot(root)
	if dir == nil {
		return nil
	}
	defer dir.Close()
	var clones []string
	eachName(dir, root, passed, func(owner string) bool {
		ownerPath := filepath.Join(root, owner)
		ownerDir, ownerFD := directoryBelow(fd, owner, ownerPath, passed, nil)
		if ownerDir == nil {
			return false
		}
		defer ownerDir.Close()
		eachName(ownerDir, ownerPath, passed, func(repo string) bool {
			if clone := cloneBelow(ownerFD, repo, filepath.Join(ownerPath, repo), passed); clone != "" {
				clones = append(clones, clone)
			}
			return false
		})
		return false
	})
	slices.Sort(clones)
	return clones
}

func openRoot(root string) (*os.File, int) {
	parent, name, err := rolefile.OpenParent(root, ancestorOpenFlag)
	if err != nil {
		return nil, -1
	}
	fd, err := rolefile.OpenDirectory(parent, name, root)
	rolefile.CloseWalked(parent)
	if err != nil {
		return nil, -1
	}
	return os.NewFile(uintptr(fd), root), fd
}

func eachName(dir *os.File, path string, passed func(path, why string), each func(name string) (stop bool)) {
	for {
		names, err := dir.Readdirnames(walkBatch)
		for _, name := range names {
			if each(name) {
				return
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				passed(path, err.Error())
			}
			return
		}
	}
}

func directoryBelow(parent int, name, path string, passed func(path, why string), enters func(stat unix.Stat_t) bool) (*os.File, int) {
	var stat unix.Stat_t
	if err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if !errors.Is(err, unix.ENOENT) {
			passed(path, (&fs.PathError{Op: "stat", Path: path, Err: err}).Error())
		}
		return nil, -1
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		passed(path, kindStanding(stat))
		return nil, -1
	}
	if enters != nil && !enters(stat) {
		return nil, -1
	}
	fd, err := rolefile.OpenDirectory(parent, name, path)
	if err != nil {
		passed(path, err.Error())
		return nil, -1
	}
	return os.NewFile(uintptr(fd), path), fd
}

func cloneBelow(parent int, name, path string, passed func(path, why string)) string {
	dir, fd := directoryBelow(parent, name, path, passed, nil)
	if dir == nil {
		return ""
	}
	defer dir.Close()
	var held unix.Stat_t
	switch err := unix.Fstatat(fd, ".git", &held, unix.AT_SYMLINK_NOFOLLOW); {
	case errors.Is(err, unix.ENOENT):
		passed(path, "a directory that holds no .git")
	case err != nil:
		passed(path, (&fs.PathError{Op: "stat", Path: filepath.Join(path, ".git"), Err: err}).Error())
	case held.Mode&unix.S_IFMT != unix.S_IFDIR:
		passed(path, "a directory whose .git is a "+kindStanding(held))
	default:
		return path
	}
	return ""
}
