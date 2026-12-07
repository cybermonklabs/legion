package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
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

// The removal of a reviewer's start directory follows no link (RemoveReviewerStartDir): a link at
// the directory's path is removed as a link and the directory it names keeps what it holds, a
// parent that is a link is refused, a file the agent left at the path in place of its directory is
// removed, so it holds back no removal of the issue, and a path with nothing there is no error.
func TestRemovingAReviewersStartDirectoryFollowsNoLink(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		// place puts something at dir, below root, and answers the file the removal must keep.
		place   func(t *testing.T, root, dir string) string
		refused string
		gone    bool
	}{
		"a link at the path": {place: func(t *testing.T, root, dir string) string {
			kept := filepath.Join(root, "elsewhere", "kept.txt")
			writeKept(t, kept)
			symlink(t, filepath.Dir(kept), dir)
			return kept
		}, gone: true},
		"a parent that is a link": {place: func(t *testing.T, root, dir string) string {
			kept := filepath.Join(root, "elsewhere", filepath.Base(dir), "kept.txt")
			writeKept(t, kept)
			symlink(t, filepath.Join(root, "elsewhere"), filepath.Dir(dir))
			return kept
		}, refused: "remove the reviewer's start directory"},
		"a file at the path": {place: func(t *testing.T, _, dir string) string {
			writeKept(t, dir)
			return ""
		}, gone: true},
		"nothing at the path": {place: func(*testing.T, string, string) string { return "" }, gone: true},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			dir := filepath.Join(root, "state", "reviewer", "ACME-4")
			if err := os.MkdirAll(filepath.Dir(filepath.Dir(dir)), 0o700); err != nil {
				t.Fatal(err)
			}
			kept := tc.place(t, root, dir)
			err := RemoveReviewerStartDir(dir)
			if tc.refused == "" && err != nil || tc.refused != "" && (err == nil || !strings.Contains(err.Error(), tc.refused)) {
				t.Fatalf("RemoveReviewerStartDir = %v, want refused %q", err, tc.refused)
			}
			if _, err := os.Lstat(dir); tc.gone != os.IsNotExist(err) {
				t.Errorf("after the removal, Lstat(%s) = %v; want it gone %t", dir, err, tc.gone)
			}
			if kept == "" {
				return
			}
			if body, err := os.ReadFile(kept); err != nil || string(body) != "kept\n" {
				t.Errorf("%s lost what it held (%q, %v), want it kept", kept, body, err)
			}
		})
	}
}

func writeKept(t *testing.T, path string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("kept\n"), 0o600); err != nil {
		t.Fatal(err)
	}
}

func symlink(t *testing.T, target, link string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
}
