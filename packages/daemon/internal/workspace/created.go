package workspace

import (
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

var errLinkedJJ = errors.New("the workspace's .jj is a symbolic link")

func openJJ(dir string, held func()) (*os.File, error) {
	path := filepath.Join(dir, ".jj")
	fd, err := rolefile.Openat(unix.AT_FDCWD, path, unix.O_RDONLY|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		if info, statErr := os.Lstat(path); errors.Is(err, unix.ELOOP) || (statErr == nil && info.Mode()&fs.ModeSymlink != 0) {
			return nil, fmt.Errorf("%w: %s: %w", errLinkedJJ, path, err)
		}
		return nil, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	jj := os.NewFile(uintptr(fd), path)
	info, err := jj.Stat()
	if err != nil {
		jj.Close()
		return nil, err
	}
	if !info.IsDir() {
		jj.Close()
		return nil, &fs.PathError{Op: "open", Path: path, Err: unix.ENOTDIR}
	}
	if held != nil {
		held()
	}
	return jj, nil
}

const createdFile = "legion-created"

const createdRecordLimit = 128

var errInvalidCreationRecord = errors.New("invalid workspace creation record")

func RecordCreated(dir string, at time.Time) error {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return fmt.Errorf("record the creation of workspace %s: %w", dir, err)
	}
	defer jj.Close()
	content := at.UTC().Format(time.RFC3339Nano) + "\n"
	if err := writeWorkspaceRecord(jj, createdFile, content); err != nil {
		return fmt.Errorf("record the creation of workspace %s: %w", dir, err)
	}
	return nil
}

func writeWorkspaceRecord(jj *os.File, name, content string) error {
	dir := int(jj.Fd())
	mode, err := rolefile.ModeAt(dir, name)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	if err == nil && !mode.IsRegular() {
		return fmt.Errorf("%s is not a regular file", filepath.Join(jj.Name(), name))
	}
	tmp := "." + name + "-" + rand.Text()
	file, err := rolefile.OpenRegular(dir, tmp, filepath.Join(jj.Name(), tmp), unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL, 0o644)
	if err != nil {
		return err
	}
	defer func() { _ = rolefile.Unlinkat(dir, tmp, 0) }()
	_, err = file.WriteString(content)
	if err == nil {
		err = file.Sync()
	}
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return err
	}
	if err := unix.Renameat(dir, tmp, dir, name); err != nil {
		return err
	}
	return jj.Sync()
}

func Created(dir string) (at time.Time, ok bool, err error) { return created(dir, nil) }

func created(dir string, held func()) (at time.Time, ok bool, err error) {
	jj, err := openJJ(dir, held)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the creation record of workspace %s: %w", dir, err)
	}
	defer jj.Close()
	record := filepath.Join(jj.Name(), createdFile)
	file, err := rolefile.OpenRegular(int(jj.Fd()), createdFile, record, unix.O_RDONLY, 0)
	if errors.Is(err, fs.ErrNotExist) {
		return time.Time{}, false, nil
	}
	if err != nil {
		var pathErr *fs.PathError
		if !errors.As(err, &pathErr) {
			err = &fs.PathError{Op: "open", Path: record, Err: err}
		}
		return time.Time{}, false, fmt.Errorf("read the creation record of workspace %s: %w", dir, err)
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, createdRecordLimit))
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read the creation record %s: %w", record, err)
	}
	at, err = time.Parse(time.RFC3339Nano, strings.TrimSpace(string(body)))
	if err != nil {
		return time.Time{}, false, fmt.Errorf("the creation record %s holds %q, not an RFC 3339 instant: %w: %w", record, body, errInvalidCreationRecord, err)
	}
	return at, true, nil
}
