package workspace

import (
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

func TestSessionCheckoutPinsACommitInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			pinned := origin.head
			tip := origin.commit("later.txt", "the remote tip\n")
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			rt := Runtime{Runner: origin.runner(), Request: req}

			shared, err := rt.Provision(t.Context(), Checkout{Ref: "main", RequestID: "shared"})
			if err != nil {
				t.Fatalf("a %s shared checkout of main: %v", format, err)
			}
			if shared.Head != tip {
				t.Errorf("the %s shared checkout pinned %s, want main's tip %s", format, shared.Head, tip)
			}
			keyed, err := rt.Provision(t.Context(), Checkout{Ref: "main", Commit: pinned, CopyKey: "review", RequestID: "keyed"})
			if err != nil {
				t.Fatalf("a %s keyed checkout of %s: %v", format, pinned, err)
			}
			if keyed.Head != pinned {
				t.Errorf("the %s keyed checkout pinned %s, want %s", format, keyed.Head, pinned)
			}
			if got := strings.TrimSpace(runSetup(t, keyed.Clone, "git", "rev-parse", keyed.TargetRef)); got != pinned {
				t.Errorf("%s in the %s clone = %s, want %s", keyed.TargetRef, format, got, pinned)
			}
			if _, err := os.Stat(filepath.Join(keyed.Dir, "later.txt")); !errors.Is(err, os.ErrNotExist) {
				t.Errorf("the %s keyed copy holds a file of a later commit: %v", format, err)
			}
		})
	}
}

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
