package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func unreadableOwnEntry(t *testing.T) (located Workspace, entry, want string) {
	t.Helper()
	located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
	if err != nil {
		t.Fatal(err)
	}
	entry = filepath.Join(located.Clone, ".git", "worktrees", "infra-1")
	for _, dir := range []string{entry, located.Dir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pointer := filepath.Join(located.Dir, ".git")
	if err := os.WriteFile(pointer, []byte("gitdir: "+entry+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitdir := filepath.Join(entry, "gitdir")
	if err := os.WriteFile(gitdir, []byte(pointer+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(gitdir, 0); err != nil {
		t.Fatal(err)
	}
	if file, err := os.Open(gitdir); err == nil {
		_ = file.Close()
		t.Fatalf("%s is readable at mode 000, so this row would prove nothing (is the test running as root?)", gitdir)
	}
	return located, entry, "the git worktree entry " + entry + ", which " + pointer + " names, cannot be read: open " + gitdir + ": permission denied"
}

func TestLockGitWorktreeRefusesItsEntryWhenItsGitdirCannotBeRead(t *testing.T) {
	t.Parallel()
	located, entry, want := unreadableOwnEntry(t)
	want += "; provisioning cannot lock it. Remove the workspace so the next provisioning adds it again"
	err := lockGitWorktree(located.Clone, located.Dir)
	if err == nil || err.Error() != want {
		t.Fatalf("lockGitWorktree answered %v, want %q", err, want)
	}
	if _, err := os.Lstat(filepath.Join(entry, "locked")); !os.IsNotExist(err) {
		t.Fatalf("lockGitWorktree wrote a lock into an entry it could not read (%v)", err)
	}
}

func TestRemoveGitWorktreeRefusesItsEntryWhenItsGitdirCannotBeRead(t *testing.T) {
	t.Parallel()
	located, entry, want := unreadableOwnEntry(t)
	err := removeGitWorktree(located.Clone, located.Dir)
	if err == nil || err.Error() != want {
		t.Fatalf("removeGitWorktree answered %v, want %q", err, want)
	}
	if _, err := os.Lstat(entry); err != nil {
		t.Fatalf("removeGitWorktree removed an entry it could not read (%v)", err)
	}
}

func TestRestoreGitWorktreeAnswersAPointerThatIsAFifo(t *testing.T) {
	t.Parallel()
	located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
	if err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{filepath.Join(located.Clone, ".git", "worktrees"), located.Dir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	pointer := filepath.Join(located.Dir, ".git")
	if err := syscall.Mkfifo(pointer, 0o644); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- restoreGitWorktree(context.Background(), NewRunner(procgroup.NoReaper, testTimeout, testTools(t)), located, func(string) {})
	}()
	err = testwait.Receive(t, "restoreGitWorktree over the fifo "+pointer, done)
	if err == nil {
		t.Fatalf("restoreGitWorktree answered nil for a pointer that is a fifo, want the reason it holds no pointer git wrote")
	}
}

type worktreesToFifo struct {
	worktrees string
}

func (worktreesToFifo) Timeout() time.Duration { return testTimeout }

func (r worktreesToFifo) Run(_ context.Context, command Command) (Result, error) {
	if command.Argv[0] == "jj" {
		return restoreJJ(command)
	}
	if !slices.Contains(command.Argv, "read-tree") {
		return Result{}, errors.New("worktreesToFifo runs only jj reads and git read-tree")
	}
	if err := os.Rename(r.worktrees, r.worktrees+".aside"); err != nil {
		return Result{}, err
	}
	if err := syscall.Mkfifo(r.worktrees, 0o644); err != nil {
		return Result{}, err
	}
	return Result{ExitCode: 1, Stderr: "fatal: not a git repository"}, nil
}

func TestRestoreGitWorktreeAnswersWorktreesSwappedForAFifo(t *testing.T) {
	t.Parallel()
	located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
	if err != nil {
		t.Fatal(err)
	}
	worktrees := filepath.Join(located.Clone, ".git", "worktrees")
	for _, dir := range []string{worktrees, located.Dir} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(filepath.Join(located.Dir, ".git"), []byte("gitdir: "+filepath.Join(worktrees, "infra-1")+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	resolved, err := filepath.EvalSymlinks(worktrees)
	if err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() {
		done <- restoreGitWorktree(context.Background(), worktreesToFifo{worktrees: resolved}, located, func(string) {})
	}()
	err = testwait.Receive(t, "restoreGitWorktree with "+resolved+" swapped for a fifo", done)
	if err == nil || !strings.Contains(err.Error(), "read-tree") {
		t.Fatalf("restoreGitWorktree answered %v, want the failure of its git read-tree", err)
	}
}

type gitDirAway struct {
	clone, away string
}

func (gitDirAway) Timeout() time.Duration { return testTimeout }

func (r gitDirAway) Run(_ context.Context, command Command) (Result, error) {
	switch {
	case command.Argv[0] == "jj":
		if r.away != "" && slices.Contains(command.Argv, "op") {
			gitDir := filepath.Join(r.clone, ".git")
			if err := os.Rename(gitDir, gitDir+".aside"); err != nil {
				return Result{}, err
			}
			if err := os.Symlink(r.away, gitDir); err != nil {
				return Result{}, err
			}
		}
		return restoreJJ(command)
	case slices.Contains(command.Argv, "read-tree"):
		return Result{}, nil
	}
	return Result{}, errors.New("gitDirAway runs only jj reads and git read-tree")
}

func restoreJJ(command Command) (Result, error) {
	switch {
	case slices.Contains(command.Argv, "op"):
		return Result{Stdout: "operation\n"}, nil
	case slices.Contains(command.Argv, "operation"):
		return Result{Stdout: `view_id: ViewId("view"),`}, nil
	case slices.Contains(command.Argv, "view"):
		return Result{Stdout: "git_heads: {},\n"}, nil
	case slices.Contains(command.Argv, "log"):
		return Result{Stdout: strings.Repeat("a", 40) + "\n"}, nil
	}
	return Result{}, fmt.Errorf("unexpected jj arguments: %v", command.Argv)
}

func TestRestoreGitWorktreeRefusesAGitDirectorySymlinkedAway(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		whileJJ bool
	}{
		{name: "planted before the restore"},
		{name: "swapped in while jj runs", whileJJ: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			located, err := Location(t.TempDir(), ghrepo.MustParse("acme/widgets"), "infra-1")
			if err != nil {
				t.Fatal(err)
			}
			gitDir := filepath.Join(located.Clone, ".git")
			away := filepath.Join(t.TempDir(), "away")
			for _, dir := range []string{filepath.Join(gitDir, "worktrees"), away, located.Dir} {
				if err := os.MkdirAll(dir, 0o755); err != nil {
					t.Fatal(err)
				}
			}
			if err := os.WriteFile(filepath.Join(located.Dir, ".git"), []byte("gitdir: "+filepath.Join(gitDir, "worktrees", "infra-1")+"\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			run := gitDirAway{clone: located.Clone}
			if row.whileJJ {
				run.away = away
			} else {
				if err := os.Mkdir(filepath.Join(away, "worktrees"), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.Rename(gitDir, gitDir+".aside"); err != nil {
					t.Fatal(err)
				}
				if err := os.Symlink(away, gitDir); err != nil {
					t.Fatal(err)
				}
			}
			err = restoreGitWorktree(context.Background(), run, located, func(string) {})
			if want := gitDir + " is a symlink"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("restoreGitWorktree answered %v, want a refusal saying %q", err, want)
			}
			planted := []string{away}
			if !row.whileJJ {
				planted = append(planted, filepath.Join(away, "worktrees"))
			}
			var made []string
			if walkErr := filepath.WalkDir(away, func(path string, _ os.DirEntry, err error) error {
				if err == nil && !slices.Contains(planted, path) {
					made = append(made, path)
				}
				return err
			}); walkErr != nil {
				t.Fatal(walkErr)
			}
			if len(made) != 0 {
				t.Fatalf("the restore made %v under %s, where the clone's .git was linked", made, away)
			}
		})
	}
}

func excludeClone(t *testing.T) (clone, exclude string) {
	t.Helper()
	clone = filepath.Join(t.TempDir(), "widgets")
	if err := os.MkdirAll(filepath.Join(clone, ".git", "info"), 0o755); err != nil {
		t.Fatal(err)
	}
	return clone, filepath.Join(clone, ".git", "info", "exclude")
}

func excludeWithin(t *testing.T, clone string) error {
	t.Helper()
	done := make(chan error, 1)
	go func() { done <- excludeCodegraphDirectory(clone) }()
	return testwait.Receive(t, "excludeCodegraphDirectory("+clone+")", done)
}

func TestExcludeCodegraphDirectoryRefusesAFifo(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		writer bool
	}{
		{name: "nobody holds it"},
		{name: "a writer holds it open", writer: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			clone, exclude := excludeClone(t)
			if err := syscall.Mkfifo(exclude, 0o600); err != nil {
				t.Fatal(err)
			}
			var held *os.File
			if row.writer {
				var err error
				if held, err = os.OpenFile(exclude, os.O_RDWR, 0); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() { _ = held.Close() })
			}
			err := excludeWithin(t, clone)
			if want := exclude + " is a fifo"; err == nil || !strings.Contains(err.Error(), want) {
				t.Fatalf("excludeCodegraphDirectory answered %v, want a refusal saying %q", err, want)
			}
			if info, err := os.Lstat(exclude); err != nil || info.Mode()&os.ModeNamedPipe == 0 {
				t.Fatalf("the fifo %s is no longer there as it was (%v, %v)", exclude, info, err)
			}
		})
	}
}

func TestExcludeCodegraphDirectoryRefusesASymlink(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		link func(t *testing.T, clone, outside string) string
	}{
		{name: "the exclude file", link: func(t *testing.T, clone, outside string) string {
			link := filepath.Join(clone, ".git", "info", "exclude")
			if err := os.Symlink(filepath.Join(outside, "exclude"), link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
		{name: "its info directory", link: func(t *testing.T, clone, outside string) string {
			link := filepath.Join(clone, ".git", "info")
			if err := os.Remove(link); err != nil {
				t.Fatal(err)
			}
			if err := os.Symlink(outside, link); err != nil {
				t.Fatal(err)
			}
			return link
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			clone, _ := excludeClone(t)
			outside := t.TempDir()
			target := filepath.Join(outside, "exclude")
			const before = "# a file outside the clone\n"
			if err := os.WriteFile(target, []byte(before), 0o600); err != nil {
				t.Fatal(err)
			}
			link := row.link(t, clone, outside)
			err := excludeWithin(t, clone)
			if want := link + " is a symlink"; err == nil || !strings.Contains(err.Error(), want) {
				t.Errorf("excludeCodegraphDirectory answered %v, want a refusal saying %q", err, want)
			}
			if body, err := os.ReadFile(target); err != nil || string(body) != before {
				t.Fatalf("%s, outside the clone, now holds %q (%v), want %q", target, body, err, before)
			}
		})
	}
}

func TestExcludeCodegraphDirectoryRefusesAFileLargerThanItsBound(t *testing.T) {
	t.Parallel()
	clone, exclude := excludeClone(t)
	if err := os.WriteFile(exclude, []byte(strings.Repeat("a", excludeLimit+1)), 0o600); err != nil {
		t.Fatal(err)
	}
	err := excludeWithin(t, clone)
	if want := fmt.Sprintf("%s is larger than %d bytes", exclude, excludeLimit); err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("excludeCodegraphDirectory answered %v, want a refusal saying %q", err, want)
	}
	if info, err := os.Stat(exclude); err != nil || info.Size() != excludeLimit+1 {
		t.Fatalf("%s changed (%v, %v)", exclude, info, err)
	}
}

func TestExcludeCodegraphDirectoryAppendsToAnOrdinaryFile(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		plant   func(t *testing.T, exclude string)
		want    string
		infoNew bool
	}{
		{name: "no info directory", plant: func(t *testing.T, exclude string) {
			if err := os.Remove(filepath.Dir(exclude)); err != nil {
				t.Fatal(err)
			}
		}, want: ".codegraph/\n", infoNew: true},
		{name: "no exclude file", plant: func(*testing.T, string) {}, want: ".codegraph/\n"},
		{name: "a last line with no newline", plant: func(t *testing.T, exclude string) {
			if err := os.WriteFile(exclude, []byte("*.log\nbuild"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: "*.log\nbuild\n.codegraph/\n"},
		{name: "the line already there", plant: func(t *testing.T, exclude string) {
			if err := os.WriteFile(exclude, []byte("*.log\n.codegraph/\nbuild\n"), 0o644); err != nil {
				t.Fatal(err)
			}
		}, want: "*.log\n.codegraph/\nbuild\n"},
	} {
		t.Run(row.name, func(t *testing.T) {
			clone, exclude := excludeClone(t)
			row.plant(t, exclude)
			for range 2 {
				if err := excludeWithin(t, clone); err != nil {
					t.Fatalf("excludeCodegraphDirectory: %v", err)
				}
			}
			body, err := os.ReadFile(exclude)
			if err != nil || string(body) != row.want {
				t.Fatalf("%s holds %q (%v), want %q", exclude, body, err, row.want)
			}
			if row.name == "no exclude file" || row.infoNew {
				if info, err := os.Stat(exclude); err != nil || info.Mode().Perm() != 0o600 {
					t.Errorf("%s was made as %v (%v), want mode 0600", exclude, info, err)
				}
			}
			if row.infoNew {
				if info, err := os.Stat(filepath.Dir(exclude)); err != nil || info.Mode().Perm() != 0o700 {
					t.Errorf("%s was made as %v (%v), want mode 0700", filepath.Dir(exclude), info, err)
				}
			}
		})
	}
}

func TestGitHeadInViewReturnsErrorOnUnexpectedFormAndFalseOnlyWhenAbsent(t *testing.T) {
	t.Parallel()
	commit := strings.Repeat("a", 40)
	const sha256Head = "99410e9f41375078ef1d462c3ed99040bd3dbb9cd40940597a2907b9c0c3d361"
	resolvedView := func(id string) string {
		return "View {\n    git_heads: {\n        WorkspaceNameBuf(\n            \"widgets-42.d\",\n        ): Resolved(\n            Some(\n                CommitId(\n                    \"" + id + "\",\n                ),\n            ),\n        ),\n    },\n}\n"
	}
	for _, tc := range []struct {
		name    string
		view    string
		ws      string
		want    string
		wantOK  bool
		wantErr bool
	}{
		{
			name:   "resolved commit for workspace",
			ws:     "widgets-42.d",
			view:   resolvedView(commit),
			want:   commit,
			wantOK: true,
		},
		{
			name:   "resolved SHA-256 commit for workspace",
			ws:     "widgets-42.d",
			view:   resolvedView(sha256Head),
			want:   sha256Head,
			wantOK: true,
		},
		{
			name:   "empty inline git_heads map",
			ws:     "widgets-42.d",
			view:   "View {\n    git_heads: {},\n}\n",
			wantOK: false,
		},
		{
			name:   "empty multiline git_heads map",
			ws:     "widgets-42.d",
			view:   "View {\n    git_heads: {\n    },\n}\n",
			wantOK: false,
		},
		{
			name:   "map holds only another workspace",
			ws:     "widgets-42.d",
			view:   "View {\n    git_heads: {\n        WorkspaceNameBuf(\n            \"other\",\n        ): Resolved(\n            Some(\n                CommitId(\n                    \"" + commit + "\",\n                ),\n            ),\n        ),\n    },\n    wc_commit_ids: {\n        WorkspaceNameBuf(\n            \"widgets-42.d\",\n        ): CommitId(\n            \"" + commit + "\",\n        ),\n    },\n}\n",
			wantOK: false,
		},
		{
			name:    "no git_heads field at all",
			ws:      "widgets-42.d",
			view:    "View {\n    wc_commit_ids: {},\n}\n",
			wantErr: true,
		},
		{
			name:    "unclosed git_heads map",
			ws:      "widgets-42.d",
			view:    "View {\n    git_heads: {\n        WorkspaceNameBuf(\n            \"other\",\n        ): Resolved(\n",
			wantErr: true,
		},
		{
			name:    "entry under name is truncated",
			ws:      "widgets-42.d",
			view:    "View {\n    git_heads: {\n        WorkspaceNameBuf(\n            \"widgets-42.d\",\n        ): Resolved(\n",
			wantErr: true,
		},
		{
			name:    "entry under name has unexpected shape",
			ws:      "widgets-42.d",
			view:    "View {\n    git_heads: {\n        WorkspaceNameBuf(\n            \"widgets-42.d\",\n        ): Resolved(\n            None,\n        ),\n    },\n}\n",
			wantErr: true,
		},
		{
			name:    "entry under name has unquoted commit line",
			ws:      "widgets-42.d",
			view:    "View {\n    git_heads: {\n        WorkspaceNameBuf(\n            \"widgets-42.d\",\n        ): Resolved(\n            Some(\n                CommitId(\n                    " + commit + ",\n                ),\n            ),\n        ),\n    },\n}\n",
			wantErr: true,
		},
		{
			name:    "entry under name holds non-commit id",
			ws:      "widgets-42.d",
			view:    "View {\n    git_heads: {\n        WorkspaceNameBuf(\n            \"widgets-42.d\",\n        ): Resolved(\n            Some(\n                CommitId(\n                    \"not-a-commit\",\n                ),\n            ),\n        ),\n    },\n}\n",
			wantErr: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, ok, err := gitHeadInView(tc.view, tc.ws)
			if (err != nil) != tc.wantErr {
				t.Fatalf("gitHeadInView(%s) err = %v, wantErr %t", tc.name, err, tc.wantErr)
			}
			if ok != tc.wantOK || got != tc.want {
				t.Fatalf("gitHeadInView(%s) = %q, %t; want %q, %t", tc.name, got, ok, tc.want, tc.wantOK)
			}
		})
	}
}
