package workspace

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/daemon/internal/fixturegit"
	"github.com/cybermonklabs/legion/packages/daemon/internal/ghrepo"
	"github.com/cybermonklabs/legion/packages/daemon/internal/procgroup"
)

// newFormatReviewFixture is newReviewFixture with its shared clone in the given object format.
func newFormatReviewFixture(t *testing.T, format string) *reviewFixture {
	t.Helper()
	root := t.TempDir()
	ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(ws.Clone, 0o700); err != nil {
		t.Fatal(err)
	}
	f := &reviewFixture{t: t, root: root, ws: ws, git: fixturegit.CompiledGit(t), fixture: fixturegit.Isolated(t, root)}
	init := append(fixturegit.InitWorkTree("", "main"), "--object-format="+format)
	init[0] = f.git
	f.fixture.Run(ws.Clone, init...)
	return f
}

func formatDigits(t *testing.T, format string) int {
	t.Helper()
	switch format {
	case "sha1":
		return 40
	case "sha256":
		return 64
	}
	t.Fatalf("no object format %q", format)
	return 0
}

func TestAReviewReadsAndDiffsTheRecordedCommitsInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			f := newFormatReviewFixture(t, format)
			base := f.commit("base", map[string]string{"README.md": "readme\n", "docs/a.md": "a\n"})
			f.commit("intermediate", map[string]string{"docs/a.md": "intermediate\n"})
			head := f.commit("head", map[string]string{"notes.txt": "recorded\n", "docs/a.md": "a changed\n"})
			if digits := formatDigits(t, format); len(base) != digits || len(head) != digits {
				t.Fatalf("control: the %s clone's commits are %s and %s, want %d digits each", format, base, head, digits)
			}
			f.checkout(head)
			run := NewRunnerIn(procgroup.NoReaper, f.fixture.Env, CommandTimeout, map[string]string{"git": f.git})
			if err := PrepareReviewSnapshots(t.Context(), run, f.ws.Dir, base, head, ReviewOrigin{}); err != nil {
				t.Fatalf("prepare the recorded commits %s and %s: %v", base, head, err)
			}
			if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, "docs/a.md"); err != nil || string(data) != "a\n" {
				t.Errorf("review read of docs/a.md at the recorded base %s = %q, %v; want its recorded bytes", base, data, err)
			}
			if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "notes.txt"); err != nil || string(data) != "recorded\n" {
				t.Errorf("review read of notes.txt at %s = %q, %v; want its recorded bytes", head, data, err)
			}
			if data, err := ReadReviewFile(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head, "docs/a.md"); err != nil || string(data) != "a changed\n" {
				t.Errorf("review read of docs/a.md at %s = %q, %v; want its recorded bytes", head, data, err)
			}
			want := f.fixture.Out(f.ws.Clone, f.git, "ls-tree", "-r", "--name-only", head)
			if paths, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head); err != nil || string(paths) != want {
				t.Errorf("review listing at %s = %q, %v; want Git's %q", head, paths, err, want)
			}
			patch := f.ordinaryDiff(base, head)
			full, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, "")
			if err != nil || full.From != base || full.Full == "" || string(full.Patch) != patch {
				t.Errorf("full review diff = %+v, %v; want Git's diff from the merge base %s:\n%s", full, err, base, patch)
			}
			incremental, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, base, head, base)
			if err != nil || incremental.From != base || incremental.Full != "" || string(incremental.Patch) != patch {
				t.Errorf("incremental review diff from %s = %+v, %v; want Git's diff:\n%s", base, incremental, err, patch)
			}
		})
	}
}

func TestAReviewOfASHA256RepositoryRefusesBytesUnderAnotherObjectID(t *testing.T) {
	t.Parallel()
	f := newFormatReviewFixture(t, "sha256")
	head := f.commit("record", map[string]string{".github/template.md": "template\n", "a/b.txt": "b\n"})
	f.checkout(head)
	forged := f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+":.github")
	other, err := os.ReadFile(f.loose(f.fixture.Run(f.ws.Clone, f.git, "rev-parse", head+":a")))
	if err != nil {
		t.Fatal(err)
	}
	f.overwrite(forged, other)
	if ordinary := f.fixture.Out(f.ws.Clone, f.git, "ls-tree", "-r", "--name-only", head); !strings.Contains(ordinary, ".github/b.txt\n") {
		t.Fatalf("control: Git's listing over the forged tree is %q, want the forged .github/b.txt", ordinary)
	}
	if got, err := ReadReviewPaths(t.Context(), procgroup.NoReaper, f.git, f.ws.Dir, head); err == nil || !strings.Contains(err.Error(), forged) || !strings.Contains(err.Error(), "do not match its object ID") {
		t.Fatalf("review listing over the forged tree %s = %q, %v; want a refusal naming it", forged, got, err)
	}
}

