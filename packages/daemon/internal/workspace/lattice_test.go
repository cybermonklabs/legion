package workspace

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"
)

func makeLatticeLayout(t *testing.T) string {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "workspaces/acme/widgets/demo-1")
	store := filepath.Join(dir, ".jj/repo/store")
	if err := os.MkdirAll(store, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store, "lattice.toml"), []byte("repo = \"acme/widgets\"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func TestLatticeWorkspaceGuard(t *testing.T) {
	t.Parallel()
	dir := makeLatticeLayout(t)
	ws, err := WorkspaceOf(dir)
	if err != nil || ws.Dir != dir || ws.Repo.String() != "acme/widgets" {
		t.Fatalf("WorkspaceOf(%s) = %+v, %v", dir, ws, err)
	}
	if err := GuardJJ(dir); err != nil {
		t.Fatal(err)
	}
	store := filepath.Join(dir, ".jj/repo/store")
	marker := filepath.Join(store, "lattice.toml")
	if err := os.Remove(marker); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/dev/null", marker); err != nil {
		t.Fatal(err)
	}
	if err := GuardJJ(dir); err == nil {
		t.Fatal("GuardJJ allowed a symlink as the Lattice store marker")
	}
}

func TestLatticeWorkReadUsesLatticeAndOriginBookmarks(t *testing.T) {
	t.Parallel()
	dir := makeLatticeLayout(t)
	held, work := strings.Repeat("a", 64), strings.Repeat("b", 64)
	heldGit, mergedGit, merged := strings.Repeat("c", 40), strings.Repeat("d", 40), strings.Repeat("e", 64)
	run := func(args ...string) (string, error) {
		switch {
		case slices.Contains(args, "map-ids") && slices.Contains(args, "native"):
			return "", &commandExit{result: Result{ExitCode: 4, Stdout: held + " " + heldGit + "\n" + work + " -\n"}}
		case slices.Contains(args, "map-ids") && slices.Contains(args, "git") && slices.Contains(args, mergedGit):
			return mergedGit + " " + merged, nil
		case !slices.Contains(args, "log"):
			return "", fmt.Errorf("unexpected read %q", args)
		case slices.Contains(args, `commit_id ++ " " ++ empty`):
			return held + " false", nil
		case slices.ContainsFunc(args, func(arg string) bool { return strings.HasPrefix(arg, "@ & ") }):
			if strings.Contains(strings.Join(args, " "), `remote_bookmarks(remote=exact:"lattice")`) {
				return held, nil
			}
		case slices.Contains(args, "--config-file"):
			body, err := os.ReadFile(args[slices.Index(args, "--config-file")+1])
			if err != nil {
				return "", err
			}
			if strings.Contains(string(body), `remote_bookmarks(remote=exact:\"lattice\")`) && strings.Contains(string(body), `remote_bookmarks(remote=exact:\"origin\")`) && strings.Contains(string(body), "commit_id("+merged+")") {
				return work, nil
			}
			return held + "\n" + work, nil
		}
		return "", nil
	}
	if got, changed, unpushed, err := ReadWork(run, "jj", dir, t.TempDir(), []string{mergedGit}); err != nil || got != heldGit || changed || !slices.Equal(unpushed, []string{work}) {
		t.Errorf("ReadWork = %s, %t, %v, %v", got, changed, unpushed, err)
	}
	if changed, count, err := ReadReleaseWork(run, "jj", dir, `description(exact:"session work")`, []string{mergedGit}); err != nil || changed || count != 1 {
		t.Errorf("ReadReleaseWork = %t, %d, %v", changed, count, err)
	}
}

