package fixturegit

import (
	"os"
	"path/filepath"
	"testing"
)

// ForwardHistory is a real repository at Dir, run by Runner, whose branch `change` holds Old, a
// pull request's head, one commit off `main`. Main is the commit MakeForwardHead last moved main
// to, so a test can move main again after that, as main moves on GitHub. conflict says whether
// main's move conflicts with Old: it edits the file Old edits, rather than another.
type ForwardHistory struct {
	Runner         Runner
	Dir, Old, Main string
	conflict       bool
}

// NewForwardHistory builds the history in a directory of the test's, under a home of its own
// (Isolated): three commits on main, then Old on `change`.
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

// commit writes body to name on the branch checked out and commits it, answering the commit.
func (f ForwardHistory) commit(t testing.TB, name, body string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.Dir, name), []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	f.Runner.Run(f.Dir, "git", "add", "--all")
	f.Runner.Run(f.Dir, "git", "commit", "--quiet", "-m", "fixture change")
	return f.Runner.Run(f.Dir, "git", "rev-parse", "HEAD")
}

// MakeForwardHead moves main by one commit, then makes on `change`, over Old, the head kind
// names, and answers it:
//   - "clean": Git's own merge of main, where main's move does not conflict;
//   - "conflict": the merge of main with its conflict resolved to Old's side, where it does;
//   - "edited": a merge of main that also edits a file Old edits, where main's move does not
//     conflict;
//   - "comment", "behavior" and "fixture": a commit with one parent, Old, that adds a file, edits
//     the file Old edits, or edits a file Old does not.
func (f *ForwardHistory) MakeForwardHead(t testing.TB, kind string) string {
	t.Helper()
	f.Runner.Run(f.Dir, "git", "checkout", "--quiet", "main")
	file := "base.txt"
	if f.conflict {
		file = "value.txt"
	}
	f.Main = f.commit(t, file, "new main\n")
	f.Runner.Run(f.Dir, "git", "checkout", "--quiet", "change")
	switch kind {
	case "comment":
		return f.commit(t, "comment.txt", "a comment\n")
	case "behavior":
		return f.commit(t, "value.txt", "different behavior\n")
	case "fixture":
		return f.commit(t, "fixture.txt", "pass with new fixture\n")
	}
	if _, err := f.Runner.Try(f.Dir, "git", "merge", "--no-commit", "--no-ff", "main"); (err != nil) != f.conflict {
		t.Fatalf("merge conflict = %v, want conflict %t", err, f.conflict)
	}
	switch {
	case f.conflict:
		f.commit(t, "value.txt", "change\n")
	case kind == "edited":
		return f.commit(t, "value.txt", "unreviewed edit\n")
	default:
		f.Runner.Run(f.Dir, "git", "commit", "--quiet", "-m", "merge main")
	}
	return f.Runner.Run(f.Dir, "git", "rev-parse", "HEAD")
}
