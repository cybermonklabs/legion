package filetool

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPublishReportsOnlyPathsActuallyChanged(t *testing.T) {
	dir := t.TempDir()
	first, second := filepath.Join(dir, "first"), filepath.Join(dir, "second")
	targets, unlock, err := lockTargets(map[string]bool{first: true, second: true})
	if err != nil {
		t.Fatal(err)
	}
	defer unlock()
	firstTarget, secondTarget := targets[first], targets[second]
	changes := []fileChange{{target: firstTarget, text: "first\n"}, {target: secondTarget, text: "second\n"}}
	// Our plan had two absent paths. An external writer (which doesn't hold
	// the tool lock) creates the second before publication.
	if err := os.WriteFile(second, []byte("external\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	err = publishChanges(changes)
	if err == nil {
		t.Fatal("publication overwrote a file created by another writer")
	}
	_, changed, ok := strings.Cut(err.Error(), "files already changed: ")
	if !ok || changed != `"`+firstTarget.name+`")` {
		t.Fatalf("wrong partial-commit report: %v", err)
	}
	for path, want := range map[string]string{first: "first\n", second: "external\n"} {
		got, err := os.ReadFile(path)
		if err != nil || string(got) != want {
			t.Errorf("%s: %q, %v; want %q", path, got, err, want)
		}
	}
}