func TestLatticeReleaseReadRecognizesAnEarlierPublishedHead(t *testing.T) {
	t.Parallel()
	dir := makeLatticeLayout(t)
	gitID := strings.Repeat("d", 40)
	merged := strings.Repeat("e", 64)
	held := strings.Repeat("a", 64)
	pair := filepath.Join(dir, ".jj/repo/legion-published", gitID, merged)
	if err := os.MkdirAll(filepath.Dir(pair), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(pair, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) (string, error) {
		switch {
		case slices.Contains(args, "map-ids"):
			return "", &commandExit{result: Result{ExitCode: 4, Stdout: gitID + " -\n"}}
		case !slices.Contains(args, "log"):
			return "", fmt.Errorf("unexpected read %q", args)
		case slices.Contains(args, `commit_id ++ " " ++ empty`):
			return held + " true", nil
		case slices.Contains(args, "--config-file"):
			body, err := os.ReadFile(args[slices.Index(args, "--config-file")+1])
			if err != nil || strings.Contains(string(body), "commit_id("+merged+")") {
				return "", err
			}
			return merged, nil
		}
		return "", nil
	}
	if changed, count, err := ReadReleaseWork(run, "jj", dir, "", []string{gitID}); err != nil || changed || count != 0 {
		t.Errorf("restored release read = %t, %d, %v, want zero work after the pull request merged", changed, count, err)
	}
	if changed, count, err := ReadReleaseWork(run, "jj", dir, "", nil); err != nil || changed || count != 1 {
		t.Errorf("release read without merged head = %t, %d, %v, want one unpublished commit", changed, count, err)
	}
}

func TestLatticeTaskCopySharesTheIssueRepository(t *testing.T) {
	t.Parallel()
	dir := makeLatticeLayout(t)
	copy := dir + ".part"
	id := strings.Repeat("a", 64)
	var added []string
	run := latticeTaskRunner(func(c Command) (Result, error) {
		if c.Argv[0] != "jj" || slices.Contains(c.Argv, "git") {
			return Result{}, fmt.Errorf("a Git step ran: %q", c.Argv)
		}
		switch {
		case slices.Contains(c.Argv, "list") && slices.Contains(c.Argv, "bookmark"):
			return Result{Stdout: "local|1|0|0|" + id + "|\n"}, nil
		case slices.Contains(c.Argv, "add") && slices.Contains(c.Argv, "workspace"):
			added = slices.Clone(c.Argv)
			if err := os.MkdirAll(filepath.Join(copy, ".jj"), 0o700); err != nil {
				return Result{}, err
			}
			return Result{}, os.WriteFile(filepath.Join(copy, ".jj/repo"), []byte(filepath.Join(dir, ".jj/repo")), 0o600)
		}
		return Result{}, nil
	})
	ws, err := ProvisionTask(t.Context(), t.Context(), run, dir, "legion/DEMO-1.part", func(line string) { t.Log(line) })
	if err != nil {
		t.Fatal(err)
	}
	if ws.Dir != copy || !slices.Contains(added, copy) || !slices.Contains(added, "demo-1.part") || !slices.Contains(added, dir) {
		t.Fatalf("task = %+v, workspace add = %q", ws, added)
	}
	if err := GuardJJ(copy); err != nil {
		t.Fatal(err)
	}
}

func TestLatticeTaskRestoreEditsTheRecordedCommit(t *testing.T) {
	t.Parallel()
	dir := makeLatticeLayout(t)
	ws, err := layoutWorkspace(dir)
	if err != nil {
		t.Fatal(err)
	}
	copy := dir + ".part"
	id := strings.Repeat("b", 64)
	var edited []string
	run := latticeTaskRunner(func(c Command) (Result, error) {
		switch {
		case slices.Contains(c.Argv, `present("demo-1.part"@)`):
			return Result{Stdout: id}, nil
		case slices.Contains(c.Argv, "workspace") && slices.Contains(c.Argv, "add"):
			if err := os.MkdirAll(filepath.Join(copy, ".jj"), 0o700); err != nil {
				return Result{}, err
			}
			return Result{}, os.WriteFile(filepath.Join(copy, ".jj/repo"), []byte(filepath.Join(dir, ".jj/repo")), 0o600)
		case slices.Contains(c.Argv, "edit"):
			edited = slices.Clone(c.Argv)
		}
		return Result{}, nil
	})
	root := stateDirOf(dir)
	request := Request{Repo: ws.Repo, Issue: "DEMO-1", StateDir: root, Source: FromGitHub(func() (string, error) { return "ghs_fixture", nil }, t.TempDir()), Log: func(line string) { t.Log(line) }}
	if err := RestoreTaskCopies(t.Context(), run, request, ws, []string{"legion/DEMO-1.part"}); err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(edited, "commit_id("+id+")") || !slices.Contains(edited, copy) {
		t.Fatalf("task restore edit = %q, want %s in %s", edited, id, copy)
	}
}

// latticeTaskAtFixture is a Lattice issue workspace whose commands a test records. A `jj workspace
// add` makes the task copy's layout. The issue workspace has the shape the worker shim sends
// (cmd/legion/worker_shim_host.go workspaceOf): no Lattice flag.
type latticeTaskAtFixture struct {
	issue    Workspace
	copy     string
	commands [][]string
}

func newLatticeTaskAtFixture(t *testing.T) *latticeTaskAtFixture {
	t.Helper()
	dir := makeLatticeLayout(t)
	issue, err := WorkspaceOf(dir)
	if err != nil || !issue.Lattice {
		t.Fatalf("the issue workspace %s = %+v, %v; want a Lattice workspace", dir, issue, err)
	}
	sent := Workspace{Dir: issue.Dir, Bookmark: issue.Bookmark, Clone: issue.Clone, Repo: issue.Repo, DefaultBranch: issue.DefaultBranch}
	return &latticeTaskAtFixture{issue: sent, copy: dir + ".part"}
}

func (f *latticeTaskAtFixture) makeCopy() error {
	if err := os.MkdirAll(filepath.Join(f.copy, ".jj"), 0o700); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(f.copy, ".jj/repo"), []byte(filepath.Join(f.issue.Dir, ".jj/repo")), 0o600)
}

