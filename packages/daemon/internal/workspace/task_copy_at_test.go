package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const placedBranch = "legion/WIDGETS-42.d"

func provisionedIssue(t *testing.T) (*recordingRunner, Request, Workspace) {
	t.Helper()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(context.Background(), run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	return run, req, issue
}

func TestATasksCopyIsMadeAtTheRevisionItsLaunchNamesWithNoBranchOnOrigin(t *testing.T) {
	t.Parallel()
	run, req, issue := provisionedIssue(t)
	at := commitOf(t, issue.Clone, "main@origin")
	issueParent := commitOf(t, issue.Dir, "@-")
	before := len(run.Calls())

	working, err := ProvisionTaskAt(context.Background(), context.Background(), run, issue.Dir, placedBranch, at, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTaskAt(%s, %s): %v", placedBranch, at, err)
	}
	if want := filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d"); working.Dir != want || !working.TaskCopy {
		t.Fatalf("the task's copy is %+v, want the task copy %s beside the issue's", working, want)
	}
	if parent := commitOf(t, working.Dir, "@-"); parent != at {
		t.Errorf("the task's copy starts at %s, want the revision %s its launch named", parent, at)
	}
	if whole, err := CheckedOut(context.Background(), run, working); err != nil || !whole {
		t.Errorf("CheckedOut(the task's copy) = %t, %v; want its files checked out", whole, err)
	}
	if parent := commitOf(t, issue.Dir, "@-"); parent != issueParent {
		t.Errorf("the issue's copy moved from %s to %s", issueParent, parent)
	}
	for _, call := range run.Calls()[before:] {
		if call.Dir == issue.Dir {
			t.Errorf("making the task's copy ran %q in the issue's copy %s", call.Argv, issue.Dir)
		}
	}
}

func TestATasksCopyIsMadeAtItsRevisionAfterItsBranchIsFetched(t *testing.T) {
	t.Parallel()
	run, req, issue := provisionedIssue(t)
	at := pushRemoteBranch(t, run.remote, placedBranch, "first.txt")
	head := pushRemoteBranch(t, run.remote, placedBranch, "second.txt")

	working, err := ProvisionTaskAt(context.Background(), context.Background(), run, issue.Dir, placedBranch, at, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTaskAt(%s, %s): %v", placedBranch, at, err)
	}
	if parent := commitOf(t, working.Dir, "@-"); parent != at {
		t.Errorf("the task's copy starts at %s, want the revision %s its launch named, not its branch's head %s", parent, at, head)
	}
}

func TestATasksCopyIsFoundWhereItIsAndNotMadeAgain(t *testing.T) {
	t.Parallel()
	run, req, issue := provisionedIssue(t)
	at := commitOf(t, issue.Clone, "main@origin")
	working, err := ProvisionTaskAt(context.Background(), context.Background(), run, issue.Dir, placedBranch, at, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTaskAt: %v", err)
	}
	work := filepath.Join(working.Dir, "work.txt")
	if err := os.WriteFile(work, []byte("the task's own work\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	other := pushRemoteBranch(t, run.remote, placedBranch, "other.txt")

	again, err := ProvisionTaskAt(context.Background(), context.Background(), run, issue.Dir, placedBranch, other, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTaskAt of the task whose copy exists: %v", err)
	}
	if again.Dir != working.Dir {
		t.Errorf("the second launch found %s, want the task's copy %s", again.Dir, working.Dir)
	}
	if parent := commitOf(t, again.Dir, "@-"); parent != at {
		t.Errorf("the task's copy moved from %s to %s", at, parent)
	}
	if got, err := os.ReadFile(work); err != nil || string(got) != "the task's own work\n" {
		t.Errorf("the task's own work reads %q, %v after the second launch", got, err)
	}
}

func TestATasksCopyAtARevisionTheCloneLacksFailsAndLeavesNoCopy(t *testing.T) {
	t.Parallel()
	run, req, issue := provisionedIssue(t)
	missing := pushRemoteBranch(t, run.remote, "main", "later.txt")

	_, err := ProvisionTaskAt(context.Background(), context.Background(), run, issue.Dir, placedBranch, missing, req.Log)
	if err == nil || !strings.Contains(err.Error(), missing) {
		t.Fatalf("ProvisionTaskAt at %s, which the clone lacks = %v, want an error naming the revision", missing, err)
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d")); !os.IsNotExist(err) {
		t.Errorf("the failed launch left the task's copy: %v", err)
	}
}

func TestRemoveIssueRemovesATasksCopyMadeAtARevision(t *testing.T) {
	t.Parallel()
	run, req, issue := provisionedIssue(t)
	working, err := ProvisionTaskAt(context.Background(), context.Background(), run, issue.Dir, placedBranch, commitOf(t, issue.Clone, "main@origin"), req.Log)
	if err != nil {
		t.Fatalf("ProvisionTaskAt: %v", err)
	}

	if err := RemoveIssue(context.Background(), run, issue, CloneLock(issue.Clone)); err != nil {
		t.Fatalf("RemoveIssue: %v", err)
	}
	for _, dir := range []string{working.Dir, issue.Dir} {
		if _, err := os.Stat(dir); !os.IsNotExist(err) {
			t.Errorf("RemoveIssue left %s: %v", dir, err)
		}
	}
	if listed := runSetup(t, issue.Clone, "jj", "workspace", "list", "--ignore-working-copy", "-R", issue.Clone); strings.Contains(listed, "widgets-42.d") {
		t.Errorf("the clone still registers the task's copy:\n%s", listed)
	}
}
