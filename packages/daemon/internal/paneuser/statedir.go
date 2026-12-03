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

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// PaneStateDir is the state directory a pane of a deployment with a pane user is given as its
// LEGION_STATE_DIR: `<state_dir>/panes`, which that user writes in, in place of the daemon's own
// state directory, which it may pass through and not write. A pane writes its stall-exit records
// and its attribution files there.
func PaneStateDir(stateDir string) string { return filepath.Join(stateDir, "panes") }

// CredentialsDir is where a provisioning credential's own directory is made under a pane user:
// `<state_dir>/panes/credentials`. The helper runs as the pane user and makes a 0700 directory
// of its own in it per provisioning, so no other user reads the token file it holds.
func CredentialsDir(stateDir string) string {
	return filepath.Join(PaneStateDir(stateDir), "credentials")
}

// daemonUID is the uid of the user the daemon runs as, which owns every directory of the state
// directory's layout the daemon itself made: one standing under a directory the pane user writes
// whose uid is another is that user's own and not the daemon's (PrepareStateDir). It is a
// variable because this host has one user: a test stands a second owner in by moving the uid the
// daemon compares against, as the tests of this package stand a pane user in with an account
// whose uid is not this process's.
var daemonUID = os.Getuid()

// LayoutDir is one directory below the state directory that a pane reaches, as PrepareStateDir
// makes it under a pane user: its path, and whether the pane user writes in it as well as reads
// it (PaneWrites, Modes.SharedDir) or only enters and reads it (Modes.Dir). The package that owns
// each directory names its path; the caller hands the rows over (internal/runtime/tmux's
// StateDirLayout), since this package is a leaf and imports none of those owners.
type LayoutDir struct {
	Path       string
	PaneWrites bool
}

// PrepareStateDir makes the state directory and, under a pane user, every directory of layout
// below it, each with the mode and group its row gives it: it is the boot's one maker of them, so
// that a pane never meets one of these directories made by chance, at the mode and the group of
// whichever writer happened to reach it first. layout lists each directory before the ones below
// it, so the directory above a row stands by the time the row is made.
//
// A pane cannot stop a boot with an entry of its own. A row below a row the pane user writes in
// (PaneWrites) stands inside a directory that user writes, so that user may rename away the name
// the daemon made and leave a symlink, a file or a directory of its own there. What stands at
// such a name is read with no symlink followed, and anything but a directory the daemon owns is
// renamed aside in the same directory as `<name>.pane-<UTC time>`, after which the daemon's own
// directory is made under the same open parent and given its mode and group through a
// descriptor of itself (makeDirNoFollow); the boot logs one line to log naming both paths and
// goes on. Nothing the pane left is deleted, read or written through: the rename moves the entry
// itself, so what a symlink names keeps its mode, its group and its contents, and an operator
// finds what the pane left under the aside name. A pane that puts an entry back at the name
// while the boot makes its directory has that entry renamed aside in turn, with its own line, a
// bounded number of times; a directory still not made after them is one more line, and the boot
// goes on without it, so what needs it fails later, naming it. No row below a row the pane user
// writes in is ever the boot's error. The lines of the entries renamed aside are one step's
// (StepLog): the first EntriesLogged of them over every row, and then one line with the count of
// the rest, each still renamed aside.
//
// The boot still refuses a symlink at an element of `state_dir`'s own path and at the
// directories directly in it. `<state_dir>` is 0710 (Modes.Root), which the pane user passes
// through and cannot write, so a symlink there is the operator's own and no pane's doing: it is
// named in the refusal rather than renamed aside, since what the operator provisioned is not the
// daemon's to move (Modes.Apply).
//
// Without a pane user it makes the state directory alone, 0700, as a deployment with no pane user
// always has: the directories below it stay their own writers' to make, at their own modes.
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
	// The rows the pane user writes in, filled as the layout is walked: a row below one of them
	// is a name that user can rename away, and is made the way that answers an entry it left
	// there.
	paneWrites := map[string]bool{}
	asides := NewStepLog(log, slog.LevelWarn, "legion daemon: the boot renamed aside more entries a pane left where it makes directories of its own than it names with a line each, and counts the rest here; it renamed aside every one of them. Look for the names ending in .pane-<UTC time> beside the state directory's own directories, and remove them (docs/deployment.md, \"Running panes as their own user\")")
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

