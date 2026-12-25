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
	err = file.Chmod(0o600)
	if err == nil {
		_, err = file.Write(req.Payload)
	}
	return errors.Join(err, file.Close())
}

func applyNoFollow(path string, group int, mode fs.FileMode) error {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return err
	}
	defer rolefile.CloseWalked(parent)
	return applyUnder(parent, name, path, group, mode)
}

func applyUnder(parent int, name, path string, group int, mode fs.FileMode) error {
	fd, err := rolefile.Openat(parent, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	switch {
	case errors.Is(err, unix.ELOOP):
		return symlinkStands(path)
	case errors.Is(err, unix.ENXIO):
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
	if err := unix.Fchown(fd, -1, group); err != nil {
		return fmt.Errorf("give %s to group %d: %w", path, group, err)
	}
	if err := unix.Fchmod(fd, rawMode(mode)); err != nil {
		return fmt.Errorf("set the mode of %s to %04o: %w", path, mode, err)
	}
	return nil
}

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

func OpenRegularNoFollow(path string) (*os.File, error) {
	parent, name, err := openParentNoFollow(path)
	if err != nil {
		return nil, err
	}
	defer rolefile.CloseWalked(parent)
	return rolefile.OpenRegular(parent, name, path, unix.O_RDONLY, 0)
}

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

const makeDirAttempts = 8

var beforeMake func(path string)

func makeAndApplyDirNoFollow(path string, group int, mode fs.FileMode) error {
	return mkdirNoFollow(path, mode, func(parent int, name string, _ bool) error {
		return applyUnder(parent, name, path, group, mode)
	})
}

func makeDirIfMissingNoFollow(path string, group int, mode fs.FileMode) error {
	return mkdirNoFollow(path, mode, func(parent int, name string, made bool) error {
		if !made {
			return nil
		}
		return applyUnder(parent, name, path, group, mode)
	})
}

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

const asideNamesCounted = 8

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

func openParentNoFollow(path string) (int, string, error) {
	parent, name, err := rolefile.OpenParent(path, ancestorOpenFlag)
	if err != nil {
		return -1, "", walkRefusal(err)
	}
	return parent, name, nil
}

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

func symlinkStands(path string) error {
	return fmt.Errorf("%s is a symlink, which the daemon never makes there: it changes and reads nothing through one", path)
}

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
