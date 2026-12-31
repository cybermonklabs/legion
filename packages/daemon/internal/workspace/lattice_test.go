package workspace

import (
	"context"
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

type latticeTaskRunner func(Command) (Result, error)

func (r latticeTaskRunner) Run(_ context.Context, c Command) (Result, error) { return r(c) }
func (latticeTaskRunner) Timeout() time.Duration                             { return time.Minute }
