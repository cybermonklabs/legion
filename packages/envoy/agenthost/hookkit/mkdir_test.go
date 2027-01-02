package hookkit

import (
	"os"
	"path/filepath"
	"testing"
)

func TestMkdirAllModeNamesTheFailedDirectory(t *testing.T) {
	root := t.TempDir()
	readOnly := filepath.Join(root, "ro")
	if err := os.Mkdir(readOnly, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(readOnly, 0o700) })
	file := filepath.Join(root, "f")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	cases := []struct {
		dir  string
		want string
	}{
		{filepath.Join(readOnly, "a", "b"), "EACCES: permission denied, mkdir '" + filepath.Join(readOnly, "a") + "'"},
		{filepath.Join(file, "a", "b"), "ENOTDIR: not a directory, mkdir '" + filepath.Join(file, "a", "b") + "'"},
		{file, "EEXIST: file already exists, mkdir '" + file + "'"},
	}
	for _, c := range cases {
		err := MkdirAllMode(c.dir, 0o700)
		if err == nil || err.Error() != c.want {
			t.Errorf("MkdirAllMode(%q) = %v, want %q", c.dir, err, c.want)
		}
	}
	made := filepath.Join(root, "x", "y")
	if err := MkdirAllMode(made, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAllMode(made, 0o700); err != nil {
		t.Fatalf("an existing directory: %v", err)
	}
}
