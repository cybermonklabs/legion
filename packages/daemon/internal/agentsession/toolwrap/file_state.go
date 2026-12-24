package toolwrap

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"

	"golang.org/x/sys/unix"
)

// FileState is beneath the executor's private session record directory. It is
// passed only to the gated file process, never to a shell command.
const FileState = "file-state"

func fileReceipt(call string) string {
	sum := sha256.Sum256([]byte(call))
	return hex.EncodeToString(sum[:])
}

func openFileState(record string) (*os.File, error) {
	state := filepath.Join(filepath.Dir(record), FileState)
	for _, dir := range []struct {
		path string
		mode os.FileMode
	}{{state, 0o755}, {filepath.Join(state, "cache"), 0o777}, {filepath.Join(state, "receipts"), 0o755}} {
		// The enclosing executor session directory is private. Inside the
		// passed descriptor, the tool UID owns its cache entries but cannot
		// replace the executor's receipts directory or create receipts.
		if err := os.Mkdir(dir.path, dir.mode); err != nil && !errors.Is(err, os.ErrExist) {
			return nil, err
		}
		f, err := os.OpenFile(dir.path, os.O_RDONLY|unix.O_DIRECTORY|unix.O_NOFOLLOW, 0)
		if err != nil {
			return nil, err
		}
		err = f.Chmod(dir.mode)
		_ = f.Close()
		if err != nil {
			return nil, err
		}
	}
	return os.Open(state)
}

// CommitFileReceipt records the sequence of an actually committed successful
// result. Creating it late is safe: a missing receipt requires a fresh read.
func CommitFileReceipt(sessionDir, call string, seq int64) error {
	if seq <= 0 {
		return errors.New("file tool result has no committed sequence")
	}
	dir := filepath.Join(sessionDir, FileState, "receipts")
	f, err := os.CreateTemp(dir, ".receipt-")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	_, writeErr := f.WriteString(strconv.FormatInt(seq, 10))
	if err := errors.Join(writeErr, f.Chmod(0o644), f.Close()); err != nil {
		return fmt.Errorf("commit file tool receipt: %w", err)
	}
	return os.Rename(f.Name(), filepath.Join(dir, fileReceipt(call)))
}
