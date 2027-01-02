package main

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"syscall"
)

// processLock is the lock (flock) this process holds, from before its policy_replicas row is
// written until it exits, on a file of its own in BROKER_PROCESS_LOCK_DIR. Every container of a pod
// finds that directory as the last one left it, so the process that a crashed container is
// restarted as reads there whether the old one has exited.
//
// The kernel frees the lock when the last descriptor of the open file closes. Nothing in this
// process closes it: fd is a bare descriptor, so no finalizer does, and O_CLOEXEC keeps it from
// every program this process starts. It closes at the exit, after the last thread has stopped, so
// once the lock is free nothing is answered any more, on a connection already accepted either. A
// process that is paused, cut off or shutting down holds it.
//
// file identifies the file itself, by device and inode, and not its name. The kernel gives an inode
// to no other file while a process holds it open, so a file put in this one's place never passes
// for it.
type processLock struct {
	path, file string
	fd         int
}

var errOtherFile = errors.New("it is not the file that the process locked")

func takeProcessLock(dir, process string) (_ *processLock, err error) {
	path := filepath.Join(dir, process)
	fd, err := syscall.Open(path, syscall.O_CREAT|syscall.O_EXCL|syscall.O_RDWR|syscall.O_CLOEXEC, 0o600)
	if err != nil {
		return nil, &fs.PathError{Op: "create", Path: path, Err: err}
	}
	defer func() {
		if err != nil {
			_ = syscall.Close(fd)
		}
	}()
	if err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		return nil, &fs.PathError{Op: "lock", Path: path, Err: err}
	}
	file, err := fileIdentity(fd)
	if err != nil {
		return nil, &fs.PathError{Op: "stat", Path: path, Err: err}
	}
	return &processLock{path: path, file: file, fd: fd}, nil
}

// lost reports whether another process would no longer find this one's lock held: its file is gone
// or replaced, or the lock is free. An error that says none of these leaves it unknown, and false.
func (l *processLock) lost() bool {
	free, err := lockIsFree(l.path, l.file)
	return free || errors.Is(err, fs.ErrNotExist) || errors.Is(err, errOtherFile)
}

// ofPeer is the path of the file that another process of this pod locks.
func (l *processLock) ofPeer(process string) string {
	return filepath.Join(filepath.Dir(l.path), process)
}

// lockIsFree reports whether nobody holds the lock of the file at path, and errors where that is
// not the file identified by file. It asks through a descriptor of its own, whose close frees no
// lock that another one holds.
func lockIsFree(path, file string) (bool, error) {
	fd, err := syscall.Open(path, syscall.O_RDONLY|syscall.O_NOFOLLOW|syscall.O_NONBLOCK|syscall.O_CLOEXEC, 0)
	if err != nil {
		return false, &fs.PathError{Op: "open", Path: path, Err: err}
	}
	defer func() { _ = syscall.Close(fd) }()
	switch found, err := fileIdentity(fd); {
	case err != nil:
		return false, &fs.PathError{Op: "stat", Path: path, Err: err}
	case found != file:
		return false, &fs.PathError{Op: "lock", Path: path, Err: errOtherFile}
	}
	switch err := syscall.Flock(fd, syscall.LOCK_EX|syscall.LOCK_NB); {
	case err == nil:
		return true, nil
	case errors.Is(err, syscall.EWOULDBLOCK):
		return false, nil
	default:
		return false, &fs.PathError{Op: "lock", Path: path, Err: err}
	}
}

func fileIdentity(fd int) (string, error) {
	var stat syscall.Stat_t
	if err := syscall.Fstat(fd, &stat); err != nil {
		return "", err
	}
	return fmt.Sprintf("%d:%d", stat.Dev, stat.Ino), nil
}
