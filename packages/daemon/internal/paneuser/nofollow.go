package paneuser

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"sync"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

func GitHubLaunchRoot(stateDir string) string {
	return filepath.Join(stateDir, "tmux-github-launches")
}

func GitHubLaunchKeyPath(stateDir, id string) string {
	return filepath.Join(GitHubLaunchRoot(stateDir), id, "key.json")
}

func ValidGitHubEnrollmentID(id string) bool {
	if len(id) != 36 {
		return false
	}
	for i := range len(id) {
		c := id[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			if !(c >= '0' && c <= '9' || c >= 'a' && c <= 'f') {
				return false
			}
		}
	}
	return true
}

// WriteGitHubLaunchKey uses the daemon-created directory for this enrollment.
// It cannot follow a pane's symlink or write over an existing key.
func WriteGitHubLaunchKey(req WriteGitHubLaunchRequest) error {
	if !filepath.IsAbs(req.StateDir) || !ValidGitHubEnrollmentID(req.EnrollmentID) ||
		req.PaneUID != os.Geteuid() || len(req.Payload) == 0 {
		return errors.New("invalid GitHub launch key request")
	}
	path := GitHubLaunchKeyPath(req.StateDir, req.EnrollmentID)
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	var stat unix.Stat_t
	if err := unix.Fstat(parent, &stat); err != nil {
		return err
	}
	if int(stat.Uid) != req.DaemonUID || stat.Mode&0o007 != 0 {
		return errors.New("unsafe GitHub launch key directory")
	}
	fd, err := rolefile.Openat(parent, name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return &fs.PathError{Op: "create", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	// Set the exact permissions before writing, even under a restrictive umask.
	err = file.Chmod(0o600)
	if err == nil {
		_, err = file.Write(req.Payload)
	}
	return errors.Join(err, file.Close())
}

// applyNoFollow is Modes.Apply's one act under a pane user: path's group and mode changed through
// a descriptor of path itself, opened with no symlink followed at any step of the path, and a
// refusal naming the element a symlink stands at.
//
// It follows nothing because the pane user writes some of these directories. `<state_dir>/panes`,
// `claude`, `workspaces` and `repos/github.com` are 02770 of that user's group with no sticky bit
// (Modes.SharedDir), so that user may rename or remove a name the daemon made in one of them and
// put a symlink of its own there; os.Chown and os.Chmod follow a symlink, so the next boot or
// launch through that name would give whatever it points at — the daemon's home, the directory of
// its legion.yaml — to the pane user's group, writable.
//
// The walk starts at the filesystem root and opens one element at a time (openParentNoFollow), so
// every element is proved to be no symlink and not only the last: a pane user that swaps a
// directory above the path reaches the same end as one that swaps the path itself. Under a pane
// user, then, no element of a path the daemon gives a group and a mode may be a symlink, the
// state directory's own ancestors included; an operator whose `state_dir` is reached through one
// gets that element named in the refusal. Without a pane user nothing here runs at all
// (Modes.Apply), so such a deployment is untouched.
//
// openat2 with RESOLVE_NO_SYMLINKS would do the whole walk in one call, and is left alone: it is
// one more path to test on both kernels this runs on (gVisor in the pods, a real kernel where the
// live proof runs), and answers ENOSYS on the older of them, which would need this walk anyway.
func applyNoFollow(path string, group int, mode fs.FileMode) error {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	return applyUnder(parent, name, path, group, mode)
}

// applyUnder is applyNoFollow's two changes, made through a descriptor of name opened under
// parent, the directory the walk opened, path being name as the refusals print it. It is apart
// from the walk for the makers of a directory under a directory the pane user writes
// (makeAndApplyDirNoFollow, makeDirIfMissingNoFollow, makeDirNoFollow), which have that
// descriptor open already and must not resolve the path a second time: they make the directory
// under the descriptor and give it its group and mode here, so nothing a pane put at the name in
// between is opened.
//
// Every path changed here is a directory of the state directory's layout, or the worker stream's
// socket, which no open takes and which is changed by its name instead (applySocketNoFollow). So
// the open's own descriptor is asked what it is (fstat) and anything else is refused, its group
// and its mode untouched: a pane user that wins the race between a look at a name and this open
// — between a maker's mkdir and its apply, on a host whose fs.protected_hardlinks is off — can
// leave a hard link to a file the daemon owns at the name, which is that file under a second
// name, and a chown and a chmod through this descriptor would give that file the directory's
// group and a mode every pane writes.
func applyUnder(parent int, name, path string, group int, mode fs.FileMode) error {
	fd, err := rolefile.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ELOOP):
		return symlinkStands(path)
	case errors.Is(err, unix.ENXIO):
		// What open answers for a socket, which no flag opens: the worker stream's own
		// (internal/stream's Listen), changed by its name under the descriptor of the directory
		// the walk opened instead.
		return applySocketNoFollow(parent, name, path, group, mode)
	case err != nil:
		return &fs.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { _ = unix.Close(fd) }()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return &fs.PathError{Op: "fstat", Path: path, Err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		return fmt.Errorf("%s is a %s, where the daemon makes a directory of its own: it changes neither the group nor the mode of one", path, kindStanding(stat))
	}
	// The group first, because a chown can clear the setgid bit a chmod has just set, and the
	// mode after it, which is also the order that never widens a path before it belongs to the
	// group.
	if err := unix.Fchown(fd, -1, group); err != nil {
		return fmt.Errorf("give %s to group %d: %w", path, group, err)
	}
	if err := unix.Fchmod(fd, rawMode(mode)); err != nil {
		return fmt.Errorf("set the mode of %s to %04o: %w", path, mode, err)
	}
	return nil
}

// applySocketNoFollow gives the socket name, under the open directory parent, the group and the
// mode, path being name as the refusals print it. A unix socket is the one path here that cannot
// be opened — open answers ENXIO whatever the flags — so there is no descriptor of it to change
// through, and the two changes are made by name under the descriptor of the directory the walk
// opened: an fstatat that follows no link proves the name is a socket, fchownat with
// AT_SYMLINK_NOFOLLOW changes the group of the name itself and never of what a link there would
// point at, and the mode follows the same way where the kernel has fchmodat2 (Linux 6.6), which
// is what x/sys/unix's Fchmodat asks for a flag it is given.
//
// Where it has none — the pods' gVisor, measured answering EOPNOTSUPP through that fallback,
// where open of the socket itself answers ENXIO and fchownat takes the flag — the mode is set by
// the same name with no flag, which is Linux's own fchmodat and follows a link. Nothing can come
// between the check and the change there: the socket stands in the daemon's own `<state_dir>`,
// which is 0710 (Modes.Root) and which the pane user may pass through and not write, so no name
// in it is that user's to swap, and the directory it is changed under is the one this walk
// opened and not a path resolved again.
func applySocketNoFollow(parent int, name, path string, group int, mode fs.FileMode) error {
	var stat unix.Stat_t
	if err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFSOCK {
		return fmt.Errorf("%s cannot be opened and is no socket, so it takes neither group nor mode", path)
	}
	if err := unix.Fchownat(parent, name, -1, group, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return fmt.Errorf("give %s to group %d: %w", path, group, err)
	}
	err := unix.Fchmodat(parent, name, rawMode(mode), unix.AT_SYMLINK_NOFOLLOW)
	if errors.Is(err, unix.EOPNOTSUPP) || errors.Is(err, unix.ENOSYS) {
		err = unix.Fchmodat(parent, name, rawMode(mode), 0)
	}
	if err != nil {
		return fmt.Errorf("set the mode of %s to %04o: %w", path, mode, err)
	}
	return nil
}

// OpenRegularNoFollow opens path for reading, following no symlink at any step of it and taking
// nothing that is not a regular file: every directory above path is opened one at a time from
// the filesystem root (openParentNoFollow), which refuses a symlink naming the element it stands
// at, and path itself is opened under that directory's descriptor, which refuses a symlink there
// and anything but a regular file in rolefile.OpenRegular's words and waits on nothing.
//
// It is exported for the tmux runtime's carry of a session this daemon's own panes recorded
// before the deployment named a pane user, which the daemon reads as itself and hands to the
// pane user: a symlink anywhere in that path — in a directory the pane user writes, or at a name
// it swapped — would have the daemon read and hand over whatever the link names instead.
func OpenRegularNoFollow(path string) (*os.File, error) {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer rolefile.CloseWalked(parent)
	return rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
}

// ShareTheDaemonsTree gives the pane user's group what this daemon's own user left at root and
// below it, so that a pane reads and writes it as it does what it made itself: each directory the
// daemon owns takes the group and SharedDir, and each regular file it owns with one link the
// group and SharedFile. It is how a launch under a pane user hands over what the same claim's
// panes wrote as the daemon's own user before the deployment named one — a Claude Code claim's
// transcripts and the directories above them, which that pane's search for its session reads and
// its Claude Code appends to (tmux's shareClaudeSessions). Without a pane user it does nothing.
//
// Nothing is followed and nothing is waited on, as Apply follows and waits on nothing: root is
// reached by the walk every apply makes (openParentNoFollow), each entry below it is opened under
// its directory's descriptor with O_NOFOLLOW and O_NONBLOCK, and what it is, its owner and its
// links are read off that descriptor, through which the group and the mode are then changed. A
// symlink, a socket, a fifo or a device is passed over, and so is an entry this daemon may not
// open, and anything another user owns, whose group and mode the daemon may not change and which
// that user reaches already: a directory of the pane user's is not walked either. A file with a
// second link is passed over too: it is a file of the daemon's under a second name, which a pane
// can make in a directory it writes on a host whose fs.protected_hardlinks is off. A root that is
// not there is nothing to share. The pane user writes the directories this is given, and could
// rename into them any entry of a directory it writes, but the daemon keeps no key of its own in
// any directory that user writes.
func (m Modes) ShareTheDaemonsTree(root string) error {
	if !m.paneUser {
		return nil
	}
	parent, name, err := openParentNoFollow(root)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	return shareUnder(parent, name, root, os.Getuid(), m.group, rawMode(m.SharedDir()), rawMode(m.SharedFile()))
}

// shareUnder is ShareTheDaemonsTree's walk of name under the open directory parent, path being
// name as its errors print it: owner is the daemon's uid, and group, dir and file what each of its
// directories and files is given.
func shareUnder(parent int, name, path string, owner, group int, dir, file uint32) error {
	fd, err := rolefile.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ELOOP), errors.Is(err, unix.ENXIO), errors.Is(err, fs.ErrNotExist), errors.Is(err, fs.ErrPermission):
		return nil
	case err != nil:
		return &fs.PathError{Op: "open", Path: path, Err: err}
	}
	opened := os.NewFile(uintptr(fd), path)
	defer opened.Close()
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		return &fs.PathError{Op: "fstat", Path: path, Err: err}
	}
	if int(stat.Uid) != owner {
		return nil
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		if stat.Nlink != 1 {
			return nil
		}
		return shareThrough(fd, path, stat, group, file)
	case unix.S_IFDIR:
		if err := shareThrough(fd, path, stat, group, dir); err != nil {
			return err
		}
		for {
			const batch = 1024
			names, err := opened.Readdirnames(batch)
			for _, entry := range names {
				if err := shareUnder(fd, entry, filepath.Join(path, entry), owner, group, dir, file); err != nil {
					return err
				}
			}
			if errors.Is(err, io.EOF) || (err == nil && len(names) < batch) {
				return nil
			}
			if err != nil {
				return &fs.PathError{Op: "readdirnames", Path: path, Err: err}
			}
		}
	}
	return nil
}

