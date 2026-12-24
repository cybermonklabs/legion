package filetool

import (
	"crypto/rand"
	"encoding/binary"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/unix"
)

func stageToken() string { return rand.Text() }

func pathCause(err error) error {
	var p *fs.PathError
	if errors.As(err, &p) {
		return p.Err
	}
	return err
}

func stageDirectory(dir *directory) string {
	return fmt.Sprintf("stage-%x-%x", dir.id.dev, dir.id.ino)
}

// Register the created inode before filling the file. A process killed before
// registration can leave an empty file, but cannot leave untracked payload bytes.
func trackStage(root *os.Root, dir *directory, path string, f *os.File) (string, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return "", err
	}
	folder := stageDirectory(dir)
	if err := root.Mkdir(folder, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	marker := filepath.Join(folder, filepath.Base(path))
	var id [16]byte
	binary.LittleEndian.PutUint64(id[:8], uint64(st.Dev))
	binary.LittleEndian.PutUint64(id[8:], uint64(st.Ino))
	if err := root.WriteFile(marker, id[:], 0o600); err != nil {
		return "", err
	}
	return marker, nil
}

// Called only after taking dir's lock. Never sweep by workspace filename
// prefix: an unrelated file may use the same prefix. A tracked name may have a
// second link: a process killed between link and unlink in createNew leaves the
// published file under both names. Unlinking the tracked name removes only it.
func sweepStages(root *os.Root, dir *directory) error {
	folder := stageDirectory(dir)
	d, err := root.Open(folder)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	defer d.Close()
	entries, err := d.ReadDir(-1)
	if err != nil {
		return err
	}
	for _, entry := range entries {
		if !entry.Type().IsRegular() || !strings.HasPrefix(entry.Name(), ".legion-file-") {
			continue
		}
		marker := filepath.Join(folder, entry.Name())
		id, err := root.ReadFile(marker)
		if err != nil {
			return err
		}
		path := filepath.Join(dir.ref, entry.Name())
		var st unix.Stat_t
		err = unix.Lstat(path, &st)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && len(id) == 16 && st.Mode&unix.S_IFMT == unix.S_IFREG &&
			uint64(st.Dev) == binary.LittleEndian.Uint64(id[:8]) && uint64(st.Ino) == binary.LittleEndian.Uint64(id[8:]) {
			if err := unix.Unlink(path); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := root.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	// A change refused after this sweep publishes nothing, so remove the
	// emptied folder here. A folder that still holds an entry stays.
	_ = root.Remove(folder)
	return nil
}
