package main

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

var errLockHeld = errors.New("the lock is held")

const lockPoll = 20 * time.Millisecond

type specDirLock struct {
	dir  *os.File
	ino  uint64
	made []string
	also []*os.File
	fsys fileSystem
}

func lockSpecDir(fsys fileSystem, dir string, wait time.Duration) (*specDirLock, error) {
	deadline := time.Now().Add(wait)
	for {
		made, err := makeDirs(fsys, dir)
		if err != nil {
			return nil, err
		}
		f, err := os.Open(dir)
		if err != nil {
			removeDirs(fsys, made)
			return nil, err
		}
		for err = fsys.lock(f); errors.Is(err, errLockHeld) && time.Now().Before(deadline); err = fsys.lock(f) {
			time.Sleep(lockPoll)
		}
		if err != nil {
			f.Close()
			if errors.Is(err, errLockHeld) {
				return nil, fmt.Errorf("another run of print holds the lock of the directory, and this run waited %s for it; run print again when that run ends", wait)
			}
			removeDirs(fsys, made)
			return nil, fmt.Errorf("cannot lock the directory: %w", err)
		}
		held, err := f.Stat()
		if err != nil {
			unlock(f)
			f.Close()
			return nil, err
		}
		if now, err := os.Stat(dir); err == nil && os.SameFile(held, now) {
			return &specDirLock{dir: f, ino: inode(held), made: made, fsys: fsys}, nil
		}
		unlock(f)
		f.Close()
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("another run of print removed and made the directory again while this run waited %s for its lock; run print again", wait)
		}
	}
}

func (l *specDirLock) hold(f *os.File) {
	l.also = append(l.also, f)
}

func (l *specDirLock) release(kept bool) {
	if !kept {
		removeDirs(l.fsys, l.made)
	}
	for _, f := range l.also {
		unlock(f)
		f.Close()
	}
	unlock(l.dir)
	l.dir.Close()
}

func makeDirs(fsys fileSystem, dir string) ([]string, error) {
	var missing []string
	for d := dir; ; d = filepath.Dir(d) {
		if _, err := os.Stat(d); err == nil {
			break
		} else if !errors.Is(err, fs.ErrNotExist) {
			return nil, err
		}
		missing = append(missing, d)
		if filepath.Dir(d) == d {
			break
		}
	}
	var made []string
	for i := len(missing) - 1; i >= 0; i-- {
		switch err := fsys.mkdir(missing[i], 0o755); {
		case err == nil:
			made = append([]string{missing[i]}, made...)
		case !errors.Is(err, fs.ErrExist):
			removeDirs(fsys, made)
			return nil, err
		}
	}
	return made, nil
}

func removeDirs(fsys fileSystem, dirs []string) {
	for _, d := range dirs {
		if fsys.remove(d) != nil {
			return
		}
	}
}
