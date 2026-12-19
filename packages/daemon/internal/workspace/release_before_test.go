package workspace

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A role a daemon of the release before launched names no agent session, and works the copies
// every session of its issue shared (ProvisionShared). The issue's own workspace, which this
// release provisions with no file, is checked out whole for it, once: a second call finds the
// whole tree's pattern and checks out nothing. A task's branch gets its shared copy, <key>.<part>,
// on the branch as origin has it. A branch of another issue is refused.
func TestARoleOfTheReleaseBeforeGetsTheIssuesWorkspaceWholeAndSharedTaskCopies(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	pushRemoteBranch(t, run.remote, "legion/WIDGETS-42", "issue.txt")
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	if _, err := os.Stat(filepath.Join(issue.Dir, "issue.txt")); err == nil {
		t.Fatalf("fixture: the issue's workspace %s holds issue.txt after Provision, want no file", issue.Dir)
	}

	got, whole, err := ProvisionShared(ctx, ctx, run, issue.Dir, issue.Bookmark, req.Log)
	if err != nil || got.Dir != issue.Dir || !whole {
		t.Fatalf("ProvisionShared(the issue's own branch) = %s, checked out %t, %v; want the issue's workspace %s checked out now", got.Dir, whole, err, issue.Dir)
	}
	if _, err := os.Stat(filepath.Join(issue.Dir, "issue.txt")); err != nil {
		t.Fatalf("the issue's workspace lacks the branch's issue.txt after ProvisionShared: %v", err)
	}
	listed, err := RunCheckedIn(ctx, run, issue, []string{"jj", "sparse", "list", "--ignore-working-copy", "--color=never"})
	if err != nil || strings.TrimSpace(listed.Stdout) != "." {
		t.Fatalf("the issue's workspace's patterns after ProvisionShared = %q, %v; want the whole tree, .", listed.Stdout, err)
	}
	if _, whole, err := ProvisionShared(ctx, ctx, run, issue.Dir, issue.Bookmark, req.Log); err != nil || whole {
		t.Fatalf("a second ProvisionShared(the issue's own branch) checked out %t, %v; want nothing checked out over a whole tree", whole, err)
	}

	pushRemoteBranch(t, run.remote, "legion/WIDGETS-42.d", "d.txt")
	task, written, err := ProvisionShared(ctx, ctx, run, issue.Dir, "legion/WIDGETS-42.d", req.Log)
	if want := filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d"); err != nil || task.Dir != want || !written {
		t.Fatalf("ProvisionShared(legion/WIDGETS-42.d) = %s, written %t, %v; want the shared copy %s made now", task.Dir, written, err, want)
	}
	if _, err := os.Stat(filepath.Join(task.Dir, "d.txt")); err != nil {
		t.Fatalf("the shared copy lacks the task branch's d.txt: %v", err)
	}
	if _, written, err := ProvisionShared(ctx, ctx, run, issue.Dir, "legion/WIDGETS-42.d", req.Log); err != nil || written {
		t.Fatalf("a second ProvisionShared(legion/WIDGETS-42.d) wrote %t, %v; want the whole copy left as it is", written, err)
	}

	if got, _, err := ProvisionShared(ctx, ctx, run, issue.Dir, "legion/OTHER-7", req.Log); err == nil {
		t.Fatalf("ProvisionShared(a branch of another issue) = %s, want a refusal", got.Dir)
	}
}
