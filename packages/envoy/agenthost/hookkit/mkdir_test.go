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

func TestMkdirAllModeAcceptsLinksAndRelativePaths(t *testing.T) {
	root := t.TempDir()
	target := filepath.Join(root, "target")
	if err := os.Mkdir(target, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(root, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := MkdirAllMode(link, 0o700); err != nil {
		t.Errorf("a link to a directory: %v", err)
	}
	if err := MkdirAllMode(filepath.Join(link, "a", "b"), 0o700); err != nil {
		t.Errorf("below a link to a directory: %v", err)
	}
	if _, err := os.Stat(filepath.Join(target, "a", "b")); err != nil {
		t.Errorf("the directories below the link: %v", err)
	}
	t.Chdir(root)
	if err := MkdirAllMode(filepath.Join("rel", "x"), 0o700); err != nil {
		t.Errorf("a relative path: %v", err)
	}
	if err := MkdirAllMode(".", 0o700); err != nil {
		t.Errorf("the working directory: %v", err)
	}
}
