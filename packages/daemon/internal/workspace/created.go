package workspace

import (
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

// RecordCreated records at, in UTC, as the moment the workspace at dir was created. It writes the
// record through .jj's descriptor (openJJ), and refuses a .jj that is a link. The record is opened
// with rolefile.OpenRegular, so anything there but a regular file (a link, a FIFO whether or not a
// reader holds it, a directory, a socket, a device) is refused before anything is written, rather
// than written to or waited on under whatever lock the caller holds.
func RecordCreated(dir string, at time.Time) error {
	jj, err := openJJ(dir, nil)
	if err != nil {
		return fmt.Errorf("record the creation of workspace %s: %w", dir, err)
	}
	defer jj.Close()
	file, err := rolefile.OpenRegular(int(jj.Fd()), createdFile, filepath.Join(jj.Name(), createdFile), unix.O_WRONLY|unix.O_CREAT|unix.O_TRUNC, 0o644)
	if err != nil {
		return fmt.Errorf("record the creation of workspace %s: %w", dir, err)
	}
	_, err = file.WriteString(at.UTC().Format(time.RFC3339Nano) + "\n")
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return fmt.Errorf("record the creation of workspace %s: %w", dir, err)
	}
	return nil
}

// Created is the moment RecordCreated recorded for the workspace at dir. ok is false when it holds
// none: no workspace is there, or provisioning created it before it kept the record. The record is
// on the issue's volume, which every agent of the issue can write, so it is read through .jj's
// descriptor (openJJ), opened as RecordCreated opens it (rolefile.OpenRegular), so anything there
// but a regular file is refused rather than followed or waited on, and read only up to
// createdRecordLimit, and anything but one RFC 3339 instant is refused, naming the file.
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
		return time.Time{}, false, fmt.Errorf("the creation record %s holds %q, not an RFC 3339 instant", record, body)
	}
	return at, true, nil
}