// makeDirUnderPaneWritable makes one directory of the layout that stands inside a directory the
// pane user writes, renaming aside whatever that user left at the name (makeDirNoFollow), and
// logs the boot's one line to asides for each entry it renamed: the path the daemon made and the
// name what stood there now stands at, with the kind it was, so an operator can look at it and
// remove it.
//
// A directory it could not make — a pane's loop that put an entry back at the name at every
// attempt — is the boot's one line too, naming the path and the last failure, and the boot goes
// on without it rather than refuse: the pane user writes the directory above it, so whatever
// stops the make there may be a pane's doing. What needs the directory fails when it runs,
// naming it: a provision's credential under `panes/credentials`, a clone under
// `repos/github.com`.
func makeDirUnderPaneWritable(path string, mode fs.FileMode, modes Modes, log *slog.Logger, asides *StepLog) {
	err := makeDirNoFollow(path, daemonUID, modes.Group(), mode, func(aside, stood string) {
		asides.Line("legion daemon: a pane left an entry where the daemon makes a directory of its own; it is renamed aside to make way for the daemon's directory, and the boot goes on. Look at what is under the aside name and remove it (docs/deployment.md, \"Running panes as their own user\")",
			"path", path, "aside", aside, "stood", stood)
	})
	if err != nil {
		log.Warn("legion daemon: the boot could not make a directory of its own inside a directory the pane user writes, and goes on without it; what needs it fails when it runs, naming it. Look at what stands at the path and remove it if a pane left it (docs/deployment.md, \"Running panes as their own user\")",
			"path", path, "error", err)
	}
}

// makeDir makes the state directory and every directory above it at mode, which the process
// umask narrows, as the mode of a directory a boot makes has always been narrowed; the mode it
// keeps is the one Modes.Apply gives it next, which no umask touches.
//
// The state directory's own path is the operator's: it stands where `state_dir` names, above
// everything the pane user can reach, so the directories above it are made as every boot made
// them and a symlink anywhere in it is the operator's own. os.MkdirAll takes such a symlink for
// the directory and makes nothing, and the Apply that follows refuses the path, naming it,
// rather than give the directory the symlink names to the pane user's group (Modes.Apply); the
// boot then fails with that error and deletes nothing. Every directory below it is made by a
// maker that follows no symlink (Modes.MakeDir), or, below one the pane user writes, by the one
// that renames a pane's own entry aside rather than let it stop the boot (makeDirNoFollow).
func makeDir(path string, mode fs.FileMode) error {
	if err := os.MkdirAll(path, mode); err != nil {
		return fmt.Errorf("create %s: %w", path, err)
	}
	return nil
}

// EarlierClone is the first directory depth levels below root that an earlier daemon made as its
// own user and that holds a clone, with the uid that owns the clone's `.jj` or `.git`, and ""
// where root holds none. root is a row of the state directory that every shared clone, issue
// workspace or reviewer's own clone stands below, and depth how far below it each one stands
// (internal/daemon's refusal of what the pane user does not own names the three); account is
// the pane user.
//
// The pane user writes root and the layout the daemon makes in it (Modes.SharedDir), so any name
// below root may be a pane's symlink, a file, or a directory it made, moved or swapped in. The
// walk follows no symlink at any step: the directories above root are opened one at a time from
// the filesystem root (rolefile.OpenParent), and each directory below is opened under the
// descriptor of the one above it (rolefile.OpenDirectory) and judged by its own descriptor, not
// by its name. It judges by what no pane can make:
//
//   - It enters only a directory of the daemon's user that has no setgid bit. Under a pane user
//     the daemon gives every directory it makes the bit (Modes.Dir, Modes.SharedDir). A directory
//     moves into another only where its mover may write it, and the daemon's directories a pane
//     writes all have the bit. So a directory of the daemon's user without it was made before the
//     deployment named a pane user, and no pane can make one, move one in or clear its bit.
//   - At depth, a directory it entered is an earlier daemon's clone when its `.jj` or its `.git`
//     is a directory of the daemon's user, read under its descriptor with no symlink followed.
//
// A directory of the pane user's own is passed with no word, since the pane user's helper made
// it and no earlier daemon's directory can be moved in below it, and so is a setgid one of the
// daemon's user: that is the layout the daemon makes under a pane user, or one a pane moved, and
// the two cannot be told apart. Anything else the walk does not enter — a symlink, a file, a
// directory of another user, one it could not read, or a directory at depth that holds no `.jj`
// or `.git` of the daemon's user — is passed with one line to log naming its path and what stood
// there, for the first EntriesLogged of them below root, and with one line counting the rest once
// the walk is over (StepLog). The walk goes on past each, so a pane cannot stop a boot this way,
// and nothing a symlink leads to is opened. A root the walk cannot open as a directory of the
// daemon's user holds nothing it judges: what stands at a row, and at the state directory's own
// path, is PrepareStateDir's to rename aside or refuse.
//
// It writes nothing and renames nothing aside, so `legion config check` can run it as the boot
// does.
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
	passes := NewStepLog(log, slog.LevelWarn, "legion daemon: the boot passed more entries below the row than it names with a line each, and counts the rest here; it passed every one of them and left each where it stands. Look at the row, and remove what a pane left there (docs/deployment.md, \"Running panes as their own user\")",
		"row", root)
	defer passes.End()
	return earlierCloneBelow(dir, fd, root, depth, account, passes)
}

