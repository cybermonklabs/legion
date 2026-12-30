package testopen

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A watch answers no open until the path is opened, then one open, then none again: a stat, a
// read of the directory beside it and a rename of another file there open nothing it watches. A
// watched path that is removed makes the watch blind, and it says so, naming the path, rather
// than answering no open; it keeps saying so after.
func TestAWatchSeesOpensAndSaysWhenItGoesBlind(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path, beside := filepath.Join(dir, "watched"), filepath.Join(dir, "beside")
	for _, name := range []string{path, beside} {
		if err := os.WriteFile(name, []byte("words\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	w := Watch(t, path)
	answer := func(step string, want bool) {
		t.Helper()
		if opened, err := w.Opened(); opened != want || err != nil {
			t.Fatalf("%s: Opened() = %t, %v; want %t and no error", step, opened, err, want)
		}
	}

	answer("before anything", false)
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(beside, beside+".moved"); err != nil {
		t.Fatal(err)
	}
	answer("after a stat, a directory read and a rename beside it", false)
	if _, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	answer("after a read", true)
	answer("after that answer", false)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	for _, step := range []string{"after the removal", "once more"} {
		opened, err := w.Opened()
		if opened || err == nil || !strings.Contains(err.Error(), path) {
			t.Fatalf("%s: Opened() = %t, %v; want false and an error naming %s", step, opened, err, path)
		}
	}
}

func TestADirectoryWatchCountsOnlyOpensOfTheDirectory(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	child := filepath.Join(dir, "child")
	if err := os.WriteFile(child, []byte("words\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := Watch(t, dir)

	if _, err := os.ReadFile(child); err != nil {
		t.Fatal(err)
	}
	if opened, err := w.Opened(); opened || err != nil {
		t.Errorf("after opening only the child: Opened() = %t, %v; want false and no error", opened, err)
	}

	if _, err := os.ReadDir(dir); err != nil {
		t.Fatal(err)
	}
	if opened, err := w.Opened(); !opened || err != nil {
		t.Fatalf("after opening the directory: Opened() = %t, %v; want true and no error", opened, err)
	}
}

// A watched path whose file is moved away, and a new file then made and opened at that path, makes
// the watch blind, since it follows the moved file: it says so, naming the path, rather than
// answering no open for the new file's open.
func TestAWatchOfAMovedPathSaysItCannotSeeTheNewFile(t *testing.T) {
	t.Parallel()
	dir := t.TempDir()
	path := filepath.Join(dir, "watched")
	if err := os.WriteFile(path, []byte("words\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	w := Watch(t, path)
	if err := os.Rename(path, path+".moved"); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("other words\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	opened, err := w.Opened()
	if opened || err == nil || !strings.Contains(err.Error(), path) {
		t.Fatalf("after the watched file moved and a new one at its path was opened: Opened() = %t, %v; want false and an error naming %s", opened, err, path)
	}
}
