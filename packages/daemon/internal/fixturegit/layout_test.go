package fixturegit

import (
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// Changes answers a removal, a change of content, a change of kind and a creation alike, each
// naming the entry's path under the directory, and nothing for two equal snapshots: it is the
// verdict of every row that redirects a path outside a repository, and one that missed a kind of
// change would pass the row it should fail.
func TestChangesNamesEachRemovalChangeAndCreation(t *testing.T) {
	t.Parallel()
	before := map[string]Entry{
		".":    {Kind: fs.ModeDir},
		"kept": {Content: "same\n"},
		"gone": {Content: "ref\n"},
		"edit": {Content: "old\n"},
		"link": {Kind: fs.ModeSymlink, Content: "a"},
		"kind": {Content: "file\n"},
	}
	after := map[string]Entry{
		".":     {Kind: fs.ModeDir},
		"kept":  {Content: "same\n"},
		"edit":  {Content: "new\n"},
		"link":  {Kind: fs.ModeSymlink, Content: "b"},
		"kind":  {Kind: fs.ModeDir},
		"added": {Content: "x\n"},
	}
	got := Changes("/o", before, after)
	want := []string{
		`changed /o/edit from a file holding "old\n" to a file holding "new\n"`,
		`removed /o/gone, a file holding "ref\n"`,
		`changed /o/kind from a file holding "file\n" to a directory`,
		`changed /o/link from a symlink to "a" to a symlink to "b"`,
		`created /o/added, a file holding "x\n"`,
	}
	if !slices.Equal(got, want) {
		t.Fatalf("Changes =\n%s\nwant\n%s", strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
	if got := Changes("/o", before, before); got != nil {
		t.Fatalf("Changes of a snapshot and itself = %q, want none", got)
	}
}

// Each redirect leaves what it says at its path in a real git directory, and a place outside that
// holds what git would read through it and the decoys: a directory link names the directory the
// repository's own moved to, or a new one; a file link names the file the repository's own moved
// to, or a new one holding the commit; a fifo takes the file's place, the file moved beside the
// decoys; a commondir names a copy of the git directory below the place's top, with no decoy at
// its own top; and the reftable configuration has the configuration name the reftable store and
// reftable link to a directory of real tables, more than one, so a pack has a stack to compact.
// The loose-object directory is the one the commit's object is in.
func TestPlantLeavesEachRedirect(t *testing.T) {
	t.Parallel()
	repository := filepath.Join(t.TempDir(), "repository")
	run := Isolated(t, t.TempDir())
	run.Run(filepath.Dir(repository), InitWorkTree(repository, "main")...)
	run.Run(repository, "git", "-c", "user.name=t", "-c", "user.email=t@example.invalid", "commit", "--quiet", "--allow-empty", "-m", "base")
	commit := run.Run(repository, "git", "rev-parse", "HEAD")
	run.Run(repository, "git", "update-ref", "refs/jj/keep/k0", commit)
	template := filepath.Join(repository, ".git")
	outside := Outside{Commit: commit, Tables: ReftableTables(t)}
	// pathNamed is the entry of GitLayout named name, failing the row where there is none.
	pathNamed := func(t *testing.T, name string) GitPath {
		t.Helper()
		for _, path := range GitLayout {
			if path.Name == name {
				return path
			}
		}
		t.Fatalf("GitLayout holds no %s", name)
		return GitPath{}
	}
	// file is the content of the regular file at path, failing the row for anything else.
	file := func(t *testing.T, path string) string {
		t.Helper()
		if info, err := os.Lstat(path); err != nil || !info.Mode().IsRegular() {
			t.Fatalf("%s is no regular file (%v, %v)", path, info, err)
		}
		content, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		return string(content)
	}
	// linksTo fails the row unless path is a symlink naming named.
	linksTo := func(t *testing.T, path, named string) {
		t.Helper()
		if got, err := os.Readlink(path); err != nil || got != named {
			t.Fatalf("%s names %q (%v), want a symlink to %s", path, got, err, named)
		}
	}
	for _, row := range []struct {
		name     string
		redirect Redirect
		check    func(t *testing.T, gitDir string, planted Planted)
	}{
		{"refs/jj/keep", LinkToDirectory, func(t *testing.T, gitDir string, planted Planted) {
			linksTo(t, planted.Path, planted.Outside)
			if got := file(t, filepath.Join(planted.Outside, "k0")); got != commit+"\n" {
				t.Fatalf("the moved keep ref holds %q", got)
			}
		}},
		{"modules", LinkToDirectory, func(t *testing.T, gitDir string, planted Planted) {
			linksTo(t, planted.Path, planted.Outside)
		}},
		{looseObjects, LinkToDirectory, func(t *testing.T, gitDir string, planted Planted) {
			if want := filepath.Join(gitDir, "objects", commit[:2]); planted.Path != want {
				t.Fatalf("the loose-object directory is %s, want %s", planted.Path, want)
			}
			if _, err := os.Lstat(filepath.Join(planted.Outside, commit[2:])); err != nil {
				t.Fatalf("the moved directory holds no object of the commit: %v", err)
			}
		}},
		{"HEAD", LinkToFile, func(t *testing.T, gitDir string, planted Planted) {
			linksTo(t, planted.Path, filepath.Join(planted.Outside, "target"))
			if got := file(t, filepath.Join(planted.Outside, "target")); got != "ref: refs/heads/main\n" {
				t.Fatalf("the moved HEAD holds %q", got)
			}
		}},
		{"shallow", LinkToFile, func(t *testing.T, gitDir string, planted Planted) {
			if got := file(t, filepath.Join(planted.Outside, "target")); got != commit+"\n" {
				t.Fatalf("the file a link to a missing path names holds %q, want the commit", got)
			}
		}},
		{"config", FIFOInPlace, func(t *testing.T, gitDir string, planted Planted) {
			if info, err := os.Lstat(planted.Path); err != nil || info.Mode()&fs.ModeNamedPipe == 0 {
				t.Fatalf("%s is no fifo (%v, %v)", planted.Path, info, err)
			}
			if got := file(t, filepath.Join(planted.Outside, "target")); !strings.Contains(got, "[core]") {
				t.Fatalf("the moved config holds %q", got)
			}
		}},
		{"commondir", CommonDirFile, func(t *testing.T, gitDir string, planted Planted) {
			common := filepath.Join(planted.Outside, "common")
			if got := file(t, planted.Path); got != common+"\n" {
				t.Fatalf("the commondir holds %q, want %s", got, common)
			}
			if got := file(t, filepath.Join(common, "refs", "jj", "keep", "k0")); got != commit+"\n" {
				t.Fatalf("the copy's keep ref holds %q", got)
			}
			if _, err := os.Lstat(filepath.Join(common, "packed-refs.lock")); err == nil {
				t.Fatal("the copy holds a packed-refs.lock at its top, which stops a pack there")
			}
		}},
		{"reftable", RefTableConfig, func(t *testing.T, gitDir string, planted Planted) {
			linksTo(t, planted.Path, planted.Outside)
			if want := filepath.Join(gitDir, "config"); planted.Named != want {
				t.Fatalf("the reftable configuration's refusal names %s, want %s", planted.Named, want)
			}
			if got := file(t, planted.Named); !strings.HasSuffix(got, refTableConfig) {
				t.Fatalf("the configuration holds %q, want it to end with %q", got, refTableConfig)
			}
			if got := file(t, filepath.Join(planted.Outside, "tables.list")); strings.Count(got, "\n") < 2 {
				t.Fatalf("the tables outside list %q, want more than one table", got)
			}
		}},
	} {
		t.Run(row.name+", "+row.redirect.String(), func(t *testing.T) {
			t.Parallel()
			gitDir := filepath.Join(t.TempDir(), ".git")
			CopyTree(t, template, gitDir)
			planted := outside.Plant(t, gitDir, pathNamed(t, row.name), row.redirect)
			row.check(t, gitDir, planted)
			held := Snapshot(t, planted.Outside)
			for _, decoy := range []string{"x.lock", "jj/keep/ref1", "refs/jj/keep/packed-refs.new", "objects/pack/tmp_pack_x", "pack/tmp_pack_x"} {
				if _, ok := held[decoy]; !ok {
					t.Errorf("the place outside holds no decoy %s", decoy)
				}
			}
		})
	}
}
