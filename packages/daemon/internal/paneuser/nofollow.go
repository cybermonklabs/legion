package paneuser

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// applyNoFollow is Modes.Apply's one act under a pane user: path's group and mode changed through
// a descriptor of path itself, opened with no symlink followed at any step of the path, and a
// refusal naming the element a symlink stands at.
//
// It follows nothing because the pane user writes some of these directories. `<state_dir>/panes`,
// `claude`, `workspaces` and `repos/github.com` are 02770 of that user's group with no sticky bit
// (Modes.SharedDir), so that user may rename or remove a name the daemon made in one of them and
// put a symlink of its own there; os.Chown and os.Chmod follow a symlink, so the next boot or
// launch through that name would give whatever it points at — the daemon's home, the directory of
// its legion.yaml — to the pane user's group, writable (dispatch://INFRA-3930 R4, the defect the
// tester found at af60ed85).
//
// The walk starts at the filesystem root and opens one element at a time (openDirNoFollow), so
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
	defer closeWalked(parent)
	return applyUnder(parent, name, path, group, mode)
}

// applyUnder is applyNoFollow's two changes, made through a descriptor of name opened under
// parent, the directory the walk opened, path being name as the refusals print it. It is apart
// from the walk for the boot's maker of a directory under a directory the pane user writes
// (makeDirNoFollow), which has that descriptor open already and must not resolve the path a
// second time: it makes the directory under the descriptor and gives it its group and mode here,
// so nothing a pane put at the name in between is opened.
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
// Where it has none — the pods' gVisor, measured in 2026-12 answering EOPNOTSUPP through that
// fallback, where open of the socket itself answers ENXIO and fchownat takes the flag — the mode
// is set by the same name with no flag, which is Linux's own fchmodat and follows a link. Nothing
// can come between the check and the change there: the socket stands in the daemon's own
// `<state_dir>`, which is 0710 (Modes.Root) and which the pane user may pass through and not
// write, so no name in it is that user's to swap, and the directory it is changed under is the
// one this walk opened and not a path resolved again.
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
// before the deployment named a pane user (D16 of the plan of dispatch://INFRA-3930), which the
// daemon reads as itself and hands to the pane user: a symlink anywhere in that path — in a
// directory the pane user writes, or at a name it swapped — would have the daemon read and hand
// over whatever the link names instead.
func OpenRegularNoFollow(path string) (*os.File, error) {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer closeWalked(parent)
	return rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
}

// replaceNoFollow is Modes.ReplaceFile's write under a pane user: the directory above path
// opened one element at a time from the filesystem root (openParentNoFollow), the temporary file
// created under that descriptor, filled and given its group and mode by write through the open
// file, and renamed over path's last name under the same descriptor. Nothing here resolves the
// path again, so what lands is the daemon's own file under the directory the walk proved and
// nowhere else, and a symlink at any element is refused in words naming that element.
//
// It follows nothing for the reason applyNoFollow changes nothing through a path: the pane user
// writes `<state_dir>/claude`, `claude/<claim>` and `panes` (Modes.SharedDir), so it may rename
// away a name the daemon made there and put a symlink of its own in its place between two
// launches. The temporary file is made with O_CREAT|O_EXCL|O_NOFOLLOW, which makes a new name
// and opens nothing a name already there leads to, and is unlinked by that name under the same
// descriptor when any step fails, its own failure dropped as Modes.ReplaceFile drops it.
func replaceNoFollow(path string, write func(*os.File) error) error {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return err
	}
	defer closeWalked(parent)
	temporary := temporaryName(name)
	shown := filepath.Join(filepath.Dir(path), temporary)
	fd, err := rolefile.Openat(parent, temporary, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return &fs.PathError{Op: "open", Path: shown, Err: err}
	}
	file := os.NewFile(uintptr(fd), shown)
	err = write(file)
	if closeErr := file.Close(); err == nil {
		err = closeErr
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
// directory is made under the same descriptor; the path it was renamed to and what it was are
// answered for the boot's one log line, and are empty where nothing was renamed. A pane cannot
// stop a boot this way, and nothing it left is deleted, read or written through: a rename moves
// the entry itself, so a symlink keeps pointing where it did, with the mode, the group and the
// contents of what it names untouched (dispatch://INFRA-3930 R4).
//
// Nothing resolves the path a second time: the stat, the rename, the mkdir and the two changes
// all act on a name under the descriptor the walk opened. A pane that swaps the name between any
// two of them wins nothing — the rename moves whatever is there, and a mkdir that meets a name
// again answers EEXIST, which is the boot's error, rather than take a name the daemon did not
// make.
func makeDirNoFollow(path string, owner, group int, mode fs.FileMode) (aside, stood string, err error) {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return "", "", err
	}
	defer closeWalked(parent)
	var stat unix.Stat_t
	switch statErr := unix.Fstatat(parent, name, &stat, unix.AT_SYMLINK_NOFOLLOW); {
	case statErr == nil && stat.Mode&unix.S_IFMT == unix.S_IFDIR && int(stat.Uid) == owner:
		return "", "", applyUnder(parent, name, path, group, mode)
	case statErr == nil:
		stood = kindStanding(stat)
		if aside, err = renameAsideNoFollow(parent, name, path); err != nil {
			return "", "", err
		}
	case !errors.Is(statErr, unix.ENOENT):
		return "", "", &fs.PathError{Op: "stat", Path: path, Err: statErr}
	}
	if err := unix.Mkdirat(parent, name, 0o700); err != nil {
		return "", "", &fs.PathError{Op: "mkdir", Path: path, Err: err}
	}
	if err := applyUnder(parent, name, path, group, mode); err != nil {
		return "", "", err
	}
	return aside, stood, nil
}

