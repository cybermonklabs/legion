package main

import (
	"crypto/sha256"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
)

type privateDump struct {
	dir, path, sha256 string
}

type passedDump struct {
	path     string
	versions []int64
	objects  []object
}

func copyDump(source string) (*privateDump, error) {
	from, err := os.Open(source)
	if err != nil {
		return nil, unknown("SNAPSHOT_DUMP cannot be read")
	}
	defer func() { _ = from.Close() }()
	dir, err := os.MkdirTemp("", "legion-store-check-")
	if err != nil {
		return nil, unknown("the check cannot make a directory of its own for its copy of the dump")
	}
	dump := &privateDump{dir: dir, path: filepath.Join(dir, "store.dump")}
	if err := dump.fill(from); err != nil {
		dump.remove()
		return nil, err
	}
	return dump, nil
}

func (d *privateDump) fill(from io.Reader) error {
	const uncopied = "SNAPSHOT_DUMP cannot be read, or its copy does not fit into the check's own directory"
	to, err := os.OpenFile(d.path, os.O_CREATE|os.O_EXCL|os.O_RDWR, 0o600)
	if err != nil {
		return unknown(uncopied)
	}
	defer func() { _ = to.Close() }()
	if _, err := io.Copy(to, from); err != nil {
		return unknown(uncopied)
	}
	if _, err := to.Seek(0, io.SeekStart); err != nil {
		return unknown(uncopied)
	}
	digest := sha256.New()
	if _, err := io.Copy(digest, to); err != nil {
		return unknown(uncopied)
	}
	d.sha256 = hex.EncodeToString(digest.Sum(nil))
	return nil
}

func (d *privateDump) remove() { _ = os.RemoveAll(d.dir) }