// shareThrough gives what the descriptor fd opened, path as its errors print it and stat what
// fstat read of it, the group and mode, where it does not stand at both already: the group first,
// because a chown can clear the setgid bit a chmod has just set (applyUnder).
func shareThrough(fd int, path string, stat unix.Stat_t, group int, mode uint32) error {
	if int(stat.Gid) == group && uint32(stat.Mode)&0o7777 == mode {
		return nil
	}
	if err := unix.Fchown(fd, -1, group); err != nil {
		return fmt.Errorf("give %s to group %d: %w", path, group, err)
	}
	if err := unix.Fchmod(fd, mode); err != nil {
		return fmt.Errorf("set the mode of %s to %04o: %w", path, mode, err)
	}
	return nil
}

// replaceNoFollow is Modes.WriteFile's write under a pane user: the directory above path
// opened one element at a time from the filesystem root (openParentNoFollow), the temporary file
// created under that descriptor, filled and given its group and mode by write through the open
// file, and renamed over path's last name under the same descriptor. Nothing here resolves the
// path again, so what lands is the daemon's own file under the directory the walk proved and
// nowhere else, and a symlink at any element is refused in words naming that element. held is
// held from the temporary file's open to its close (fill).
//
// It follows nothing for the reason applyNoFollow changes nothing through a path: the pane user
// writes `<state_dir>/claude`, `claude/<claim>` and `panes` (Modes.SharedDir), so it may rename
// away a name the daemon made there and put a symlink of its own in its place between two
// launches. The temporary file is made with O_CREAT|O_EXCL|O_NOFOLLOW, which makes a new name
// and opens nothing a name already there leads to, and is unlinked by that name under the same
// descriptor when any step fails, its own failure dropped as the replacement drops it.
func replaceNoFollow(path string, held sync.Locker, write func(*os.File) error) error {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	temporary := temporaryName(name)
	shown := filepath.Join(filepath.Dir(path), temporary)
	made, err := fill(held, func() (*os.File, error) {
		fd, err := rolefile.Openat(parent, temporary, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
		if err != nil {
			return nil, &fs.PathError{Op: "open", Path: shown, Err: err}
		}
		return os.NewFile(uintptr(fd), shown), nil
	}, write)
	if !made {
		return err
	}
	if err == nil {
		err = renameNoFollow(parent, temporary, name, shown, path)
	}
	if err != nil {
		_ = rolefile.Unlinkat(parent, temporary, 0)
		return err
	}
	return nil
}

// renameNoFollow renames the temporary file onto name, both under the descriptor of the
// directory the walk opened, path being name as the refusals print it. A symlink at name is
// refused rather than replaced, as Modes.Apply refuses one: the daemon makes no symlink there,
// so one standing where it is about to write is a pane user's own (symlinkStands), and an
// operator is told which name that is.
//
// The look is the word and the renameat is the guarantee. A pane user that puts its symlink
// there after the fstatat wins nothing: a rename replaces the link itself and never writes
// through it, so what the link names is untouched whichever way the race goes, and the refusal
// is what makes the daemon say so rather than quietly take the name back.
func renameNoFollow(parent int, temporary, name, shown, path string) error {
	var stat unix.Stat_t
	switch err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil && stat.Mode&unix.S_IFMT == unix.S_IFLNK:
		return symlinkStands(path)
	case err != nil && !errors.Is(err, unix.ENOENT):
		return &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	if err := unix.Renameat(parent, temporary, parent, name); err != nil {
		return &os.LinkError{Op: "rename", Old: shown, New: path, Err: err}
	}
	return nil
}

// makeDirNoFollow makes path, one directory of the state directory's layout that stands inside a
// directory the pane user writes, and gives it group and mode through a descriptor of the
// directory itself. It is the boot's maker of `panes/credentials` and `repos/github.com`
// (PrepareStateDir): those stand in directories that are 02770 of the pane user's group with no
// sticky bit (Modes.SharedDir), so that user may rename away the name the daemon made and put an
// entry of its own there.
//
// What stands at the name is read under the open parent with no symlink followed. A directory
// owner owns is the daemon's own from an earlier boot and stays where it is, taking its group and
// its mode. Anything else — a symlink, a file, a directory of another owner — is a pane's own and
// is renamed aside in the same directory (renameAsideNoFollow), after which the daemon's own
// directory is made under the same descriptor; renamed is told the path each entry was renamed to
// and what it was, for the boot's one log line of each. Nothing a pane left is deleted, read or
// written through: a rename moves the entry itself, so a symlink keeps pointing where it did,
// with the mode, the group and the contents of what it names untouched.
//
// Nothing resolves the path a second time: the stat, the rename, the mkdir and the two changes
// all act on a name under the descriptor the walk opened. A pane can still swap the name between
// two of them: a loop of the pane user's that puts an entry back at the name the moment the last
// one was renamed aside has the mkdir answer EEXIST, and one that swaps the daemon's new
// directory for an entry of its own has the open its group and mode are given through refuse
// what it finds. Such a loop outlives a daemon's restart and can try at every boot, so a pane
// that wins one attempt wins only that attempt: the whole make is tried again from the look at
// the name, which renames aside the entry put back in its turn, up to makeDirAttempts times.
// The error, once they are spent, is the last attempt's, which the boot logs and goes on without
// the directory (PrepareStateDir).
func makeDirNoFollow(path string, owner, group int, mode fs.FileMode, renamed func(aside, stood string)) error {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	var last error
	for range makeDirAttempts {
		if last = makeDirOnce(parent, name, path, owner, group, mode, renamed); last == nil {
			return nil
		}
	}
	return fmt.Errorf("each of %d attempts to make %s failed, the last with: %w", makeDirAttempts, path, last)
}

// makeDirOnce is one attempt of makeDirNoFollow's, under the open directory parent: the look at
// name, the rename aside of a pane's entry there, the mkdir and the two changes.
func makeDirOnce(parent int, name, path string, owner, group int, mode fs.FileMode, renamed func(aside, stood string)) error {
	var stat unix.Stat_t
	switch err := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil && stat.Mode&unix.S_IFMT == unix.S_IFDIR && int(stat.Uid) == owner:
		return applyUnder(parent, name, path, group, mode)
	case err == nil:
		aside, err := renameAsideNoFollow(parent, name, path)
		if err != nil {
			return err
		}
		renamed(aside, kindStanding(stat))
	case !errors.Is(err, unix.ENOENT):
		return &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	if beforeMake != nil {
		beforeMake(path)
	}
	if err := unix.Mkdirat(parent, name, rawMode(mode)); err != nil {
		return &fs.PathError{Op: "mkdir", Path: path, Err: err}
	}
	return applyUnder(parent, name, path, group, mode)
}

// makeDirAttempts is how many times makeDirNoFollow tries to make its directory before it gives
// up: eight. An attempt costs a few calls under one open descriptor and, where a pane put an entry
// back, one rename aside and one log line, so the bound is also the most lines one directory adds
// to a boot's log, with the one that says the boot went on without it. A pane's loop leaves the
// directory unmade only by winning the window of every one of the eight in a row, and the boot
// then goes on regardless: what needs the directory fails when it runs, naming it.
const makeDirAttempts = 8

// beforeMake is nil but in a test, which puts an entry back at the name in the window a pane's
// loop wins: after the look at the name and the rename aside of what stood there, and before the
// mkdir. It is the race such a loop runs at every boot, made at one fixed point rather than by
// racing a loop of the test's own.
var beforeMake func(path string)

// makeAndApplyDirNoFollow is Modes.MakeDir's one act under a pane user: path made where nothing
// stands there (mkdirNoFollow), and given its group and mode through a descriptor of the
// directory itself (applyUnder) whether the mkdir made it or it stood already, which is how a
// writer brings a directory an earlier run left at another mode to the one a pane reads it by.
func makeAndApplyDirNoFollow(path string, group int, mode fs.FileMode) error {
	return mkdirNoFollow(path, mode, func(parent int, name string, _ bool) error {
		return applyUnder(parent, name, path, group, mode)
	})
}

// makeDirIfMissingNoFollow is Modes.MakeDirIfMissing's one act under a pane user: path made
// where nothing stands there (mkdirNoFollow), and given its group and mode through a descriptor
// of the directory itself (applyUnder) only where the mkdir made it. A directory already there is
// left exactly as it is, taking neither its group nor its mode: the layout above a clone
// (internal/daemon's ensureLayout), which the workspace helper makes its own directories under as
// the pane user, is no maker's to take over.
func makeDirIfMissingNoFollow(path string, group int, mode fs.FileMode) error {
	return mkdirNoFollow(path, mode, func(parent int, name string, made bool) error {
		if !made {
			return nil
		}
		return applyUnder(parent, name, path, group, mode)
	})
}

// mkdirNoFollow is the walk both makers of a directory a pane uses share under a pane user: path
// made under a descriptor of the directory above it, opened following no symlink at any step of
// the path (openParentNoFollow), and that descriptor, path's last name and whether the mkdir made
// the directory, which a name already there (EEXIST) says it did not, handed to then, which
// changes what it decides to under the descriptor. The descriptor is closed once then returns.
//
// Nothing resolves the path a second time, and nothing above it is made: the mkdir and what then
// changes act on a name under the descriptor the walk opened, so a directory the daemon makes in
// one the pane user writes — the layout above a clone or a workspace, the
// claim's own Claude Code directory — lands there and nowhere a symlink that user put at an
// element leads. The mkdir is given the mode the directory keeps, which the process umask narrows
// and the chmod that follows restores, so a directory a pane reads is owner-only for no part of
// its making under the umask a daemon runs with.
func mkdirNoFollow(path string, mode fs.FileMode, then func(parent int, name string, made bool) error) error {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	made := true
	if err := unix.Mkdirat(parent, name, rawMode(mode)); err != nil {
		if !errors.Is(err, unix.EEXIST) {
			return &fs.PathError{Op: "mkdir", Path: path, Err: err}
		}
		made = false
	}
	return then(parent, name, made)
}

// renameAsideNoFollow renames name, under the directory descriptor parent, to
// `<name>.pane-<UTC time>` in that same directory, and answers the path it now stands at, path
// being name as the boot prints it. The entry itself moves: a symlink still points where it did
// and a directory still holds what it held, so an operator reading the boot's log finds what a
// pane left exactly as it left it.
//
// The name is taken only where it is free (rolefile.RenameNoReplace). The pane user writes this
// directory and could put an entry of its own at the aside name, and a pane must not be able to
// stop a boot, so a taken name is tried again with a counter and the last attempt ends in the
// random text crypto/rand makes, which no pane can have made first — the way a replacement names
// its own temporary file (temporaryName). Where the rename proves the name free by a stat first
// (rolefile.RenameUnlessThere), the window between the stat and the rename is a pane user's to
// win, and what it wins is an entry of its own at the aside name replaced by another of its own.
// Nothing of the daemon's stands at that name — the daemon makes it here and nowhere else — and
// the boot goes on either way.
func renameAsideNoFollow(parent int, name, path string) (string, error) {
	stamp := time.Now().UTC().Format("20060102T150405Z")
	for attempt := 1; ; attempt++ {
		aside := name + ".pane-" + stamp
		switch {
		case attempt > asideNamesCounted:
			aside += "." + rand.Text()
		case attempt > 1:
			aside += "." + strconv.Itoa(attempt)
		}
		shown := filepath.Join(filepath.Dir(path), aside)
		err := rolefile.RenameNoReplace(parent, name, aside)
		if errors.Is(err, unix.EEXIST) && attempt <= asideNamesCounted {
			continue
		}
		if err != nil {
			return "", &os.LinkError{Op: "rename", Old: path, New: shown, Err: err}
		}
		return shown, nil
	}
}

// asideNamesCounted is how many `<name>.pane-<UTC time>` names a rename aside tries before it
// takes one that ends in random text: the stamp alone, then the stamp and a counter. A second
// name is needed only where two entries were renamed aside at the same name within one second,
// which is a pane making them, so the count is small and the random name ends it.
const asideNamesCounted = 8

// kindStanding names what a pane left at a name, in the words rolefile.Kind prints, for the
// boot's one log line; a directory is named with the uid that owns it, which is what makes it
// another owner's and not the daemon's.
func kindStanding(stat unix.Stat_t) string {
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return fmt.Sprintf("%s of uid %d", rolefile.Kind(fs.ModeDir), stat.Uid)
	case unix.S_IFLNK:
		return rolefile.Kind(fs.ModeSymlink)
	case unix.S_IFREG:
		return rolefile.Kind(0)
	case unix.S_IFIFO:
		return rolefile.Kind(fs.ModeNamedPipe)
	case unix.S_IFSOCK:
		return rolefile.Kind(fs.ModeSocket)
	case unix.S_IFCHR, unix.S_IFBLK:
		return rolefile.Kind(fs.ModeDevice)
	}
	return rolefile.Kind(fs.ModeIrregular)
}

