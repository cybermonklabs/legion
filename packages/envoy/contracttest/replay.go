package contracttest

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

var replayPinCharacters = strings.NewReplacer("/", "_", ":", "_", "@", "_")

// ReplayDirectory is the repository-relative directory of id's recordings, or of one pin's
// recordings where pin is not empty. Record commands use the same pin rule as Replay's tests.
func ReplayDirectory(id, pin string) string {
	directory := "contracts/replay/" + id
	if pin != "" {
		directory += "/" + replayPinCharacters.Replace(pin)
	}
	return directory
}

// Replay runs every recording of every version under contracts/replay/<id>/ through read,
// unchanged. Each subtest is named <version>/<file>, and a reader error names that recording.
// Like Cases, it finds the repository past nested Go workspaces by its .git or .jj marker.
// An id with no recordings fails, rather than passing without exercising its reader.
func Replay(t *testing.T, id string, read func(t *testing.T, recording []byte) error) {
	t.Helper()
	directory := ReplayDirectory(id, "")
	root, err := repositoryRoot()
	if err != nil {
		t.Fatalf("contracttest: replay %s: %v", directory, err)
		return
	}
	absolute := filepath.Join(root, filepath.FromSlash(directory))
	count := 0
	err = filepath.WalkDir(absolute, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return nil
		}
		relative, err := filepath.Rel(absolute, path)
		if err != nil {
			return err
		}
		name := filepath.ToSlash(relative)
		if !strings.Contains(name, "/") {
			return nil // A recording belongs to a version directory, not the id's root.
		}
		count++
		t.Run(name, func(t *testing.T) {
			t.Helper()
			recording, err := os.ReadFile(path)
			if err == nil {
				err = read(t, recording)
			}
			if err != nil {
				t.Errorf("contracttest: recording %s/%s: %v", directory, name, err)
			}
		})
		return nil
	})
	if err != nil && !os.IsNotExist(err) {
		t.Errorf("contracttest: replay %s: %v", directory, err)
	}
	if count == 0 {
		t.Fatalf("contracttest: replay %s: no recordings", directory)
	}
}
