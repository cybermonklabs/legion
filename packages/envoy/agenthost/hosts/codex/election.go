package codex

import (
	"context"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// Incarnation names one Codex process by its process id and its start, as the hooks record them.
type Incarnation struct {
	PID     int
	Started string
}

// Lease is the owner lock of one incarnation, held until Release or the end of the process.
type Lease struct{ file *os.File }

// Release gives up ownership, so the next waiting server of the incarnation becomes its owner.
func (l *Lease) Release() error {
	if l == nil || l.file == nil {
		return nil
	}
	file := l.file
	l.file = nil
	return file.Close()
}

// LockPath is the one lock file that every server of the incarnation elects its owner on.
func LockPath(base string, in Incarnation) (string, error) {
	if !filepath.IsAbs(base) {
		return "", fmt.Errorf("the Codex plugin data directory %q is not absolute", base)
	}
	if in.PID <= 0 || in.Started == "" {
		return "", fmt.Errorf("codex process %d with start %q names no incarnation", in.PID, in.Started)
	}
	return filepath.Join(base, "codex-servers", strconv.Itoa(in.PID)+"-"+startSegment(in.Started)+".lock"), nil
}

func startSegment(started string) string {
	for _, r := range started {
		if r < '0' || r > '9' {
			return "x" + hex.EncodeToString([]byte(started))
		}
	}
	return started
}

// Elect returns once this process owns the lock at path, or with ctx's error. The kernel releases
// the lock when its holder exits, so the longest-waiting server takes over from a dead owner.
func Elect(ctx context.Context, path string) (*Lease, error) {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, err
	}
	err = flock(file, unix.LOCK_EX|unix.LOCK_NB)
	if err == nil {
		return &Lease{file: file}, nil
	}
	if !errors.Is(err, unix.EWOULDBLOCK) {
		_ = file.Close()
		return nil, err
	}
	granted := make(chan error)
	abandoned := make(chan struct{})
	go func() {
		err := flock(file, unix.LOCK_EX)
		select {
		case granted <- err:
		case <-abandoned:
			_ = file.Close()
		}
	}()
	select {
	case err := <-granted:
		if err != nil {
			_ = file.Close()
			return nil, err
		}
		return &Lease{file: file}, nil
	case <-ctx.Done():
		close(abandoned)
		return nil, ctx.Err()
	}
}

func flock(file *os.File, how int) error {
	for {
		err := unix.Flock(int(file.Fd()), how)
		if !errors.Is(err, unix.EINTR) {
			return err
		}
	}
}