// openParentNoFollow opens the directory above path, one element at a time from the filesystem
// root, and answers that descriptor with path's last element, the name its caller acts on under
// it (rolefile.OpenParent, which every walk of this tree that follows no symlink shares). The
// descriptor is closed with rolefile.CloseWalked, which leaves the unix.AT_FDCWD a path of one
// element answers alone.
//
// Each directory above the last element is opened with ancestorOpenFlag, which asks no
// permission on it where the platform has O_PATH, so the walk needs no more of the daemon than
// os.Chown and os.Chmod needed: those resolved a path through every directory above it with
// search permission (x) and read permission on none, and a deployment whose state directory
// stands below a directory the daemon's user may pass through and not read — a 0711 /home of
// another owner — boots. A walk that opened each of those for reading would refuse such a boot
// under a pane user, which is a regression and not a defect closed
// (TestApplyPassesThroughADirectoryItMayNotRead). The last element is opened for reading by the
// caller instead, since fchown and fchmod answer EBADF on an O_PATH descriptor (applyUnder); the
// daemon owns that one and made it.
//
// The refusals are this package's own words: a symlink at an element is one the daemon never
// makes there (symlinkStands), and a socket is no directory of the state directory's layout.
func openParentNoFollow(path string) (int, string, error) {
	parent, name, err := rolefile.OpenParent(path, ancestorOpenFlag)
	if err != nil {
		return -1, "", walkRefusal(err)
	}
	return parent, name, nil
}