// renameAsideNoFollow renames name, under the directory descriptor parent, to
// `<name>.pane-<UTC time>` in that same directory, and answers the path it now stands at, path
// being name as the boot prints it. The entry itself moves: a symlink still points where it did
// and a directory still holds what it held, so an operator reading the boot's log finds what a
// pane left exactly as it left it.
//
// The name is taken only where it is free (renameNoReplace). The pane user writes this directory
// and could put an entry of its own at the aside name, and a pane must not be able to stop a
// boot, so a taken name is tried again with a counter and the last attempt ends in the random
// text crypto/rand makes, which no pane can have made first — the way a replacement names its
// own temporary file (temporaryName).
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
		err := renameNoReplace(parent, name, aside)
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

// renameUnlessThere renames from to to, both under the directory descriptor parent, where
// nothing stands at to, and answers EEXIST where something does, as RENAME_NOREPLACE answers it:
// it is renameNoReplace on a kernel that has no such flag, the stat following no link.
//
// The window between the stat and the rename is a pane user's to win, and what it wins is an
// entry of its own at the aside name replaced by another of its own. Nothing of the daemon's
// stands at that name — the daemon makes it here and nowhere else — and the boot goes on either
// way.
func renameUnlessThere(parent int, from, to string) error {
	var stat unix.Stat_t
	switch err := unix.Fstatat(parent, to, &stat, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		return unix.EEXIST
	case !errors.Is(err, unix.ENOENT):
		return err
	}
	return unix.Renameat(parent, from, parent, to)
}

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
// root — or from where the process stands, for a relative path, which is then its caller's own
// directory and none of a pane user's — and answers that descriptor with path's last element, the
// name its caller acts on under it. Every element is opened as openDirNoFollow opens one, so a
// symlink anywhere above the last element is refused, naming the element it stands at and not the
// whole path. The answer for a path of one element is unix.AT_FDCWD, which is no descriptor and is
// not closed (closeWalked).
func openParentNoFollow(path string) (int, string, error) {
	cleaned := filepath.Clean(path)
	dir, name := filepath.Split(cleaned)
	if name == "" {
		return -1, "", fmt.Errorf("%s is the filesystem root, and no path the daemon acts on", path)
	}
	parent, walked := unix.AT_FDCWD, "."
	if filepath.IsAbs(cleaned) {
		fd, err := openDirNoFollow(unix.AT_FDCWD, "/", "/")
		if err != nil {
			return -1, "", err
		}
		parent, walked = fd, "/"
	}
	for _, element := range strings.Split(strings.Trim(dir, "/"), "/") {
		if element == "" {
			continue
		}
		walked = filepath.Join(walked, element)
		fd, err := openDirNoFollow(parent, element, walked)
		closeWalked(parent)
		if err != nil {
			return -1, "", err
		}
		parent = fd
	}
	return parent, name, nil
}

