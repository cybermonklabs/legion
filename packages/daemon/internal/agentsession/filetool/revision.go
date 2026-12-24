package filetool

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

// The held child gets the session from the supervisor, not from model input.
// Each child runs under the tool user. This private, host-local cache survives
// executor/driver process restarts; eviction or a new host requires a new read.
type revisions string

func (r revisions) record(path string, create bool) (*os.File, string, error) {
	dir := fmt.Sprintf("/tmp/legion-filetool-%d", os.Geteuid())
	if create {
		if err := os.Mkdir(dir, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, "", err
		}
	}
	f, err := os.OpenFile(dir, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, "", err
	}
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		_ = f.Close()
		return nil, "", err
	}
	if st.Mode&(unix.S_IFMT|0o777) != unix.S_IFDIR|0o700 || st.Uid != uint32(os.Geteuid()) {
		_ = f.Close()
		return nil, "", fmt.Errorf("%q is not a private read-record directory for the tool user", dir)
	}
	key := sha256.Sum256([]byte(string(r) + "\x00" + path))
	return f, fmt.Sprintf("/proc/self/fd/%d/%s", f.Fd(), hex.EncodeToString(key[:])), nil
}

func (r revisions) remember(path string, sum []byte, full bool) error {
	dir, record, err := r.record(path, true)
	if err != nil {
		return err
	}
	defer dir.Close()
	f, err := os.CreateTemp(filepath.Dir(record), ".read-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	var stored [sha256.Size + 1]byte
	copy(stored[:], sum)
	if full {
		stored[sha256.Size] = 1
	}
	_, writeErr := f.Write(stored[:])
	if err := errors.Join(writeErr, f.Close()); err != nil {
		return err
	}
	return os.Rename(f.Name(), record)
}

func (r revisions) forget(path string) error {
	dir, record, err := r.record(path, false)
	if err == nil {
		defer dir.Close()
		err = os.Remove(record)
	}
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}

func (r revisions) check(target target, state fileState, full bool) error {
	dir, record, err := r.record(target.name, false)
	var stored []byte
	if err == nil {
		defer dir.Close()
		stored, err = os.ReadFile(record)
	}
	if errors.Is(err, os.ErrNotExist) {
		if state.info == nil {
			return nil // A new file doesn't need a prior read.
		}
		return fmt.Errorf("read %q before changing it; this session has no read record", target.name)
	}
	if err != nil || len(stored) != sha256.Size+1 || stored[sha256.Size] > 1 {
		return fmt.Errorf("read %q again before changing it; its read record is unavailable", target.name)
	}
	if state.info == nil || [sha256.Size]byte(stored[:sha256.Size]) != state.sum {
		return fmt.Errorf("%q changed since this session last read it; read it again before changing it", target.name)
	}
	if full && stored[sha256.Size] == 0 {
		return fmt.Errorf("%q was only read in part; read the whole file before overwriting it, or use edit for a local change", target.name)
	}
	return nil
}
