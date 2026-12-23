package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestRemoveIssueRemovesKeyedSessionCopies(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	rt := Runtime{Runner: run, Request: req}
	shared, err := rt.Provision(t.Context(), Checkout{Ref: "main", RequestID: "shared"})
	if err != nil {
		t.Fatal(err)
	}
	keyed, err := rt.Provision(t.Context(), Checkout{Ref: "main", CopyKey: "test", RequestID: "keyed"})
	if err != nil {
		t.Fatal(err)
	}
	if shared.Dir == keyed.Dir {
		t.Fatal("fixture did not make a separate copy")
	}
	if err := os.WriteFile(filepath.Join(keyed.Dir, "local-work.txt"), []byte("not pushed\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(keyed.Dir)
	if registered, err := workspaceRegistered(t.Context(), run, keyed.Clone, name); err != nil || !registered {
		t.Fatalf("the test copy was not registered before removal: %t, %v", registered, err)
	}
	if err := RemoveIssue(t.Context(), run, shared.Workspace, CloneLock(shared.Clone)); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{shared.Dir, keyed.Dir, filepath.Join(keyed.Clone, ".git", "worktrees", filepath.Base(keyed.Dir))} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("issue removal left %s behind: %v", path, err)
		}
	}
	if registered, err := workspaceRegistered(t.Context(), run, keyed.Clone, name); err != nil || registered {
		t.Fatalf("issue removal left the Jujutsu registration: %t, %v", registered, err)
	}
}

func TestResetReadsNoStatus(t *testing.T) {
	t.Parallel()
	run := newLocalRunner(t)
	rt := Runtime{Runner: run, Request: provisionRequest(t)}
	target := Checkout{Ref: "refs/heads/main", CopyKey: "test", RequestID: "reset"}
	copy, err := rt.Provision(t.Context(), target)
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(copy.Dir, "unpublished.txt")
	if err := os.WriteFile(path, []byte("discard this\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	name := filepath.Base(copy.Dir)
	if registered, err := workspaceRegistered(t.Context(), run, copy.Clone, name); err != nil || !registered {
		t.Fatalf("the test copy is not registered as %q: %t, %v", name, registered, err)
	}
	before := len(run.Calls())
	reset, err := rt.Reset(t.Context(), copy, target)
	for _, call := range run.Calls()[before:] {
		if slices.Contains(call.Argv, "status") || slices.Contains(call.Argv, ownCommitsRevset(name)) {
			t.Fatalf("reset inspected the unpublished work: %v", call.Argv)
		}
	}
	if err != nil {
		t.Fatal(err)
	}
	if reset.Dir != copy.Dir || reset.Head != copy.Head {
		t.Fatalf("reset got %s at %s, want the same copy %s at %s", reset.Dir, reset.Head, copy.Dir, copy.Head)
	}
	if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reset did not discard local changes: %v", err)
	}
}
