package workspace

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestFirstPodTaskStartsKeepTheSharedAndEarlierTaskCopies(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	pushRemoteBranch(t, run.remote, "main", "base.txt")
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	first := pushRemoteBranch(t, run.remote, "first-source", "first.txt")
	second := pushRemoteBranch(t, run.remote, "second-source", "second.txt")
	fromOrigin(t, run, issue.Clone, "jj", "git", "fetch", "--branch", "first-source", "--branch", "second-source", "--ignore-working-copy", "-R", issue.Clone)

	head := func(dir string) string {
		t.Helper()
		return strings.TrimSpace(runSetup(t, dir, "git", "rev-parse", "HEAD"))
	}
	checkFiles := func(dir string, files map[string]string) {
		t.Helper()
		for name, want := range files {
			got, err := os.ReadFile(filepath.Join(dir, name))
			if err != nil || string(got) != want {
				t.Errorf("%s in %s holds %q (%v), want %q", name, dir, got, err, want)
			}
		}
	}
	writeFiles := func(dir string, files map[string]string) {
		t.Helper()
		for name, body := range files {
			if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	issueHead := head(issue.Dir)
	issueFiles := map[string]string{"base.txt": "tracked issue edit\n", "local": "untracked issue edit\n"}
	writeFiles(issue.Dir, issueFiles)
	issueStatus := runSetup(t, issue.Dir, "git", "status", "--porcelain=v2", "--branch")

	start := func(placeKey, revision, file string) Workspace {
		t.Helper()
		name := NativeTaskWorktree(req.Issue, placeKey)
		copy, err := ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, name, revision, req.Origin, req.Log)
		if err != nil {
			t.Fatalf("first start at %s: %v", revision, err)
		}
		if got := head(copy.Dir); got != revision || copy.Dir == issue.Dir {
			t.Fatalf("first start opened %s at %s, want a separate copy at %s", copy.Dir, got, revision)
		}
		checkFiles(copy.Dir, map[string]string{file: "pushed from another clone\n"})
		return copy
	}
	prior := start("check-first", first, "first.txt")
	priorFiles := map[string]string{"first.txt": "tracked check edit\n", "scratch": "untracked check edit\n"}
	writeFiles(prior.Dir, priorFiles)
	next := start("check-second", second, "second.txt")
	if next.Dir == prior.Dir {
		t.Fatalf("both tasks started in %s, want separate copies", next.Dir)
	}
	if got := head(prior.Dir); got != first {
		t.Errorf("the second task moved the first task from %s to %s", first, got)
	}
	checkFiles(prior.Dir, priorFiles)
	if head(issue.Dir) != issueHead || runSetup(t, issue.Dir, "git", "status", "--porcelain=v2", "--branch") != issueStatus {
		t.Error("the task starts changed the issue copy's HEAD or status")
	}
	checkFiles(issue.Dir, issueFiles)
}

func TestOpeningAPodTaskCopyKeepsCommitsWhoseGitRefsDisappear(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	run, req := newLocalRunner(t), provisionRequest(t)
	issue, err := Provision(ctx, run, req)
	if err != nil {
		t.Fatal(err)
	}
	old := pushRemoteBranch(t, run.remote, "previous-source", "previous.txt")
	selected := pushRemoteBranch(t, run.remote, "selected-source", "selected.txt")
	const previousRef = "refs/remotes/origin/previous-source"
	runSetup(t, issue.Clone, "git", "fetch", run.remote,
		"refs/heads/previous-source:"+previousRef, "refs/heads/selected-source:refs/remotes/origin/selected-source")
	runSetup(t, issue.Clone, "jj", "git", "import", "--config=git.auto-local-bookmark=false", "--ignore-working-copy")
	const previousBookmark = "present(previous-source@origin)"
	if got := commitOf(t, issue.Clone, previousBookmark); got != old {
		t.Fatalf("before the task starts, the Jujutsu remote bookmark points to %q, want %s", got, old)
	}
	visible := "visible_heads() & " + old
	if got := commitOf(t, issue.Clone, visible); got != old {
		t.Fatalf("before the task starts, Jujutsu has visible head %q, want %s", got, old)
	}
	runSetup(t, issue.Clone, "jj", "config", "set", "--repo", "git.abandon-unreachable-commits", "true")
	runSetup(t, issue.Clone, "git", "update-ref", "-d", previousRef, old)

	name := NativeTaskWorktree(req.Issue, "check")
	if _, err := ProvisionPodTaskAt(ctx, run, issue.Dir, issue.DefaultBranch, name, selected, req.Origin, req.Log); err != nil {
		t.Fatalf("start the check at %s: %v", selected, err)
	}
	if got := commitOf(t, issue.Clone, visible); got != old {
		t.Fatalf("after task checkout imported the ref deletion, Jujutsu has visible head %q, want it to keep %s", got, old)
	}
	if got := commitOf(t, issue.Clone, previousBookmark); got != "" {
		t.Errorf("the deleted Git ref still appears as a Jujutsu remote bookmark at %s", got)
	}
}