// openDirNoFollow is a descriptor of the directory name under the directory dirfd (unix.AT_FDCWD
// for a path), shown being name as the refusals print it, for a walk that opens the directories
// above a path and acts on none of them: a symlink at name is refused in words rather than
// followed, and anything else there that is no directory is refused by what its descriptor is,
// without a wait on a fifo or a device (O_NONBLOCK, O_NOCTTY).
//
// It asks for no permission on the directory it opens (ancestorOpenFlag, O_PATH on Linux), and so
// needs no more of the daemon than os.Chown and os.Chmod needed: those resolved a path through
// every directory above it with search permission (x) and read permission on none, and a
// deployment whose state directory stands below a directory the daemon's user may pass through
// and not read — a 0711 /home of another owner — boots. A walk that opened each of those for
// reading would refuse such a boot under a pane user, which is a regression and not a defect
// closed (TestApplyPassesThroughADirectoryItMayNotRead). The last element of the path is opened
// for reading instead, since fchown and fchmod answer EBADF on an O_PATH descriptor
// (applyNoFollow); the daemon owns that one and made it.
//
// Measured here on 2026-12-01, under the gVisor this tree's pods run (4.19.0-gvisor): an O_PATH
// open of a directory, of "/", and of one whose mode is 0100 all succeed, an O_PATH descriptor
// serves as the dirfd of the next openat and answers fstat, and O_PATH with O_NOFOLLOW at a
// symlink opens the symlink itself — fstat says S_IFLNK and an openat through it answers ENOTDIR
// — rather than following it. So the kind is read off the descriptor (fstat) and a symlink
// refused by that, which holds whether the open gave the link (O_PATH) or answered ELOOP
// (O_NOFOLLOW without it, on a platform that has no O_PATH). O_DIRECTORY is asked for on neither,
// for the measured reason rolefile.OpenDirectory gives: gVisor has releases that follow a link at
// name when O_DIRECTORY and O_NOFOLLOW are both set.
func openDirNoFollow(dirfd int, name, shown string) (int, error) {
	fd, err := rolefile.Openat(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC|ancestorOpenFlag, 0)
	switch {
	case errors.Is(err, unix.ELOOP):
		return -1, symlinkStands(shown)
	case errors.Is(err, unix.ENXIO):
		return -1, fmt.Errorf("%s is a socket, and no directory of the state directory's layout", shown)
	case err != nil:
		return -1, &fs.PathError{Op: "open", Path: shown, Err: err}
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return -1, &fs.PathError{Op: "fstat", Path: shown, Err: err}
	}
	if stat.Mode&unix.S_IFMT == unix.S_IFLNK {
		_ = unix.Close(fd)
		return -1, symlinkStands(shown)
	}
	if stat.Mode&unix.S_IFMT != unix.S_IFDIR {
		_ = unix.Close(fd)
		return -1, &fs.PathError{Op: "open", Path: shown, Err: unix.ENOTDIR}
	}
	return fd, nil
}

// symlinkStands refuses a path a symlink stands at. The daemon makes no symlink anywhere in its
// state directory's layout, nor in the sessions directories its own panes kept, so one where it
// is about to change an owner or a mode, or to read a session it carries, is a pane user's own,
// pointing at whatever that user chose, and nothing of what it points at is changed or read.
func symlinkStands(path string) error {
	return fmt.Errorf("%s is a symlink, which the daemon never makes there: it changes and reads nothing through one", path)
}

// closeWalked closes a descriptor the walk opened, and leaves unix.AT_FDCWD, which is no
// descriptor of its own, alone.
func closeWalked(fd int) {
	if fd != unix.AT_FDCWD {
		_ = unix.Close(fd)
	}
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
