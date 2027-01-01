package rolefile

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"golang.org/x/sys/unix"
)

func Read(path string, limit int) ([]byte, error) {
	file, err := OpenRegular(unix.AT_FDCWD, path, path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return ReadBounded(file, path, limit)
}

func OpenRegular(dirfd int, name, path string, flag int, perm uint32) (*os.File, error) {
	fd, err := Openat(dirfd, name, flag|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, perm)
	switch {
	case errors.Is(err, unix.ELOOP):
		return nil, fmt.Errorf("%s is a symlink", path)
	case errors.Is(err, unix.ENXIO):
		return nil, fmt.Errorf("%s is a %s", path, kindAt(dirfd, name))
	case errors.Is(err, unix.EISDIR):
		return nil, fmt.Errorf("%s is a directory", path)
	case err != nil:
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	file := os.NewFile(uintptr(fd), path)
	info, err := file.Stat()
	if err != nil {
		_ = file.Close()
		return nil, err
	}
	if !info.Mode().IsRegular() {
		_ = file.Close()
		return nil, fmt.Errorf("%s is a %s", path, Kind(info.Mode()))
	}
	return file, nil
}

func ReadBounded(file *os.File, path string, limit int) ([]byte, error) {
	body, err := io.ReadAll(io.LimitReader(file, int64(limit)+1))
	if err != nil {
		return nil, err
	}
	if len(body) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", path, limit)
	}
	return body, nil
}

func Openat(dirfd int, name string, flag int, perm uint32) (int, error) {
	for {
		fd, err := unix.Openat(dirfd, name, flag, perm)
		if !errors.Is(err, unix.EINTR) {
			return fd, err
		}
	}
}

func Unlinkat(dirfd int, name string, flags int) error {
	for {
		err := unix.Unlinkat(dirfd, name, flags)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

func Mkdirat(dirfd int, name string, perm uint32) error {
	for {
		err := unix.Mkdirat(dirfd, name, perm)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}

var directoryOpen = Openat

func OpenDirectory(dirfd int, name, path string) (int, error) {
	fd, op, err := openDirectory(dirfd, name, 0)
	switch {
	case err == nil:
		return fd, nil
	case op == "" && errors.Is(err, unix.ELOOP):
		return -1, fmt.Errorf("%s is a symlink", path)
	case op == "":
		return -1, notDirectory(path)
	case op == "open" && errors.Is(err, unix.ELOOP):
		return -1, fmt.Errorf("%s is a symlink", path)
	case op == "open" && errors.Is(err, unix.ENXIO):
		return -1, fmt.Errorf("%s is a socket", path)
	}
	return -1, &fs.PathError{Op: op, Path: path, Err: err}
}

func OpenParent(path string) (int, string, error) {
	cleaned := filepath.Clean(path)
	dir, name := filepath.Split(cleaned)
	if name == "" {
		return -1, "", fmt.Errorf("%s is the filesystem root, and no path a caller acts on", path)
	}
	parent, walked := unix.AT_FDCWD, "."
	if filepath.IsAbs(cleaned) {
		fd, err := OpenAncestor(unix.AT_FDCWD, "/", "/", ancestorFlag)
		if err != nil {
			return -1, "", err
		}
		parent, walked = fd, "/"
	}
	for element := range strings.SplitSeq(strings.Trim(dir, "/"), "/") {
		if element == "" {
			continue
		}
		walked = filepath.Join(walked, element)
		fd, err := OpenAncestor(parent, element, walked, ancestorFlag)
		CloseWalked(parent)
		if err != nil {
			return -1, "", err
		}
		parent = fd
	}
	return parent, name, nil
}

func OpenAncestor(dirfd int, name, path string, flag int) (int, error) {
	fd, op, err := openDirectory(dirfd, name, flag)
	if err == nil {
		return fd, nil
	}
	if op == "" {
		op = "open"
	}
	return -1, &fs.PathError{Op: op, Path: path, Err: err}
}

func CloseWalked(fd int) {
	if fd != unix.AT_FDCWD {
		_ = unix.Close(fd)
	}
}

// Walk opens the directory that holds path, and follows no symlink on the way there: a symlink is an
// error that names it. It returns that directory, which the *at calls take, and the last name of path.
// The caller closes the directory with CloseWalked.
func Walk(path string) (int, string, error) {
	dirfd, name, err := OpenParent(path)
	var at *fs.PathError
	if errors.As(err, &at) && errors.Is(at.Err, unix.ELOOP) {
		return -1, "", fmt.Errorf("%s is a symlink", at.Path)
	}
	return dirfd, name, err
}

// OpenFile opens the regular file path as OpenRegular does, and follows no symlink anywhere in path.
func OpenFile(path string, flag int, perm uint32) (*os.File, error) {
	dirfd, name, err := Walk(path)
	if err != nil {
		return nil, err
	}
	defer CloseWalked(dirfd)
	return OpenRegular(dirfd, name, path, flag, perm)
}

// StatFile describes the regular file path, and follows no symlink anywhere in path.
func StatFile(path string) (fs.FileInfo, error) {
	file, err := OpenFile(path, unix.O_RDONLY, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	return file.Stat()
}

// Remove removes the file path, which is no directory, and follows no symlink anywhere in path: a
// symlink at path itself is removed.
func Remove(path string) error {
	dirfd, name, err := Walk(path)
	if err != nil {
		return err
	}
	defer CloseWalked(dirfd)
	if err := Unlinkat(dirfd, name, 0); err != nil {
		return &fs.PathError{Op: "remove", Path: path, Err: err}
	}
	return nil
}

// ReadNames gives the names in the directory path, sorted, and follows no symlink anywhere in path.
func ReadNames(path string) ([]string, error) {
	dirfd, name, err := Walk(path)
	if err != nil {
		return nil, err
	}
	defer CloseWalked(dirfd)
	return ReadNamesAt(dirfd, name, path)
}

// ReadNamesAt gives the names in the directory name in dirfd, sorted, and follows no symlink at
// name. path is the path of that directory, which each error carries.
func ReadNamesAt(dirfd int, name, path string) ([]string, error) {
	fd, err := OpenDirectory(dirfd, name, path)
	if err != nil {
		return nil, err
	}
	directory := os.NewFile(uintptr(fd), path)
	defer directory.Close()
	names, err := directory.Readdirnames(-1)
	slices.Sort(names)
	return names, err
}

// FindBelow looks for name in each directory below dir, in the order of their names, and follows no
// symlink anywhere. It gives the path of the first regular file that it finds. When no directory
// holds one, it gives the first error other than that the file is not there or that an entry below
// dir is no directory. A dir that does not exist is no error.
func FindBelow(dir, name string) (string, error) {
	entries, err := ReadNames(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	var first error
	for _, entry := range entries {
		path := filepath.Join(dir, entry, name)
		_, err := StatFile(path)
		switch {
		case err == nil:
			return path, nil
		case first == nil && !errors.Is(err, fs.ErrNotExist) && !errors.Is(err, unix.ENOTDIR):
			first = err
		}
	}
	return "", first
}

// OpenDir opens the directory path to read, and follows no symlink anywhere in path. The name of the
// directory that it gives is path.
func OpenDir(path string) (*os.File, error) {
	dirfd, name, err := Walk(path)
	if err != nil {
		return nil, err
	}
	defer CloseWalked(dirfd)
	fd, err := OpenDirectory(dirfd, name, path)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), path), nil
}

// MakeDirectories makes the directory path and each missing directory above it with perm, as
// os.MkdirAll does, and follows no symlink anywhere in path.
func MakeDirectories(path string, perm uint32) error {
	return MakeDirectoriesSynced(path, perm, nil)
}

func MakeDirectoriesSynced(path string, perm uint32, sync func(*os.File) error) error {
	dirfd, name, err := Walk(path)
	if errors.Is(err, fs.ErrNotExist) {
		if err = MakeDirectoriesSynced(filepath.Dir(filepath.Clean(path)), perm, sync); err == nil {
			dirfd, name, err = Walk(path)
		}
	}
	if err != nil {
		return err
	}
	defer CloseWalked(dirfd)
	made := true
	if err := Mkdirat(dirfd, name, perm); errors.Is(err, unix.EEXIST) {
		made = false
	} else if err != nil {
		return &fs.PathError{Op: "mkdir", Path: path, Err: err}
	}
	switch mode, err := ModeAt(dirfd, name); {
	case err != nil:
		return &fs.PathError{Op: "stat", Path: path, Err: err}
	case !mode.IsDir():
		return fmt.Errorf("%s is a %s", path, Kind(mode))
	case !made || sync == nil:
		return nil
	}
	above := filepath.Dir(filepath.Clean(path))
	fd, err := OpenDirectory(dirfd, ".", above)
	if err != nil {
		return err
	}
	directory := os.NewFile(uintptr(fd), above)
	return errors.Join(sync(directory), directory.Close())
}

// CreateTemp makes a new file in the directory dirfd, named prefix and a random part, with the mode
// 0600, and opens it to read and write. dirPath is the path of the directory, which the name of the
// file and each error carry.
func CreateTemp(dirfd int, dirPath, prefix string) (*os.File, error) {
	name := prefix + rand.Text()
	fd, err := Openat(dirfd, name, unix.O_RDWR|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &fs.PathError{Op: "open", Path: filepath.Join(dirPath, name), Err: err}
	}
	return os.NewFile(uintptr(fd), filepath.Join(dirPath, name)), nil
}

func openDirectory(dirfd int, name string, flag int) (int, string, error) {
	fd, err := directoryOpen(dirfd, name, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC|flag, 0)
	if err != nil {
		return -1, "open", err
	}
	var stat unix.Stat_t
	if err := unix.Fstat(fd, &stat); err != nil {
		_ = unix.Close(fd)
		return -1, "fstat", err
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFDIR:
		return fd, "", nil
	case unix.S_IFLNK:
		_ = unix.Close(fd)
		return -1, "", unix.ELOOP
	}
	_ = unix.Close(fd)
	return -1, "", unix.ENOTDIR
}

type notDirectory string

func (path notDirectory) Error() string { return string(path) + " is no directory" }

func (notDirectory) Unwrap() error { return unix.ENOTDIR }

func RemoveTree(path string) error {
	if path == "" {
		return nil
	}
	name := filepath.Base(path)
	if name == "." || name == ".." || name == string(filepath.Separator) {
		return &fs.PathError{Op: "RemoveTree", Path: path, Err: unix.EINVAL}
	}
	parentPath := filepath.Dir(filepath.Clean(path))
	parent, err := OpenDirectory(unix.AT_FDCWD, parentPath, parentPath)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer unix.Close(parent)
	return RemoveTreeAt(parent, parentPath, name)
}

func RemoveTreeAt(dirfd int, dirPath, name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsRune(name, filepath.Separator) {
		return &fs.PathError{Op: "RemoveTreeAt", Path: filepath.Join(dirPath, name), Err: unix.EINVAL}
	}
	var w walk
	if err := w.removeAt(dirfd, &node{name: dirPath}, name); err != nil {
		return &fs.PathError{Op: err.op, Path: err.at.path(), Err: err.err}
	}
	return nil
}

type node struct {
	parent *node
	name   string
}

func (n *node) path() string {
	depth := 0
	for at := n; at != nil; at = at.parent {
		depth++
	}
	names := make([]string, depth)
	for at := n; at != nil; at = at.parent {
		depth--
		names[depth] = at.name
	}
	return filepath.Join(names...)
}

type walkError struct {
	op  string
	at  *node
	err error
}

const direntBuffer = 8192

type walk struct {
	buf []byte
}

func (w *walk) names(fd, batch int) (names []string, end bool, err error) {
	if w.buf == nil {
		w.buf = make([]byte, direntBuffer)
	}
	for len(names) < batch {
		n, err := readDirent(fd, w.buf)
		if err != nil {
			return nil, false, err
		}
		if n <= 0 {
			return names, true, nil
		}
		_, _, names = unix.ParseDirent(w.buf[:n], -1, names)
	}
	return names, false, nil
}

func readDirent(fd int, buf []byte) (int, error) {
	for {
		n, err := unix.ReadDirent(fd, buf)
		if !errors.Is(err, unix.EINTR) {
			return n, err
		}
	}
}

func (w *walk) removeAt(parent int, dir *node, name string) *walkError {
	unlinkErr := Unlinkat(parent, name, 0)
	if unlinkErr == nil || errors.Is(unlinkErr, unix.ENOENT) {
		return nil
	}
	at := &node{parent: dir, name: name}
	if !errors.Is(unlinkErr, unix.EISDIR) && !errors.Is(unlinkErr, unix.EPERM) && !errors.Is(unlinkErr, unix.EACCES) {
		return &walkError{op: "unlinkat", at: at, err: unlinkErr}
	}
	var walkErr *walkError
	for {
		const batch = 1024
		fd, op, err := openDirectory(parent, at.name, 0)
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		if err != nil {
			if !isDirectoryAt(parent, at.name) {
				return &walkError{op: "unlinkat", at: at, err: unlinkErr}
			}
			if op == "" {
				op = "open"
			}
			if walkErr == nil {
				walkErr = &walkError{op: op, at: at, err: err}
			}
			break
		}
		end := false
		for {
			names, atEnd, readErr := w.names(fd, batch)
			if readErr != nil {
				_ = unix.Close(fd)
				if errors.Is(readErr, fs.ErrNotExist) {
					return nil
				}
				return &walkError{op: "getdents", at: at, err: readErr}
			}
			end = atEnd
			failed := 0
			for _, entry := range names {
				if err := w.removeAt(fd, at, entry); err != nil {
					failed++
					if walkErr == nil {
						walkErr = err
					}
				}
			}
			if end || failed != len(names) {
				break
			}
		}
		_ = unix.Close(fd)
		if end {
			break
		}
	}
	removeErr := Unlinkat(parent, at.name, unix.AT_REMOVEDIR)
	if removeErr == nil || errors.Is(removeErr, unix.ENOENT) {
		return nil
	}
	if walkErr != nil {
		return walkErr
	}
	return &walkError{op: "unlinkat", at: at, err: removeErr}
}

func ModeAt(dirfd int, name string) (fs.FileMode, error) {
	var stat unix.Stat_t
	if err := unix.Fstatat(dirfd, name, &stat, unix.AT_SYMLINK_NOFOLLOW); err != nil {
		return 0, err
	}
	switch stat.Mode & unix.S_IFMT {
	case unix.S_IFREG:
		return 0, nil
	case unix.S_IFDIR:
		return fs.ModeDir, nil
	case unix.S_IFLNK:
		return fs.ModeSymlink, nil
	case unix.S_IFIFO:
		return fs.ModeNamedPipe, nil
	case unix.S_IFSOCK:
		return fs.ModeSocket, nil
	case unix.S_IFCHR:
		return fs.ModeDevice | fs.ModeCharDevice, nil
	case unix.S_IFBLK:
		return fs.ModeDevice, nil
	}
	return fs.ModeIrregular, nil
}

func RenameUnlessThere(dirfd int, from, to string) error {
	var stat unix.Stat_t
	switch err := unix.Fstatat(dirfd, to, &stat, unix.AT_SYMLINK_NOFOLLOW); {
	case err == nil:
		return unix.EEXIST
	case !errors.Is(err, unix.ENOENT):
		return err
	}
	return unix.Renameat(dirfd, from, dirfd, to)
}

func isDirectoryAt(dirfd int, name string) bool {
	mode, err := ModeAt(dirfd, name)
	return err == nil && mode.IsDir()
}

func Kind(mode fs.FileMode) string {
	switch {
	case mode&fs.ModeSymlink != 0:
		return "symlink"
	case mode.IsDir():
		return "directory"
	case mode.IsRegular():
		return "file"
	case mode&fs.ModeNamedPipe != 0:
		return "fifo"
	case mode&fs.ModeSocket != 0:
		return "socket"
	case mode&fs.ModeDevice != 0:
		return "device"
	}
	return "special file"
}

func kindAt(dirfd int, name string) string {
	mode, err := ModeAt(dirfd, name)
	if err != nil {
		return "socket"
	}
	return Kind(mode)
}