// walkRefusal is the walk's refusal in this package's words, which say what the daemon never
// makes where it is about to act: a symlink at an element, which it never makes in its state
// directory's layout (symlinkStands), and a socket, which no directory of that layout is. Every
// other failure is the walk's own, naming the element it stands at.
func walkRefusal(err error) error {
	var at *fs.PathError
	if !errors.As(err, &at) {
		return err
	}
	switch {
	case errors.Is(at.Err, unix.ELOOP):
		return symlinkStands(at.Path)
	case errors.Is(at.Err, unix.ENXIO):
		return fmt.Errorf("%s is a socket, and no directory of the state directory's layout", at.Path)
	}
	return err
}

// symlinkStands refuses a path a symlink stands at. The daemon makes no symlink anywhere in its
// state directory's layout, nor in the sessions directories its own panes kept, so one where it
// is about to change an owner or a mode, or to read a session it carries, is a pane user's own,
// pointing at whatever that user chose, and nothing of what it points at is changed or read.
func symlinkStands(path string) error {
	return fmt.Errorf("%s is a symlink, which the daemon never makes there: it changes and reads nothing through one", path)
}

// rawMode is mode as fchmod takes it: the nine permission bits with the three above them, which
// fs.FileMode spells in bits of its own rather than in 0o7000.
func rawMode(mode fs.FileMode) uint32 {
	raw := uint32(mode.Perm())
	if mode&fs.ModeSetuid != 0 {
		raw |= unix.S_ISUID
	}
	if mode&fs.ModeSetgid != 0 {
		raw |= unix.S_ISGID
	}
	if mode&fs.ModeSticky != 0 {
		raw |= unix.S_ISVTX
	}
	return raw
}
