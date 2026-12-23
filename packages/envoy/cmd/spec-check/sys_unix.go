//go:build unix

package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"syscall"

	"golang.org/x/sys/unix"
)

func inode(info fs.FileInfo) uint64 {
	return uint64(info.Sys().(*syscall.Stat_t).Ino)
}

func renameReplacing(from, to string) error {
	if err := unix.Rename(from, to); err != nil {
		return &os.LinkError{Op: "rename", Old: from, New: to, Err: err}
	}
	return nil
}

func writable(dir string) error {
	return writableWith(dir, unix.Access, unix.Stat)
}

func writableWith(dir string, access func(string, uint32) error, stat func(string, *unix.Stat_t) error) error {
	if err := access(dir, unix.W_OK); err != nil {
		return &fs.PathError{Op: "write", Path: dir, Err: err}
	}
	parent := filepath.Dir(dir)
	err := access(parent, unix.W_OK)
	if err == nil {
		return nil
	}
	wayOut := "give this process write permission on " + parent + ", or run print as a user who may write there, then run print again"
	var at, above unix.Stat_t
	if stat(dir, &at) == nil && stat(parent, &above) == nil && at.Dev != above.Dev {
		wayOut = dir + " is a mount point, which print cannot put another directory in the place of: " + mountPointWayOut
	}
	return fmt.Errorf("print builds the directory that takes the place of %s beside it, in %s, and this process may not write there (%w): %s",
		dir, parent, &fs.PathError{Op: "write", Path: parent, Err: err}, wayOut)
}

func sameOwner(fsys fileSystem, path, what, of string, old fs.FileInfo) error {
	info, err := fsys.lstat(path)
	if err != nil {
		return err
	}
	have, want := info.Sys().(*syscall.Stat_t), old.Sys().(*syscall.Stat_t)
	identity := fsys.ownerIdentity()
	uid, gid := identity.mayGive(int(want.Uid), int(want.Gid))
	if uid == int(have.Uid) {
		uid = -1
	}
	if gid == int(have.Gid) {
		gid = -1
	}
	if uid < 0 && gid < 0 {
		return nil
	}
	if err := fsys.lchown(path, uid, gid); err != nil {
		asked, wayOut := refusedOwner(of, uid, gid, identity.uid == 0)
		return fmt.Errorf("print gives %s %s, and the system refused it (%w): %s, then run print again", what, asked, err, wayOut)
	}
	return nil
}

func refusedOwner(of string, uid, gid int, root bool) (asked, wayOut string) {
	switch {
	case uid >= 0 && gid >= 0:
		asked = fmt.Sprintf("the owner and the group of %s, %d:%d", of, uid, gid)
	case uid >= 0:
		asked = fmt.Sprintf("the owner of %s, %d", of, uid)
	default:
		asked = fmt.Sprintf("the group of %s, %d", of, gid)
	}
	switch {
	case root && uid >= 0:
		return asked, "run print as the owner of " + of
	case root:
		return asked, "run print as a user in that group"
	}
	return asked, "run print as root"
}

func (who processIdentity) mayGive(uid, gid int) (int, int) {
	if who.uid == 0 {
		return uid, gid
	}
	if uid != who.uid {
		uid = -1
	}
	if gid != who.gid {
		if groups, err := who.groups(); err != nil || !slices.Contains(groups, gid) {
			gid = -1
		}
	}
	return uid, gid
}

func tryLock(f *os.File) error {
	err := unix.Flock(int(f.Fd()), unix.LOCK_EX|unix.LOCK_NB)
	if errors.Is(err, unix.EWOULDBLOCK) {
		return errLockHeld
	}
	return err
}

func unlock(f *os.File) {
	_ = unix.Flock(int(f.Fd()), unix.LOCK_UN)
}
