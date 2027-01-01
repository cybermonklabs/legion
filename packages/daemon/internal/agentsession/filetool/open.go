package filetool

import (
	"fmt"
	"os"

	"golang.org/x/sys/unix"
)

func regularState(t target, f *os.File, singleLink bool) (fileState, error) {
	var state fileState
	var err error
	if state.info, err = f.Stat(); err != nil {
		return fileState{}, err
	}
	if !state.info.Mode().IsRegular() {
		return fileState{}, fmt.Errorf("%q is not a regular file (symbolic links and special files are refused)", t.name)
	}
	if err := unix.Fstat(int(f.Fd()), &state.stat); err != nil {
		return fileState{}, err
	}
	if singleLink && state.stat.Nlink != 1 {
		return fileState{}, fmt.Errorf("%q has multiple hard links; atomic replacement would break them", t.name)
	}
	return state, nil
}

func openVerified(t target, flags int, singleLink bool) (*os.File, fileState, error) {
	var seen unix.Stat_t
	if err := t.dir.lstat(t.base, &seen); err != nil {
		return nil, fileState{}, fmt.Errorf("inspect %q without following its final entry: %w", t.name, err)
	}
	return openSeen(t, &seen, flags, singleLink)
}

func openSeen(t target, seen *unix.Stat_t, flags int, singleLink bool) (*os.File, fileState, error) {
	if seen.Mode&unix.S_IFMT != unix.S_IFREG {
		return nil, fileState{}, fmt.Errorf("%q is not a regular file (symbolic links and special files are refused)", t.name)
	}
	fd, err := unix.Openat(t.dir.fd(), t.base, flags|unix.O_NOFOLLOW|unix.O_NONBLOCK|unix.O_NOCTTY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, fileState{}, fmt.Errorf("open %q: %w", t.name, err)
	}
	var opened unix.Stat_t
	if err = unix.Fstat(fd, &opened); err == nil {
		err = sameRegularFile(t, seen, &opened)
	}
	if err == nil {
		err = unix.SetNonblock(fd, false)
	}
	if err != nil {
		_ = unix.Close(fd)
		return nil, fileState{}, err
	}
	f := os.NewFile(uintptr(fd), t.name)
	state, err := regularState(t, f, singleLink)
	if err != nil {
		_ = f.Close()
		return nil, fileState{}, err
	}
	return f, state, nil
}

func sameRegularFile(t target, seen, opened *unix.Stat_t) error {
	if opened.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("%q is not a regular file (symbolic links and special files are refused)", t.name)
	}
	if uint64(opened.Dev) != uint64(seen.Dev) || uint64(opened.Ino) != uint64(seen.Ino) {
		return fmt.Errorf("%q changed while it was opened; read it again", t.name)
	}
	return nil
}
