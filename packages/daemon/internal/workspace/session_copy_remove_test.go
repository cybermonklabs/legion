package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// A session's end removes each of its working copies that holds nothing origin does not hold, and
// keeps one that holds work no push carried, with that work, for the session's next launch: the
// session's copy of the issue's branch, which stands where provisioning left it, goes, and its copy
// of task d, which holds an edit no jj command has seen yet, stays. Another session's copy of the
// same branch stays whatever it holds.
func TestASessionsEndRemovesOnlyItsCopiesThatHoldNothingUnpushed(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	run := newLocalRunner(t)
	req := provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatalf("Provision: %v", err)
	}
	const task = "legion/WIDGETS-42.d"
	pushRemoteBranch(t, run.remote, task, "d.txt")
	copyOf := func(branch string, agent claim.Agent) string {
		t.Helper()
		made, err := ProvisionTask(ctx, ctx, run, issue.Dir, branch, agent, req.Log)
		if err != nil {
			t.Fatalf("ProvisionTask(%s, %s): %v", branch, agent, err)
		}
		return made.Dir
	}
	own, dirty, other := copyOf(issue.Bookmark, "implementer"), copyOf(task, "implementer"), copyOf(issue.Bookmark, "tester")
	if err := os.WriteFile(filepath.Join(dirty, "unpushed.txt"), []byte("work no push carried\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	var logged []string
	removed, err := RemoveSessionCopies(ctx, run, issue.Dir, "WIDGETS-42", "implementer", func(line string) { logged = append(logged, line) })
	if err != nil {
		t.Fatalf("RemoveSessionCopies: %v", err)
	}
	if !slices.Equal(removed, []string{own}) {
		t.Fatalf("RemoveSessionCopies removed %q, want the implementer's clean copy %s alone", removed, own)
	}
	if _, err := os.Lstat(own); !os.IsNotExist(err) {
		t.Fatalf("the removed copy %s is still there: %v", own, err)
	}
	if body, err := os.ReadFile(filepath.Join(dirty, "unpushed.txt")); err != nil || string(body) != "work no push carried\n" {
		t.Fatalf("the copy %s with unpushed work holds unpushed.txt as %q, %v; want it kept with its edit", dirty, body, err)
	}
	if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, dirty) && strings.Contains(line, "stays") }) {
		t.Fatalf("the removal logged %q, want a line saying %s stays", logged, dirty)
	}
	if _, err := os.Stat(filepath.Join(other, ".jj")); err != nil {
		t.Fatalf("the tester's copy %s went with the implementer's session: %v", other, err)
	}
	if listed := runSetup(t, issue.Clone, "jj", "workspace", "list", "--ignore-working-copy", "-R", issue.Clone); strings.Contains(listed, filepath.Base(own)+":") {
		t.Fatalf("the clone still lists the removed copy's workspace %s: %q", filepath.Base(own), listed)
	}
}
