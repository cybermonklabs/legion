// Package statelock holds a daemon's state directory for the life of its process.
package statelock

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
)

const FileName = "legiond.lock"

type Holder struct {
	PID          int    `json:"pid"`
	ProcessStart string `json:"processStart"`
	Project      string `json:"project"`
}

type HeldError struct {
	Path   string
	Holder Holder
}

func (e *HeldError) Error() string {
	return fmt.Sprintf("state lock %s is held by %s (pid %d)", e.Path, e.Holder.Project, e.Holder.PID)
}

type Lock struct{ file *os.File }

func Acquire(stateDir string, holder Holder) (*Lock, error) {
	if err := os.MkdirAll(stateDir, 0700); err != nil {
		return nil, err
	}
	path := filepath.Join(stateDir, FileName)
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0600)
	if err != nil {
		return nil, fmt.Errorf("open state lock %s: %w", path, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			var previous Holder
			_ = json.NewDecoder(file).Decode(&previous)
			_ = file.Close()
			return nil, &HeldError{Path: path, Holder: previous}
		}
		_ = file.Close()
		return nil, fmt.Errorf("lock %s: %w", path, err)
	}
	data, err := json.Marshal(holder)
	if err == nil {
		err = file.Truncate(0)
	}
	if err == nil {
		_, err = file.WriteAt(data, 0)
	}
	if err != nil {
		_ = file.Close()
		return nil, fmt.Errorf("write state lock %s: %w", path, err)
	}
	return &Lock{file: file}, nil
}

func (l *Lock) Release() error { return l.file.Close() }
