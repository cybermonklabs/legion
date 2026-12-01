package paneuser

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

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
