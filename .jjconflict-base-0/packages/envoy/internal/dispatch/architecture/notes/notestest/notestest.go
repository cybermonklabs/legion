// Package notestest holds what the tests of the notes package and of cmd/architecture-check share
// about the notes package's testdata note sets.
package notestest

import (
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// MixedSet is a copy of the testdata/mixed note set at from in a temporary directory, with its
// link.md made again as the symbolic link to beta.md that git holds: a Bazel input is a link's
// target bytes, not the link, so the declared tree a test reads holds link.md as a copy of
// beta.md.
func MixedSet(t *testing.T, from string) string {
	t.Helper()
	dir := t.TempDir()
	err := filepath.WalkDir(from, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		switch {
		case err != nil:
			return err
		case rel == "link.md":
			return nil
		case entry.IsDir():
			return os.MkdirAll(filepath.Join(dir, rel), 0o755)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(dir, rel), content, 0o644)
	})
	if err != nil {
		t.Fatalf("copy %s: %v", from, err)
	}
	if err := os.Symlink("beta.md", filepath.Join(dir, "link.md")); err != nil {
		t.Fatal(err)
	}
	return dir
}
