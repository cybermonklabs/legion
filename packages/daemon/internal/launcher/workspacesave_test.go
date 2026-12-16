package launcher

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// saveFixture is an issue's disk laid out as provisioning lays it out (newReadFixture), its working
// copy holding a commit origin does not hold and an uncommitted edit on top of it, as the work of a
// role whose turn a backlog move cut off leaves it.
func saveFixture(t *testing.T) (readFixture, string) {
	t.Helper()
	root := t.TempDir()
	home := filepath.Join(root, "home")
	if err := os.MkdirAll(home, 0o755); err != nil {
		t.Fatal(err)
	}
	f := newReadFixture(t, root, home)
	if err := os.WriteFile(filepath.Join(f.ws, "committed.txt"), []byte("committed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	f.run.Run(f.ws, "jj", "commit", "-m", "unpushed work", "-R", f.ws)
	if err := os.WriteFile(filepath.Join(f.ws, "edit.txt"), []byte("edit\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	saveHome := filepath.Join(root, "save-home")
	if err := os.MkdirAll(saveHome, 0o700); err != nil {
		t.Fatal(err)
	}
	return f, saveHome
}

// The launcher's own save, as it makes it once every role's process has stopped and no shim is
// left to push through: the workspace's unpushed commit and its uncommitted edit go to origin, at
// the URL the daemon named, under the issue's saved ref, through a repository of the save's own
// that reads the clone's objects alone (workspace.IsolatedOrigin), with jj run as the launcher's
// read runs it. The answer names the ref and the commit it pushed.
func TestTheLaunchersSavePushesTheWorkspacesCommitAndEditWithNoShim(t *testing.T) {
	t.Parallel()
	f, home := saveFixture(t)
	origin := filepath.Join(f.root, "origin")

	head, saved, err := saveWith(context.Background(), procgroup.NoReaper, f.ws, "LEGION-208", home, time.Minute, nil, origin, "")
	if err != nil {
		t.Fatalf("the launcher's save: %v", err)
	}
	if len(saved) != 1 || saved[0].Ref != workspace.SavedRef("LEGION-208", "legion-208") || saved[0].Commit == "" {
		t.Fatalf("the save answered %+v, want the issue's working copy's saved ref", saved)
	}
	if head == "" {
		t.Fatal("the save answered no head")
	}
	for _, file := range []string{"committed.txt", "edit.txt"} {
		f.run.Run(f.root, "git", "--git-dir="+origin, "cat-file", "-e", saved[0].Commit+":"+file)
	}
}

// The check in front of the push fails closed: a clone whose own configuration names a credential
// helper is refused before anything is pushed, by the key, and origin holds no saved ref.
func TestTheLaunchersSaveRefusesACloneWhoseConfigurationNamesACredentialHelper(t *testing.T) {
	t.Parallel()
	f, home := saveFixture(t)
	origin := filepath.Join(f.root, "origin")
	f.run.Run(f.clone, "git", "--git-dir="+filepath.Join(f.clone, ".git"), "config", "credential.helper", "store")

	_, _, err := saveWith(context.Background(), procgroup.NoReaper, f.ws, "LEGION-208", home, time.Minute, nil, origin, "")
	if err == nil || !strings.Contains(err.Error(), "credential.helper") {
		t.Fatalf("the save of a clone naming a credential helper = %v, want a refusal naming the key", err)
	}
	if refs := f.run.Run(f.root, "git", "--git-dir="+origin, "for-each-ref", "refs/heads/legion-saved"); refs != "" {
		t.Fatalf("origin holds %q after the refused save, want no saved ref", refs)
	}
}
