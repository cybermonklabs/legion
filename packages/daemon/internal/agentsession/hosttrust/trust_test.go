package hosttrust

import (
	"os"
	"path/filepath"
	"testing"
)

func TestPathRejectsWritableIntermediateSymlinkTarget(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	safe := filepath.Join(root, "safe")
	unsafe := filepath.Join(root, "unsafe")
	for _, dir := range []string{safe, unsafe} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(safe, "file")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("safe/file", filepath.Join(root, "good")); err != nil {
		t.Fatal(err)
	}
	if err := checkPathUnder(root, filepath.Join(root, "good"), uint32(os.Getuid())); err != nil {
		t.Fatalf("trusted symlink was refused: %v", err)
	}
	if err := os.Symlink("unsafe/next", filepath.Join(root, "bad")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../safe/file", filepath.Join(unsafe, "next")); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(unsafe, 0o770); err != nil {
		t.Fatal(err)
	}
	if err := checkPathUnder(root, filepath.Join(root, "bad"), uint32(os.Getuid())); err == nil {
		t.Fatal("accepted a symlink through a group-writable directory")
	}
}

func TestTreeRejectsWritableFile(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	dir := filepath.Join(root, "config")
	if err := os.Mkdir(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := checkTreeUnder(root, dir, uint32(os.Getuid())); err != nil {
		t.Fatalf("trusted tree was refused: %v", err)
	}
	if err := os.Chmod(file, 0o660); err != nil {
		t.Fatal(err)
	}
	if err := checkTreeUnder(root, dir, uint32(os.Getuid())); err == nil {
		t.Fatal("accepted a group-writable config file")
	}
}