func TestAReviewFetchesAHeadItsCloneLacksFromAnOriginInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			git := fixturegit.CompiledGit(t)
			fixture := fixturegit.Isolated(t, root)
			origin, work := filepath.Join(root, "origin.git"), filepath.Join(root, "work")
			fixture.Run(root, git, "init", "--quiet", "--bare", "--object-format="+format, "--initial-branch=main", origin)
			fixture.Run(root, git, "init", "--quiet", "--object-format="+format, "--initial-branch=main", work)
			commit := func(name, content string) string {
				if err := os.WriteFile(filepath.Join(work, name), []byte(content), 0o600); err != nil {
					t.Fatal(err)
				}
				fixture.Run(work, git, "add", "--", name)
				fixture.Run(work, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--quiet", "-m", "add "+name)
				return fixture.Run(work, git, "rev-parse", "HEAD")
			}
			base := commit("README.md", "readme\n")
			fixture.Run(work, git, "push", "--quiet", origin, "main")
			ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
			if err != nil {
				t.Fatal(err)
			}
			fixture.Run(root, git, "clone", "--quiet", "--no-local", origin, ws.Clone)
			fixture.Run(ws.Clone, git, "worktree", "add", "--quiet", "--detach", ws.Dir, base)
			head := commit("review.txt", "reviewed\n")
			fixture.Run(work, git, "push", "--quiet", origin, "HEAD:refs/heads/review")
			if digits := formatDigits(t, format); len(head) != digits {
				t.Fatalf("control: the %s origin's head is %s, want %d digits", format, head, digits)
			}
			if _, err := fixture.Try(ws.Clone, git, "cat-file", "-e", head); err == nil {
				t.Fatalf("control: the shared clone holds %s, so the preparation would fetch nothing", head)
			}
			run := NewRunnerIn(procgroup.NoReaper, fixture.Env, CommandTimeout, map[string]string{"git": git})
			fetch := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
			if err := PrepareReviewSnapshots(t.Context(), run, ws.Dir, base, head, fetch); err != nil {
				t.Fatalf("prepare a review of %s, which the clone lacks, from the %s origin: %v", head, format, err)
			}
			diff, err := ReadReviewPullDiff(t.Context(), procgroup.NoReaper, git, ws.Dir, base, head, "")
			if err != nil || diff.From != base || !strings.Contains(string(diff.Patch), "+reviewed\n") {
				t.Fatalf("review diff after the fetch = %+v, %v; want review.txt added from %s", diff, err, base)
			}
		})
	}
}

// objectFiles lists every file under a clone's objects directory with its size, so a test can say
// that a refused preparation wrote nothing there.
func objectFiles(t *testing.T, gitDir string) map[string]int64 {
	t.Helper()
	files := map[string]int64{}
	root := filepath.Join(gitDir, "objects")
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil || entry.IsDir() {
			return err
		}
		info, err := entry.Info()
		if err != nil {
			return err
		}
		files[strings.TrimPrefix(path, root)] = info.Size()
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return files
}

func TestAReviewRefusesIDsOfAnotherFormatThanItsCloneBeforeItFetches(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct{ origin, clone string }{{"sha256", "sha1"}, {"sha1", "sha256"}} {
		t.Run(tc.origin+" ids into a "+tc.clone+" clone", func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			git := fixturegit.CompiledGit(t)
			fixture := fixturegit.Isolated(t, root)
			init := func(format, dir string, bare bool) {
				args := []string{git, "init", "--quiet", "--object-format=" + format, "--initial-branch=main"}
				if bare {
					args = append(args, "--bare")
				}
				fixture.Run(root, append(args, dir)...)
			}
			commit := func(work, name string) string {
				if err := os.WriteFile(filepath.Join(work, name), []byte(name+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
				fixture.Run(work, git, "add", "--", name)
				fixture.Run(work, git, "-c", "user.name=Fixture", "-c", "user.email=fixture@example.com", "commit", "--quiet", "-m", "add "+name)
				return fixture.Run(work, git, "rev-parse", "HEAD")
			}
			origin, work := filepath.Join(root, "origin.git"), filepath.Join(root, "work")
			init(tc.origin, origin, true)
			init(tc.origin, work, false)
			base := commit(work, "README.md")
			head := commit(work, "review.txt")
			fixture.Run(work, git, "push", "--quiet", origin, "main", "HEAD:refs/heads/review")

			cloneOrigin, cloneWork := filepath.Join(root, "clone-origin.git"), filepath.Join(root, "clone-work")
			init(tc.clone, cloneOrigin, true)
			init(tc.clone, cloneWork, false)
			own := commit(cloneWork, "own.txt")
			fixture.Run(cloneWork, git, "push", "--quiet", cloneOrigin, "main")
			ws, err := Location(root, ghrepo.MustParse("example/review"), "LEGION-1")
			if err != nil {
				t.Fatal(err)
			}
			fixture.Run(root, git, "clone", "--quiet", "--no-local", cloneOrigin, ws.Clone)
			fixture.Run(ws.Clone, git, "worktree", "add", "--quiet", "--detach", ws.Dir, own)
			if got := fixture.Run(ws.Clone, git, "rev-parse", "--show-object-format"); got != tc.clone {
				t.Fatalf("control: the shared clone stores %s objects, want %s", got, tc.clone)
			}
			gitDir := filepath.Join(ws.Clone, ".git")
			before := objectFiles(t, gitDir)

			run := NewRunnerIn(procgroup.NoReaper, fixture.Env, CommandTimeout, map[string]string{"git": git})
			fetch := ReviewOrigin{URL: origin, credential: func() (remote, error) { return remote{}, nil }}
			err = PrepareReviewObjects(t.Context(), run, ws.Dir, base, head, fetch)
			if err == nil || !strings.Contains(err.Error(), "stores "+tc.clone+" objects") || !strings.Contains(err.Error(), tc.origin) {
				t.Fatalf("prepare a review of %s ids in a %s clone = %v; want a refusal naming both formats", tc.origin, tc.clone, err)
			}
			if after := objectFiles(t, gitDir); !reflect.DeepEqual(after, before) {
				t.Fatalf("the refused preparation changed the clone's objects from %v to %v; want nothing written", before, after)
			}
			if out, err := fixture.Try(ws.Clone, git, "fsck", "--no-progress"); err != nil {
				t.Fatalf("git fsck of the clone after the refusal: %v: %s", err, out)
			}
		})
	}
}
