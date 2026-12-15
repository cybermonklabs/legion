package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

// The issue's own workspace holds no file of the tree: no agent session works in it, each working
// in a copy of its own (copyLocation), so Provision registers it and checks out nothing, where a
// whole checkout of the largest repository took nine minutes in an issue pod (CheckoutTimeout). It
// still counts as checked out (CheckedOut), so no launch provisions it again, and a copy made beside
// it holds the tree.
func TestTheIssuesWorkspaceHoldsNoFileOfTheTree(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	pushRemoteBranch(t, run.remote, "legion/WIDGETS-42", "issue.txt")
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	entries, err := os.ReadDir(issue.Dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, entry := range entries {
		names = append(names, entry.Name())
	}
	slices.Sort(names)
	if !slices.Equal(names, []string{".git", ".jj"}) {
		t.Fatalf("the issue's workspace %s holds %q after Provision, want only .git and .jj: no file of the tree", issue.Dir, names)
	}
	if checked, err := CheckedOut(ctx, run, issue); err != nil || !checked {
		t.Fatalf("CheckedOut(the issue's workspace) = %t, %v; want true: its provision finished", checked, err)
	}
	if why, err := Unprovisioned(ctx, run, issue); err != nil || why != "" {
		t.Fatalf("Unprovisioned(the issue's workspace) = %q, %v; want \"\": a launch provisions it no more", why, err)
	}
	own, err := ProvisionTask(ctx, ctx, run, issue.Dir, issue.Bookmark, testAgent, req.Log)
	if err != nil {
		t.Fatalf("ProvisionTask of the session's copy of the issue's branch: %v", err)
	}
	if _, err := os.Stat(filepath.Join(own.Dir, "issue.txt")); err != nil {
		t.Fatalf("the session's copy %s lacks the branch's issue.txt: %v; want the tree", own.Dir, err)
	}
}
