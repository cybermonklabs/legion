//go:build linux

package executor

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPreparedDirectoriesTransferLocks(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	prepared, err := openPreparedDirs(dir, dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Close() })
	if other, err := openPreparedDirs(dir); err == nil {
		_ = other.Close()
		t.Fatal("a competing executor acquired the prepared directory")
	}
	owned, err := prepared.Transfer()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = closePreparedDirs(owned) })
	if _, err := prepared.Transfer(); err == nil {
		t.Fatal("the same preparation transferred twice")
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	if other, err := openPreparedDirs(dir); err == nil {
		_ = other.Close()
		t.Fatal("closing the transferred preparation released the executor's lock")
	}
	if err := closePreparedDirs(owned); err != nil {
		t.Fatal(err)
	}
	other, err := openPreparedDirs(dir)
	if err != nil {
		t.Fatalf("after closing the owner: %v", err)
	}
	_ = other.Close()
}

func TestPreparedDirectoriesRefuseReplacement(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	parent := filepath.Join(root, "parent")
	path := filepath.Join(parent, "records")
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	prepared, err := openPreparedDirs(path)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = prepared.Close() })
	if err := os.Rename(parent, filepath.Join(root, "original")); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		t.Fatal(err)
	}
	if owned, err := prepared.Transfer(); err == nil {
		_ = closePreparedDirs(owned)
		t.Fatal("transferred a replaced directory")
	}
}

func TestPreparedDirectoriesCloseAfterFailedRegistration(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	prepared, err := openPreparedDirs(dir)
	if err != nil {
		t.Fatal(err)
	}
	if err := prepared.Close(); err != nil {
		t.Fatal(err)
	}
	again, err := openPreparedDirs(dir)
	if err != nil {
		t.Fatalf("lock remained after failed registration: %v", err)
	}
	_ = again.Close()
}
