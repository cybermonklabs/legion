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

func trackStage(root *os.Root, dir *directory, name string, f *os.File) (string, error) {
	var st unix.Stat_t
	if err := unix.Fstat(int(f.Fd()), &st); err != nil {
		return "", err
	}
	folder := stageDirectory(dir)
	if err := root.Mkdir(folder, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return "", err
	}
	marker := filepath.Join(folder, name)
	var id [16]byte
	binary.LittleEndian.PutUint64(id[:8], uint64(st.Dev))
	binary.LittleEndian.PutUint64(id[8:], uint64(st.Ino))
	if err := root.WriteFile(marker, id[:], 0o600); err != nil {
		return "", err
	}
	return marker, nil
}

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
		var st unix.Stat_t
		err = dir.lstat(entry.Name(), &st)
		if err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
		if err == nil && len(id) == 16 && st.Mode&unix.S_IFMT == unix.S_IFREG &&
			uint64(st.Dev) == binary.LittleEndian.Uint64(id[:8]) && uint64(st.Ino) == binary.LittleEndian.Uint64(id[8:]) {
			if err := dir.unlink(entry.Name()); err != nil && !errors.Is(err, os.ErrNotExist) {
				return err
			}
		}
		if err := root.Remove(marker); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	_ = root.Remove(folder)
	return nil
}