func (f *latticeTaskAtFixture) ran(verbs ...string) bool {
	return slices.ContainsFunc(f.commands, func(argv []string) bool {
		return !slices.ContainsFunc(verbs, func(verb string) bool { return !slices.Contains(argv, verb) })
	})
}

func (f *latticeTaskAtFixture) open(ctx context.Context, t *testing.T, run Runner, revision string) (Workspace, error) {
	t.Helper()
	return ProvisionTaskAt(ctx, run, f.issue, "legion/DEMO-1.part", revision, func(line string) { t.Log(line) }, nil, ReviewOrigin{})
}

func TestLatticeTaskAtRefusesAnIssueCheckoutThatNamesAnotherClone(t *testing.T) {
	t.Parallel()
	f := newLatticeTaskAtFixture(t)
	ordinary, err := locationOf(f.issue.Dir)
	if err != nil {
		t.Fatal(err)
	}
	f.issue.Clone = ordinary.Clone
	run := latticeTaskRunner(func(c Command) (Result, error) {
		f.commands = append(f.commands, slices.Clone(c.Argv))
		return Result{}, nil
	})
	if _, err := f.open(t.Context(), t, run, strings.Repeat("d", 40)); err == nil || !strings.Contains(err.Error(), "invalid issue checkout") {
		t.Fatalf("a Lattice issue checkout that names the Git clone %s = %v; want it refused as invalid", ordinary.Clone, err)
	}
	if len(f.commands) != 0 {
		t.Errorf("the refused checkout ran %q", f.commands)
	}
}

func TestLatticeTaskAtReopensAnExistingCopyWithItsOwnWork(t *testing.T) {
	t.Parallel()
	for _, revision := range []string{"", strings.Repeat("d", 40)} {
		f := newLatticeTaskAtFixture(t)
		if err := f.makeCopy(); err != nil {
			t.Fatal(err)
		}
		work := filepath.Join(f.copy, "work.txt")
		if err := os.WriteFile(work, []byte("an edit nobody saved"), 0o600); err != nil {
			t.Fatal(err)
		}
		run := latticeTaskRunner(func(c Command) (Result, error) {
			f.commands = append(f.commands, slices.Clone(c.Argv))
			return Result{}, nil
		})
		opened, err := f.open(t.Context(), t, run, revision)
		if err != nil || opened.Dir != f.copy {
			t.Fatalf("reopening the existing Lattice task copy with revision %q = %+v, %v; want %s with its own work", revision, opened, err, f.copy)
		}
		if body, err := os.ReadFile(work); err != nil || string(body) != "an edit nobody saved" {
			t.Errorf("revision %q: the reopened copy's edit = %q, %v; want it unchanged", revision, body, err)
		}
		for _, verbs := range [][]string{{"workspace", "add"}, {"edit"}, {"new"}, {"map-ids"}, {"bookmark", "create"}} {
			if f.ran(verbs...) {
				t.Errorf("revision %q: reopening the existing copy ran %q: %q", revision, verbs, f.commands)
			}
		}
	}
}