// walkBatch is how many names EarlierClone reads of a directory at a time, so a directory the
// pane user filled with names costs the walk no more memory than this many at once.
const walkBatch = 256

// earlierCloneBelow is EarlierClone's walk of dir, a directory opened as path under the
// descriptor fd, whose entries stand depth levels above the clones it looks for.
func earlierCloneBelow(dir *os.File, fd int, path string, depth int, account Account, passes *StepLog) (string, int) {
	for {
		names, err := dir.Readdirnames(walkBatch)
		for _, name := range names {
			if clone, owner := earlierCloneAt(fd, name, filepath.Join(path, name), depth, account, passes); clone != "" {
				return clone, owner
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				logPassed(passes, path, err.Error())
			}
			return "", 0
		}
	}
}

// earlierCloneAt judges name, an entry of the directory parent, path being name as the log
// prints it: a directory EarlierClone enters is walked further where depth is more than one, and
// is otherwise a clone where it holds a `.jj` or `.git` of the daemon's user.
func earlierCloneAt(parent int, name, path string, depth int, account Account, passes *StepLog) (string, int) {
	var stat unix.Stat_t
	if err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		if !errors.Is(err, unix.ENOENT) {
			logPassed(passes, path, (&fs.PathError{Op: "stat", Path: path, Err: err}).Error())
		}
		return "", 0
	}
	switch {
	case stat.Mode&unix.S_IFMT != unix.S_IFDIR:
		logPassed(passes, path, kindStanding(stat))
		return "", 0
	case int(stat.Uid) == account.UID:
		return "", 0
	case int(stat.Uid) != daemonUID:
		logPassed(passes, path, kindStanding(stat))
		return "", 0
	case stat.Mode&unix.S_ISGID != 0:
		return "", 0
	}
	fd, err := rolefile.OpenDirectory(parent, name, path)
	if err != nil {
		logPassed(passes, path, err.Error())
		return "", 0
	}
	dir := os.NewFile(uintptr(fd), path)
	defer dir.Close()
	// The descriptor is what is judged: a pane that swapped the name since the stat has the walk
	// read what it swapped in, and that is entered only if it too is an earlier daemon's.
	if err := unix.Fstat(fd, &stat); err != nil || !madeBeforeThePaneUser(stat, account) {
		return "", 0
	}
	if depth > 1 {
		return earlierCloneBelow(dir, fd, path, depth-1, account, passes)
	}
	for _, marker := range []string{".jj", ".git"} {
		var held unix.Stat_t
		if unix.Fstatat(fd, marker, &held, unix.AT_SYMLINK_NOFOLLOW) == nil && held.Mode&unix.S_IFMT == unix.S_IFDIR && int(held.Uid) == daemonUID {
			return path, int(held.Uid)
		}
	}
	logPassed(passes, path, fmt.Sprintf("%s that holds no .jj or .git of that user's", kindStanding(stat)))
	return "", 0
}

// madeBeforeThePaneUser is whether stat is of a directory EarlierClone enters: one of the
// daemon's user, not the pane user's, with no setgid bit.
func madeBeforeThePaneUser(stat unix.Stat_t, account Account) bool {
	return stat.Mode&unix.S_IFMT == unix.S_IFDIR && int(stat.Uid) != account.UID && int(stat.Uid) == daemonUID && stat.Mode&unix.S_ISGID == 0
}

