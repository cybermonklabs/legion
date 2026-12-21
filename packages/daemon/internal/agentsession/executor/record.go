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

// callID is the form of a call id the executor names files after. Providers' call ids
// (call_…, toolu_…) fit it; one that does not is refused, since it would name a path outside
// the session's directory or another call's file.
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

// recordPath is the call's record (toolwrap.Record).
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

func lockDirs(dirs ...string) ([]*os.File, error) {
	var locks []*os.File
	var infos []os.FileInfo
	for _, dir := range dirs {
		info, err := os.Stat(dir)
		if err != nil {
			_ = closeLocks(locks)
			return nil, fmt.Errorf("executor: %w", err)
		}
		alreadyHeld := false
		for _, held := range infos {
			alreadyHeld = alreadyHeld || os.SameFile(info, held)
		}
		if alreadyHeld {
			continue
		}
		lock, err := lockDir(dir)
		if err != nil {
			_ = closeLocks(locks)
			return nil, err
		}
		locks, infos = append(locks, lock), append(infos, info)
	}
	return locks, nil
}

func lockDir(dir string) (*os.File, error) {
	path := filepath.Join(dir, ".lock")
	lock, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o600)
	if err != nil {
		return nil, fmt.Errorf("executor: %w", err)
	}
	if err := unix.Flock(int(lock.Fd()), unix.LOCK_EX|unix.LOCK_NB); err != nil {
		_ = lock.Close()
		if errors.Is(err, unix.EWOULDBLOCK) {
			return nil, fmt.Errorf("%w: %s", ErrDirHeld, dir)
		}
		return nil, fmt.Errorf("executor: lock %s: %w", dir, err)
	}
	// A retirement can rename the directory after OpenFile but before Flock.
	info, err := lock.Stat()
	if err == nil {
		var current os.FileInfo
		current, err = os.Stat(path)
		if err == nil && !os.SameFile(info, current) {
			err = ErrDirHeld
		}
	}
	if err != nil {
		_ = lock.Close()
		return nil, fmt.Errorf("executor: lock %s: %w", dir, err)
	}
	return lock, nil
}

func closeLocks(locks []*os.File) (err error) {
	for _, lock := range locks {
		// A sibling's forked child may keep a descriptor for this flock until it execs.
		conn, connErr := lock.SyscallConn()
		var unlockErr error
		if connErr == nil {
			connErr = conn.Control(func(fd uintptr) { unlockErr = unix.Flock(int(fd), unix.LOCK_UN) })
		}
		err = errors.Join(err, connErr, unlockErr, lock.Close())
	}
	return err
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
	defer closeLocks(locks)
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
	// A parent retirement already covers its child directory. Both locks were
	// required, since an executor could have held just that child.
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
	// Move the locked directory before unlinking its lock. A new executor may
	// create the old path at once without racing deletion of its files.
	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".retired-executor-*")
	if err != nil {
		return err
	}
	if err := os.Rename(dir, filepath.Join(tmp, "dir")); err != nil {
		return errors.Join(err, os.Remove(tmp))
	}
	return os.RemoveAll(tmp)
}
