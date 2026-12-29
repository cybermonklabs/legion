package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
)

func TestRemovingAReviewCloneRefusesASymlinkedLayout(t *testing.T) {
	t.Parallel()
	root := t.TempDir()
	repo := ghrepo.MustParse("acme/widgets")
	dir, err := ReviewLocation(filepath.Join(root, "state"), repo, "ACME-4")
	if err != nil {
		t.Fatal(err)
	}
	elsewhere := filepath.Join(root, "elsewhere")
	kept := filepath.Join(elsewhere, filepath.Base(dir), "kept.txt")
	if err := os.MkdirAll(filepath.Dir(kept), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(kept, []byte("kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(filepath.Dir(dir)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(elsewhere, filepath.Dir(dir)); err != nil {
		t.Fatal(err)
	}
	if err := RemoveReviewClone(dir); err == nil || !strings.Contains(err.Error(), filepath.Dir(dir)+" is a symlink") {
		t.Fatalf("RemoveReviewClone through a linked layout = %v, want a refusal naming the link", err)
	}
	if body, err := os.ReadFile(kept); err != nil || string(body) != "kept\n" {
		t.Fatalf("the directory the link names lost kept.txt (%q, %v)", body, err)
	}
}