// logPassed is the boot's one line for an entry EarlierClone passed without entering it or
// taking it for a clone, to passes: its path and what stood there, or why it could not be read,
// so an operator can look at it and remove it. The path and the error that quotes it are names a
// pane chose, so each is cut to LineKept.
func logPassed(passes *StepLog, path, stood string) {
	passes.Line("legion daemon: the boot passed an entry below the state directory's clones, workspaces and review clones that it does not take for a clone an earlier daemon made; the entry is left where it stands, nothing a symlink there leads to is read, and the boot goes on. Look at it, and remove it if a pane left it (docs/deployment.md, \"Running panes as their own user\")",
		CutAttrs("path", path, "stood", stood)...)
}

// SharedClones is every shared clone below root, `<state_dir>/repos/github.com`, as a deployment
// with a pane user reads them, in path order: each directory two levels below root,
// `<owner>/<repo>`, whose `.git` is a directory. The pane user's helper reads them as that user
// for the boot's credential fix-up, and the daemon for the boot's backfill of the records'
// repositories (internal/daemon).
//
// The pane user writes root and every directory below it, so any name there may be a pane's
// symlink, a file, or a directory that holds no clone. The walk follows no symlink at any step,
// as EarlierClone's does: the directories above root are opened one at a time from the
// filesystem root (rolefile.OpenParent), each directory below it is opened under the descriptor
// of the one above (rolefile.OpenDirectory), and the `.git` is read under the clone's own
// descriptor. Every entry that is no clone — a symlink, or anything but a directory, at an
// owner's name or a clone's, a directory it could not read, and one whose `.git` is missing or is
// no directory — is handed to passed with its path and what stood there, and the walk goes on
// past it, so no such entry stops a boot and nothing a symlink leads to is read. A root the walk
// cannot open as a directory holds no clone: what stands there is PrepareStateDir's to rename
// aside.
//
// It judges neither a name nor an owner: its caller holds each `<owner>/<repo>` to a
// repository's name, and under a pane user every clone is that user's own.
func SharedClones(root string, passed func(path, why string)) []string {
	dir, fd := openRoot(root)
	if dir == nil {
		return nil
	}
	defer dir.Close()
	var clones []string
	eachName(dir, root, passed, func(owner string) {
		ownerPath := filepath.Join(root, owner)
		ownerDir, ownerFD := directoryBelow(fd, owner, ownerPath, passed)
		if ownerDir == nil {
			return
		}
		defer ownerDir.Close()
		eachName(ownerDir, ownerPath, passed, func(repo string) {
			if clone := cloneBelow(ownerFD, repo, filepath.Join(ownerPath, repo), passed); clone != "" {
				clones = append(clones, clone)
			}
		})
	})
	slices.Sort(clones)
	return clones
}

// openRoot opens root as a directory with no symlink followed at any step, answering it with its
// descriptor: the directories above it one at a time from the filesystem root
// (rolefile.OpenParent), and root itself under the descriptor of the one above it
// (rolefile.OpenDirectory). A root that any step cannot open is answered as nil.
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

// eachName hands each every name of dir, a directory opened as path, reading walkBatch names at a
// time; a read that fails is handed to passed and ends the walk of dir.
func eachName(dir *os.File, path string, passed func(path, why string), each func(name string)) {
	for {
		names, err := dir.Readdirnames(walkBatch)
		for _, name := range names {
			each(name)
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				passed(path, err.Error())
			}
			return
		}
	}
}

// directoryBelow opens name, an entry of the directory parent shown as path, where it is a
// directory, read and opened with no symlink followed, and answers it with its descriptor.
// Anything else, and a directory that could not be opened, is handed to passed and answered as
// nil; a name removed since its directory was read is passed with no word.
func directoryBelow(parent int, name, path string, passed func(path, why string)) (*os.File, int) {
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
	fd, err := rolefile.OpenDirectory(parent, name, path)
	if err != nil {
		passed(path, err.Error())
		return nil, -1
	}
	return os.NewFile(uintptr(fd), path), fd
}

// cloneBelow is path, the entry name of the directory parent, where it is a directory whose
// `.git` is a directory, each read with no symlink followed, and "" for anything else, which is
// handed to passed.
func cloneBelow(parent int, name, path string, passed func(path, why string)) string {
	dir, fd := directoryBelow(parent, name, path, passed)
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
