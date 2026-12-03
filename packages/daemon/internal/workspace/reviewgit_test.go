package workspace

import (
	"errors"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func TestReviewerGitAllowsOrdinaryDiffsButRefusesUnsupportedDiffModes(t *testing.T) {
	t.Parallel()
	f := newReviewFixture(t)
	base := f.commit("base", map[string]string{"notes.txt": "one\n"})
	head := f.commit("topic", map[string]string{"notes.txt": "one\ntwo\n"})
	shim, err := InstallReviewGit(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	worker, err := filepath.Abs("../../docker/git")
	if err != nil {
		t.Fatal(err)
	}
	want := f.ordinaryDiff(base, head)
	if !strings.Contains(want, "\n+two") {
		t.Fatalf("ordinary diff lacks the fixture change: %s", want)
	}
	for _, wrapper := range []struct{ name, path string }{
		{"tmux", filepath.Join(shim.Bin, "git")}, {"sandbox", worker},
	} {
		t.Run(wrapper.name, func(t *testing.T) {
			t.Parallel()
			fixture := f.fixture.With("LEGION_ROLE=reviewer", "PATH="+shim.Bin+string(filepath.ListSeparator)+filepath.Dir(f.git))
			fixture.Ctx = t.Context()
			run := func(args ...string) (string, error) {
				return fixture.Try(f.ws.Clone, append([]string{wrapper.path}, args...)...)
			}
			if got, err := run("diff", "--no-renames", base, head); err != nil || got != want {
				t.Fatalf("reviewer Git returned %v and %q; want ordinary diff %q", err, got, want)
			}
			for _, args := range [][]string{
				{"diff", "--ext-diff", base, head},
				{"diff", "--textconv", base, head},
				{"range-diff", base + ".." + head, base + ".." + head},
				{"format-patch", "--range-diff=" + base + ".." + head, base + ".." + head},
			} {
				got, err := run(args...)
				var exit *exec.ExitError
				if !errors.As(err, &exit) || exit.ExitCode() != 2 || !strings.Contains(got, "legion: a reviewer's git runs no") || strings.Contains(got, "+two") {
					t.Fatalf("reviewer Git %v returned %v and %q; want refusal without a diff", args, err, got)
				}
			}
		})
	}
}