func TestLatticeTaskAtRefusesAMissingCopyWithNoRevisionAsUnavailable(t *testing.T) {
	t.Parallel()
	f := newLatticeTaskAtFixture(t)
	run := latticeTaskRunner(func(c Command) (Result, error) {
		f.commands = append(f.commands, slices.Clone(c.Argv))
		return Result{}, nil
	})
	_, err := f.open(t.Context(), t, run, "")
	var unavailable *TaskCheckoutUnavailable
	if !errors.As(err, &unavailable) {
		t.Fatalf("reopening a missing Lattice task copy = %v; want a TaskCheckoutUnavailable, which the shim reports as the missing head", err)
	}
	if _, statErr := os.Lstat(f.copy); !errors.Is(statErr, os.ErrNotExist) {
		t.Errorf("the refused reopen left %s (%v)", f.copy, statErr)
	}
	if f.ran("workspace", "add") || f.ran("bookmark") || f.ran("lattice", "fetch") {
		t.Errorf("the refused reopen ran %q", f.commands)
	}
	cancelled, cancel := context.WithCancel(t.Context())
	cancel()
	if _, err := f.open(cancelled, t, run, ""); err == nil || errors.As(err, &unavailable) {
		t.Errorf("a cancelled reopen = %v; want the cancellation, not an unavailable checkout", err)
	}
}

func TestLatticeTaskAtMakesAMissingCopyAtTheRequestedRevision(t *testing.T) {
	t.Parallel()
	f := newLatticeTaskAtFixture(t)
	github, native := strings.Repeat("d", 40), strings.Repeat("e", 64)
	var added []string
	run := latticeTaskRunner(func(c Command) (Result, error) {
		f.commands = append(f.commands, slices.Clone(c.Argv))
		switch {
		case c.Argv[0] == "git" || len(c.Argv) > 1 && c.Argv[1] == "git":
			return Result{}, fmt.Errorf("a Git step ran: %q", c.Argv)
		case slices.Contains(c.Argv, "map-ids"):
			return Result{Stdout: github + " " + native + "\n"}, nil
		case slices.Contains(c.Argv, "present(commit_id("+native+"))"):
			return Result{Stdout: native}, nil
		case slices.Contains(c.Argv, "workspace") && slices.Contains(c.Argv, "add"):
			added = slices.Clone(c.Argv)
			return Result{}, f.makeCopy()
		}
		return Result{}, nil
	})
	made, err := f.open(t.Context(), t, run, github)
	if err != nil || made.Dir != f.copy {
		t.Fatalf("making the missing Lattice task copy at %s = %+v, %v", github, made, err)
	}
	at := slices.Index(added, "--revision")
	if at < 0 || at+1 >= len(added) || added[at+1] != "commit_id("+native+")" || !slices.Contains(added, "--no-colocate") {
		t.Fatalf("workspace add = %q; want the Lattice commit %s that GitHub commit %s maps to, with no Git colocation", added, native, github)
	}
	if !f.ran("lattice", "fetch") {
		t.Errorf("the copy was made without a Lattice fetch first: %q", f.commands)
	}
}

