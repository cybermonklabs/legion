package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A pod's later start of a task that names another revision opens the copy the task already has.
// The copy keeps the revision it is at, its files and its unpushed commit: the newly named revision
// moves nothing, and the start succeeds. Only a copy that cannot be opened is a checkout mismatch,
// named by the requested revision, and what stands at that path is left as it was.
func TestAPodTaskCopyStartedAgainAtAnotherRevisionKeepsItsWork(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	first := pushRemoteBranch(t, run.remote, "first-source", "first.txt")
	second := pushRemoteBranch(t, run.remote, "second-source", "second.txt")
	fromOrigin(t, run, issue.Clone, "jj", "git", "fetch", "--branch", "first-source", "--branch", "second-source", "--ignore-working-copy", "-R", issue.Clone)
	open := func(name, revision string) (Workspace, error) {
		return ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, name, revision, req.Origin, req.Log)
	}

	const name = "legion/WIDGETS-42.d"
	made, err := open(name, first)
	if err != nil {
		t.Fatalf("the first start at %s: %v", first, err)
	}
	if made.Dir == issue.Dir {
		t.Fatalf("the task's copy is the issue's shared copy %s, want a separate one", issue.Dir)
	}
	head := func() string {
		t.Helper()
		return strings.TrimSpace(runSetup(t, made.Dir, "git", "rev-parse", "HEAD"))
	}
	if got := head(); got != first {
		t.Fatalf("the new copy starts at %s, want the named revision %s", got, first)
	}
	runSetup(t, made.Dir, "git", "switch", "-c", "local-work")
	runSetup(t, made.Dir, "git", "commit", "--allow-empty", "-m", "Unpushed work")
	unpushed := head()
	const dirty, unsaved = "a local change after the unpushed commit\n", "a file no commit holds\n"
	if err := os.WriteFile(filepath.Join(made.Dir, "first.txt"), []byte(dirty), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(made.Dir, "unsaved.txt"), []byte(unsaved), 0o600); err != nil {
		t.Fatal(err)
	}

	again, err := open(name, second)
	if err != nil || again.Dir != made.Dir {
		t.Fatalf("the start at another revision %s returned %q (%v), want the task's copy %s", second, again.Dir, err, made.Dir)
	}
	if branch := strings.TrimSpace(runSetup(t, made.Dir, "git", "rev-parse", "--abbrev-ref", "HEAD")); branch != "local-work" || head() != unpushed {
		t.Errorf("after the start at %s the copy is on branch %q at %s, want local-work at its unpushed commit %s", second, branch, head(), unpushed)
	}
	for file, want := range map[string]string{"first.txt": dirty, "unsaved.txt": unsaved, "second.txt": ""} {
		got, err := os.ReadFile(filepath.Join(made.Dir, file))
		if errors.Is(err, os.ErrNotExist) {
			got, err = nil, nil
		}
		if err != nil || string(got) != want {
			t.Errorf("after the start at %s, %s holds %q (%v), want %q", second, file, got, err, want)
		}
	}

	const blockedName, obstruction = "legion/WIDGETS-42.blocked", "not a working copy\n"
	blocked, err := TaskLocation(issue, blockedName)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(blocked.Dir, []byte(obstruction), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := open(blockedName, second)
	var mismatch *TaskCheckoutUnavailable
	if got.Dir != "" || !errors.As(err, &mismatch) || mismatch.Revision != second {
		t.Errorf("the start whose copy cannot be opened returned %q (%v), want a checkout mismatch at %s", got.Dir, err, second)
	}
	if data, err := os.ReadFile(blocked.Dir); err != nil || string(data) != obstruction {
		t.Errorf("the failed start changed what stands at %s: %q (%v)", blocked.Dir, data, err)
	}
}
