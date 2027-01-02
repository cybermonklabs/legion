//go:build linux

package executor

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"github.com/google/uuid"
	"golang.org/x/sys/unix"

	"github.com/sjawhar/legion/daemon/internal/agentsession/toolwrap"
)

var callID = regexp.MustCompile(`^[A-Za-z0-9_-]{1,128}$`)

func validCall(call string) error {
	if !callID.MatchString(call) {
		return fmt.Errorf("executor: call id %q is not 1 to 128 of A-Z, a-z, 0-9, _ and -", call)
	}
	return nil
}

func sessionDir(dir string, session uuid.UUID) string {
	return filepath.Join(dir, session.String())
}

func recordPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".json")
}

func outputPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(dir, session.String()+"."+call+".out")
}

func stdinPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".in")
}

func logPath(dir string, session uuid.UUID, call string) string {
	return filepath.Join(sessionDir(dir, session), call+".log")
}

func lockDirs(dirs ...string) ([]lockedDirectory, error) {
	prepared, err := openPreparedDirs(dirs...)
	if err != nil {
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %w", ErrDirHeld, err)
		}
		return nil, err
	}
	locked, err := prepared.Transfer()
	if err != nil {
		return nil, errors.Join(err, prepared.Close())
	}
	return locked, nil
}

func visitSessionFiles(dir string, visit func(uuid.UUID, string) error) error {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		sid, err := uuid.Parse(entry.Name())
		if err != nil || !entry.IsDir() || entry.Name() != sid.String() {
			continue
		}
		files, err := os.ReadDir(filepath.Join(dir, entry.Name()))
		if err != nil {
			return err
		}
		for _, file := range files {
			if !file.IsDir() {
				if err := visit(sid, file.Name()); err != nil {
					return err
				}
			}
		}
	}
	return nil
}

func (e *Executor) removeOrphans() error {
	remove := func(sid uuid.UUID, call, path string) error {
		if validCall(call) != nil {
			return nil
		}
		if _, err := os.Stat(recordPath(e.cfg.Dir, sid, call)); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		if err := toolwrap.RemoveFile(path); err != nil {
			return err
		}
		e.cfg.Logf("executor: removed orphan %s", path)
		return nil
	}
	files, err := os.ReadDir(e.cfg.OutputDir)
	if err != nil {
		return fmt.Errorf("executor: find orphan output: %w", err)
	}
	for _, file := range files {
		stem, out := strings.CutSuffix(file.Name(), ".out")
		session, call, _ := strings.Cut(stem, ".")
		sid, err := uuid.Parse(session)
		if err != nil || session != sid.String() || !out || file.IsDir() {
			continue
		}
		if err := remove(sid, call, filepath.Join(e.cfg.OutputDir, file.Name())); err != nil {
			return fmt.Errorf("executor: remove orphan output: %w", err)
		}
	}
	if err := visitSessionFiles(e.cfg.Dir, func(sid uuid.UUID, name string) error {
		ext := filepath.Ext(name)
		if ext != ".in" && ext != ".log" {
			return nil
		}
		return remove(sid, strings.TrimSuffix(name, ext), filepath.Join(sessionDir(e.cfg.Dir, sid), name))
	}); err != nil {
		return fmt.Errorf("executor: remove orphan call files: %w", err)
	}
	return nil
}

// RemoveRetired removes the record and output directories once no executor holds either and
// no record names a live toolwrap. A directory already gone is not an error.
func RemoveRetired(recordDir, outputDir string) error {
	dirs := make([]string, 0, 2)
	for _, path := range [...]string{recordDir, outputDir} {
		var dir string
		if path != "" {
			abs, err := filepath.Abs(path)
			if err != nil {
				return err
			}
			dir, err = filepath.EvalSymlinks(abs)
			if err != nil && !errors.Is(err, fs.ErrNotExist) {
				return err
			}
		}
		dirs = append(dirs, dir)
	}
	lockPaths := make([]string, 0, 2)
	for _, dir := range dirs {
		if dir != "" {
			lockPaths = append(lockPaths, dir)
		}
	}
	locks, err := lockDirs(lockPaths...)
	if err != nil {
		return err
	}
	defer closePreparedDirs(locks)
	record, output := dirs[0], dirs[1]
	if record != "" {
		if err := visitSessionFiles(record, func(sid uuid.UUID, name string) error {
			call, ok := strings.CutSuffix(name, ".json")
			if !ok || validCall(call) != nil {
				return nil
			}
			path := recordPath(record, sid, call)
			rec, err := toolwrap.ReadRecord(path)
			if err == nil && rec != nil && toolwrap.Alive(rec.Supervisor, rec.SupervisorStart) {
				return fmt.Errorf("%w: %s", ErrLiveTools, path)
			}
			return err
		}); err != nil {
			return err
		}
	}
	switch {
	case record == output || record != "" && strings.HasPrefix(output, record+string(os.PathSeparator)):
		output = ""
	case output != "" && strings.HasPrefix(record, output+string(os.PathSeparator)):
		record = ""
	}
	return errors.Join(retireDir(record), retireDir(output))
}

func retireDir(dir string) error {
	if dir == "" {
		return nil
	}
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".retired-executor-*")
	if err != nil {
		return err
	}
	if err := os.Rename(dir, filepath.Join(tmp, "dir")); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return os.RemoveAll(tmp)
}
