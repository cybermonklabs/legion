package fixturegit

import (
	"os"
	"path/filepath"
	"testing"
)

// ForwardHistory holds a real old head, a later main commit and a candidate head.
// MakeForwardHead is separate so the test can advance main after its last step.
type ForwardHistory struct {
	Runner         Runner
	Dir, Old, Main string
	conflict       bool
}

func NewForwardHistory(t testing.TB, conflict bool) ForwardHistory {
	t.Helper()
	dir := t.TempDir()
	r := Isolated(t, t.TempDir())
	r.Run(dir, InitWorkTree(dir, "main")...)
	f := ForwardHistory{Runner: r, Dir: dir, conflict: conflict}
	f.commit(t, "value.txt", "base\n")
	f.commit(t, "fixture.txt", "pass\n")
	f.commit(t, "unchanged.txt", "stable\n")
	r.Run(dir, "git", "checkout", "--quiet", "-b", "change")
	f.Old = f.commit(t, "value.txt", "change\n")
	return f
}

func (f ForwardHistory) commit(t testing.TB, name, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.Dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f.Runner.Run(f.Dir, "git", "add", "--all")
	f.Runner.Run(f.Dir, "git", "commit", "--quiet", "-m", "fixture change")
	return f.Runner.Run(f.Dir, "git", "rev-parse", "HEAD")
}

// MakeForwardHead moves main now, then makes one of a clean merge, a resolved
// conflict, an edit inside a clean merge, or a single-parent commit.
func (f *ForwardHistory) MakeForwardHead(t testing.TB, kind string) string {
	t.Helper()
	f.Runner.Run(f.Dir, "git", "checkout", "--quiet", "main")
	file := "base.txt"
	if f.conflict {
		file = "value.txt"
	}
	f.Main = f.commit(t, file, "new main\n")
	f.Runner.Run(f.Dir, "git", "checkout", "--quiet", "change")
	if kind == "comment" {
		return f.commit(t, "comment.txt", "a comment\n")
	}
	if kind == "behavior" {
		return f.commit(t, "value.txt", "different behavior\n")
	}
	if kind == "fixture" {
		return f.commit(t, "fixture.txt", "pass with new fixture\n")
	}
	if _, err := f.Runner.Try(f.Dir, "git", "merge", "--no-commit", "--no-ff", "main"); (err != nil) != f.conflict {
		t.Fatalf("merge conflict = %v, want conflict %t", err, f.conflict)
	}
	if f.conflict {
		if kind == "conflict-fixture" {
			if err := os.WriteFile(filepath.Join(f.Dir, "fixture.txt"), []byte("pass with new fixture\n"), 0o600); err != nil {
				t.Fatal(err)
			}
		}
		resolution := "change\n"
		if kind == "conflict-behavior" {
			resolution = "adapted behavior\n"
		}
		if kind == "fault" {
			resolution = "fault\n"
		}
		f.commit(t, "value.txt", resolution)
	} else {
		if kind == "edited" {
			return f.commit(t, "value.txt", "unreviewed edit\n")
		}
		f.Runner.Run(f.Dir, "git", "commit", "--quiet", "-m", "merge main")
	}
	return f.Runner.Run(f.Dir, "git", "rev-parse", "HEAD")
}