// TestCheckedOutAnswersForALatticeWorkingCopy: a Lattice issue's working copy is its clone and has a
// working tree, so CheckedOut answers for it and for its task copies, with or without the Lattice
// flag; a Git shared clone is still refused.
func TestCheckedOutAnswersForALatticeWorkingCopy(t *testing.T) {
	t.Parallel()
	f := newLatticeTaskAtFixture(t)
	if err := f.makeCopy(); err != nil {
		t.Fatal(err)
	}
	run := latticeTaskRunner(func(c Command) (Result, error) {
		if slices.Contains(c.Argv, "sparse") {
			return Result{Stdout: ".\n"}, nil
		}
		return Result{}, fmt.Errorf("unexpected command %q", c.Argv)
	})
	for _, ws := range []Workspace{
		f.issue,
		{Dir: f.copy, Clone: f.issue.Dir, Bookmark: "legion/DEMO-1.part", Repo: f.issue.Repo},
		{Dir: f.copy, Clone: f.issue.Dir, Bookmark: "legion/DEMO-1.part", Repo: f.issue.Repo, TaskCopy: true, Lattice: true},
	} {
		if whole, err := CheckedOut(t.Context(), run, ws); err != nil || !whole {
			t.Errorf("CheckedOut(%s, clone %s, Lattice %t) = %t, %v; want true", ws.Dir, ws.Clone, ws.Lattice, whole, err)
		}
	}
	git, err := locationOf(f.issue.Dir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := CheckedOut(t.Context(), run, Workspace{Dir: git.Clone, Clone: git.Clone}); err == nil || !strings.Contains(err.Error(), "shared clone itself") {
		t.Errorf("CheckedOut of the Git shared clone %s = %v; want it refused", git.Clone, err)
	}
}

// TestLatticeTaskAtReportsARevisionTheRepositoryLacksAsUnavailable: a GitHub commit with no Lattice
// commit, and a Lattice commit the repository does not hold, are missing heads the daemon records;
// a failed fetch is not.
func TestLatticeTaskAtReportsARevisionTheRepositoryLacksAsUnavailable(t *testing.T) {
	t.Parallel()
	github, native := strings.Repeat("d", 40), strings.Repeat("e", 64)
	for _, tc := range []struct {
		name, revision string
		failFetch      bool
	}{
		{name: "unmapped GitHub commit", revision: github},
		{name: "absent Lattice commit", revision: native},
		{name: "failed fetch", revision: native, failFetch: true},
	} {
		f := newLatticeTaskAtFixture(t)
		run := latticeTaskRunner(func(c Command) (Result, error) {
			f.commands = append(f.commands, slices.Clone(c.Argv))
			switch {
			case slices.Contains(c.Argv, "fetch") && tc.failFetch:
				return Result{ExitCode: 1, Stderr: "lattice server unreachable"}, nil
			case slices.Contains(c.Argv, "map-ids"):
				return Result{ExitCode: latticeUnmappedIDs, Stdout: github + " -\n"}, nil
			}
			return Result{}, nil
		})
		_, err := f.open(t.Context(), t, run, tc.revision)
		var unavailable *TaskCheckoutUnavailable
		switch {
		case tc.failFetch && errors.As(err, &unavailable):
			t.Errorf("%s: %v; want the fetch failure, not an unavailable checkout", tc.name, err)
		case tc.failFetch && err == nil:
			t.Errorf("%s: no error", tc.name)
		case !tc.failFetch && (!errors.As(err, &unavailable) || unavailable.CheckoutMismatchRevision() != tc.revision):
			t.Errorf("%s: %v; want a TaskCheckoutUnavailable naming %s", tc.name, err, tc.revision)
		}
		if f.ran("workspace", "add") {
			t.Errorf("%s: a workspace was added: %q", tc.name, f.commands)
		}
		if _, statErr := os.Lstat(f.copy); !errors.Is(statErr, os.ErrNotExist) {
			t.Errorf("%s: the refusal left %s (%v)", tc.name, f.copy, statErr)
		}
	}
}

type latticeTaskRunner func(Command) (Result, error)

func (r latticeTaskRunner) Run(_ context.Context, c Command) (Result, error) { return r(c) }
func (latticeTaskRunner) Timeout() time.Duration                             { return time.Minute }
