package answerrunner

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/rolefile"
)

// commandTempDir makes the child's private temporary directory without following a link at tmp.
// The working directory already exists. Keep its spelling so the kernel resolves any links in
// it the same way it resolves the child's working directory.
func commandTempDir(dir string) (string, error) {
	path := strings.TrimRight(dir, "/") + "/tmp"
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, path, path)
	if err != nil {
		return "", err
	}
	defer unix.Close(fd)
	if err := unix.Fchmod(fd, 0o700); err != nil {
		return "", fmt.Errorf("set mode on %s: %w", path, err)
	}
	return path, nil
}

// answerWork identifies the directory this command may remove. It pins engine and checks the
// identities of work and the answer before removal so a replaced path is not taken for either.
type answerWork struct {
	engine int
	parent os.FileInfo
	answer os.FileInfo
	name   string
}

// openAnswerWork recognizes only the engine's direct answer-* directories, not an alias or an
// arbitrary command's working directory. Both engine and work must be real directories.
func openAnswerWork(socketDir, dir string) *answerWork {
	name := filepath.Base(dir)
	engine := filepath.Join(socketDir, "engine")
	if !strings.HasPrefix(name, "answer-") || dir != filepath.Join(engine, "work", name) {
		return nil
	}
	fd, err := rolefile.OpenDirectory(unix.AT_FDCWD, engine, engine)
	if err != nil {
		return nil
	}
	work := &answerWork{engine: fd, name: name}
	work.parent, work.answer = work.directories()
	if work.answer == nil {
		_ = unix.Close(fd)
		return nil
	}
	return work
}

// path is the answer's path relative to the held engine directory, even if engine is renamed.
func (w *answerWork) path() string {
	return filepath.Join("/proc/self/fd", strconv.Itoa(w.engine), "work", w.name)
}

// directories records the work and answer directories without accepting links in their place.
func (w *answerWork) directories() (parent, answer os.FileInfo) {
	path := w.path()
	parent, err := os.Lstat(filepath.Dir(path))
	if err != nil || !parent.IsDir() {
		return nil, nil
	}
	answer, err = os.Lstat(path)
	if err != nil || !answer.IsDir() {
		return parent, nil
	}
	return parent, answer
}

// remove removes the answer tree without following links a command left in it.
func (w *answerWork) remove() error {
	parent, answer := w.directories()
	if answer == nil || !os.SameFile(w.parent, parent) || !os.SameFile(w.answer, answer) {
		return nil
	}
	return rolefile.RemoveTree(w.path())
}

// waitForGroup runs after Wait. On a normal exit, Wait can leave descendants behind, so use
// procgroup's stop for those descendants too. Keep the files if the group cannot be reaped.
func waitForGroup(cmd *exec.Cmd, stopped bool) bool {
	group := -cmd.Process.Pid
	// Only ESRCH proves the group gone (fault.ProcKillError's Gone); any other error leaves it
	// unproved, so the wait goes on.
	gone := func() bool {
		f := fault.ProcKillError(syscall.Kill(group, 0))
		return f != nil && f.Class == fault.Gone
	}
	if gone() {
		return true
	}
	if !stopped {
		_ = cmd.Cancel()
	}
	for end := time.Now().Add(procgroup.WaitDelay); !gone(); time.Sleep(20 * time.Millisecond) {
		if !time.Now().Before(end) {
			return false
		}
	}
	return true
}
