package workspace

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestTaskDirOfVirtualFallbackUsesCheckout(t *testing.T) {
	// Not parallel: points the virtual pod layout at temporary directories.
	state := t.TempDir()
	root := filepath.Join(t.TempDir(), "virtual")
	oldRoot, oldState := virtualWorkspaceRoot, virtualWorkspaceStateDir
	virtualWorkspaceRoot, virtualWorkspaceStateDir = root, state
	t.Cleanup(func() { virtualWorkspaceRoot, virtualWorkspaceStateDir = oldRoot, oldState })
	repo := ghrepo.MustParse("acme/widgets")
	issue, err := LocationIn(root, state, repo, "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	checkout, err := Location(state, repo, "WIDGETS-42")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Dir(issue.Dir), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(checkout.Dir, issue.Dir); err != nil {
		t.Fatal(err)
	}
	own, err := TaskDir(issue.Dir, "legion/WIDGETS-42")
	if err != nil || own != issue.Dir {
		t.Errorf("own branch = %s, %v; want the assigned workspace %s", own, err, issue.Dir)
	}
	got, err := TaskDir(issue.Dir, "legion/WIDGETS-42.plan-1.2")
	if err != nil || got != checkout.Dir+".plan-1.2" {
		t.Fatalf("fallback task = %s, %v; want beside %s", got, err, checkout.Dir)
	}
}
