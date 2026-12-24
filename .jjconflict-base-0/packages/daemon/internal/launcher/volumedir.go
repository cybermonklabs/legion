package launcher

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
)

type dirHandle struct {
	file   *os.File
	root   *os.Root
	parent *dirHandle
	name   string
}

func handleOf(file *os.File, parent *dirHandle, name string) (*dirHandle, error) {
	handle := &dirHandle{file: file, parent: parent, name: name}
	root, err := rootOverDescriptor(file)
	if err != nil {
		_ = file.Close()
		return nil, &quotedPathError{op: "open", path: name, err: err}
	}
	handle.root = root
	return handle, nil
}

func (d *dirHandle) path() string {
	depth := 0
	for at := d; at.parent != nil; at = at.parent {
		depth++
	}
	names := make([]string, depth+1)
	for at := d; at != nil; at = at.parent {
		names[depth] = at.name
		depth--
	}
	return filepath.Join(names...)
}

func descriptorPath(fd int) string {
	return "/proc/self/fd/" + strconv.Itoa(fd)
}

func openRetrying(open func() (int, error)) (int, error) {
	for {
		fd, err := open()
		if err != syscall.EINTR {
			return fd, err
		}
	}
}

func isOneName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.Contains(name, "/")
}

func (d *dirHandle) Close() error {
	err := d.root.Close()
	if closed := d.file.Close(); err == nil {
		err = closed
	}
	return err
}

func (d *dirHandle) Lstat(name string) (os.FileInfo, error) {
	info, err := d.root.Lstat(name)
	return info, d.named(err, name)
}

func (d *dirHandle) ReadDir() ([]os.DirEntry, error) {
	entries, err := fs.ReadDir(d.root.FS(), ".")
	return entries, d.named(err, "")
}

func (d *dirHandle) named(err error, name string) error {
	var failed *fs.PathError
	if err != nil && errors.As(err, &failed) {
		return &quotedPathError{op: failed.Op, path: filepath.Join(d.path(), name), err: failed.Err}
	}
	return err
}

func within(err error, name string) error {
	var failed *fs.PathError
	if err != nil && errors.As(err, &failed) {
		return &quotedPathError{op: failed.Op, path: name, err: failed.Err}
	}
	return err
}

type quotedPathError struct {
	op   string
	path string
	err  error
}

func (e *quotedPathError) Error() string { return quotedPathText(e.op, e.path, "", e.err) }

func (e *quotedPathError) Unwrap() error { return e.err }

func quotedPathText(op, path, said string, err error) string {
	return op + " " + strconv.Quote(path) + said + ": " + err.Error()
}

func under(name string, err error) error {
	switch failed := err.(type) {
	case *removalFailure:
		failed.top = name
		failed.depth++
		return failed
	case *quotedPathError:
		if failed.path == "" {
			failed.path = name
			return failed
		}
		return &removalFailure{op: failed.op, top: name, name: failed.path, depth: 1, err: failed.err}
	}
	return err
}

type removalFailure struct {
	op    string
	top   string
	name  string
	depth int
	err   error
}

func (f *removalFailure) Error() string {
	if f.depth == 1 {
		return quotedPathText(f.op, f.top+"/"+f.name, "", f.err)
	}
	return quotedPathText(f.op, f.top+"/.../"+f.name, " (depth "+strconv.Itoa(f.depth)+")", f.err)
}

func (f *removalFailure) Unwrap() error { return f.err }
