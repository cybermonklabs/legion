package fit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A models file is one JSON object. A file that holds anything after it is some other file, or
// one written twice, and reading it would take the first object and leave the rest unread: it
// is refused, as a window file that holds anything after its own object is (window.Read).
func TestAModelsFileWithAnythingAfterItsObjectIsRefused(t *testing.T) {
	t.Parallel()
	path := filepath.Join(t.TempDir(), "models.json")
	if _, _, err := WriteModels(path, fitted(t)); err != nil {
		t.Fatalf("WriteModels: %v", err)
	}
	if _, err := ReadModels(path); err != nil {
		t.Fatalf("ReadModels of the file as written: %v", err)
	}
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(written, []byte("{\"format\":1}\n")...), 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := ReadModels(path); err == nil || !strings.Contains(err.Error(), "trailing data") {
		t.Errorf("ReadModels of a file with a second object answered %v; want a refusal of the trailing data", err)
	}
}
