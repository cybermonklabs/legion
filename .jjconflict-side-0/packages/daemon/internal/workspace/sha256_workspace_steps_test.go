package workspace

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
)

// A workspace of an issue pod's clone of either format whose git worktree entry a bare prune
// deleted has it restored at the next provision at the working copy's parent, a commit id in the
// clone's format, with an index to match and the working copy untouched, and locked.
func TestProvisionRestoresALostGitWorktreeInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			req := provisionRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			workspace, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			if err := os.WriteFile(filepath.Join(workspace.Dir, "tracked.txt"), []byte("committed\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			runSetup(t, workspace.Dir, "jj", "commit", "-m", "tracked")
			parent := commitOf(t, workspace.Dir, "@-")
			if err := os.WriteFile(filepath.Join(workspace.Dir, "notes.txt"), []byte("in progress\n"), 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.RemoveAll(gitWorktreeAdmin(t, workspace.Dir)); err != nil {
				t.Fatal(err)
			}

			if _, err := Provision(context.Background(), run, req); err != nil {
				t.Fatalf("provision the workspace whose git worktree entry is gone: %v", err)
			}
			if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "rev-parse", "HEAD")); got != parent {
				t.Errorf("git HEAD in the restored workspace = %s, want the working copy's parent %s", got, parent)
			}
			if got := strings.TrimSpace(runSetup(t, workspace.Dir, "git", "status", "--porcelain")); got != "?? notes.txt" {
				t.Errorf("git status in the restored workspace = %q, want only the uncommitted notes.txt", got)
			}
			if notes, err := os.ReadFile(filepath.Join(workspace.Dir, "notes.txt")); err != nil || string(notes) != "in progress\n" {
				t.Errorf("the working copy's notes.txt = %q, %v; want it untouched", notes, err)
			}
			if locked := gitWorktreeLocks(t, workspace.Clone); !locked[workspace.Dir] {
				t.Errorf("the restored git worktree is unlocked: %v", locked)
			}
			if !slices.ContainsFunc(logged, func(line string) bool { return strings.Contains(line, "restored it at "+parent) }) {
				t.Errorf("provisioning logged no restoration: %q", logged)
			}
		})
	}
}

// noRecordedGitHead is a recordingRunner whose jj view holds no git head for any workspace, the
// case where restoredHead reads the working copy's first parent from jj instead.
type noRecordedGitHead struct{ *recordingRunner }

func (r noRecordedGitHead) Run(ctx context.Context, command Command) (Result, error) {
	if slices.Contains(command.Argv, "debug") && slices.Contains(command.Argv, "view") {
		return Result{Stdout: "View {\n    git_heads: {},\n}\n"}, nil
	}
	return r.recordingRunner.Run(ctx, command)
}

// A workspace of an issue pod's clone of either format whose jj view records no git head for it
// is restored at its working copy's first parent, a commit id in the clone's format.
func TestARestoreWithNoRecordedGitHeadTakesTheParentInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			workspace, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			head, err := restoredHead(context.Background(), noRecordedGitHead{run}, workspace)
			if err != nil {
				t.Fatalf("restoredHead with no recorded git head: %v", err)
			}
			if parent := commitOf(t, workspace.Dir, "@-"); head != parent {
				t.Errorf("restoredHead = %s, want the working copy's first parent %s", head, parent)
			}
		})
	}
}

// The working copy of a task of an issue's plan, on an issue pod's clone of either format, is a
// jj workspace of that clone beside the issue's, on the task's branch as origin has it; once a bare
// prune deleted its git worktree entry, the task's next provision restores the entry at that
// branch's head, with an index to match.
func TestATasksWorkingCopyIsAWorkspaceOfAnIssuePodsCloneInEitherFormat(t *testing.T) {
	t.Parallel()
	const branch = "legion/WIDGETS-42.d"
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			ctx := context.Background()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			req := provisionRequest(t)
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			issue, err := Provision(ctx, run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			head := pushRemoteBranch(t, origin.remote, branch, "d.txt")
			// The task's `jj git fetch` reaches the origin the issue pod's clone names, GitHub, whose URL
			// the recording runner rewrites in a git command's argv alone.
			task := fetchesAtLocalRemote{recordingRunner: run, urls: []string{GitHubURL(req.Repo)}}

			working, err := ProvisionTask(ctx, ctx, task, issue.Dir, branch, req.Log)
			if err != nil {
				t.Fatalf("ProvisionTask(%s) on a %s clone: %v", branch, format, err)
			}
			if want := filepath.Join(filepath.Dir(issue.Dir), "widgets-42.d"); working.Dir != want {
				t.Errorf("the working copy of %s is at %s, want %s beside the issue's", branch, working.Dir, want)
			}
			if working.Clone != issue.Clone || working.Bookmark != branch {
				t.Errorf("the working copy of %s is a workspace of %s on %s, want of the issue's clone %s on its branch", branch, working.Clone, working.Bookmark, issue.Clone)
			}
			if parent := commitOf(t, working.Dir, "@-"); parent != head {
				t.Errorf("the working copy of %s starts at %s, want origin's head of the branch %s", branch, parent, head)
			}
			if _, err := os.Stat(filepath.Join(working.Dir, "d.txt")); err != nil {
				t.Errorf("the working copy of %s holds no checkout of its branch: %v", branch, err)
			}

			if err := os.RemoveAll(gitWorktreeAdmin(t, working.Dir)); err != nil {
				t.Fatal(err)
			}
			if _, err := ProvisionTask(ctx, ctx, task, issue.Dir, branch, req.Log); err != nil {
				t.Fatalf("ProvisionTask(%s) of the working copy whose git worktree entry is gone: %v", branch, err)
			}
			if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "rev-parse", "HEAD")); got != head {
				t.Errorf("git HEAD in the restored working copy = %s, want the branch's head %s", got, head)
			}
			if got := strings.TrimSpace(runSetup(t, working.Dir, "git", "status", "--porcelain")); got != "" {
				t.Errorf("git status in the restored working copy = %q, want empty", got)
			}
		})
	}
}

// An issue pod's kept clone of either format takes GitHub's delta at its next provision: once the
// origin gained a commit, the clone, still in its origin's format, holds the origin's new head, jj
// names it main@origin, and the provision says it fetched only the delta into the clone it kept.
func TestAnIssuePodsKeptCloneTakesGitHubsDeltaInEitherFormat(t *testing.T) {
	t.Parallel()
	for _, format := range objectFormats {
		t.Run(format, func(t *testing.T) {
			t.Parallel()
			origin := newFormatOrigin(t, format)
			run := origin.runner()
			req := provisionRequest(t)
			var logged []string
			req.Log = func(line string) { logged = append(logged, line) }
			req.Source = ForIssuePod(staticToken(testInstallationToken), t.TempDir(), "", "", newTestClock(), 0, procgroup.NoReaper, req.Log)
			if _, err := Provision(context.Background(), run, req); err != nil {
				t.Fatalf("an issue pod's provision from a %s origin: %v", format, err)
			}
			origin.head = origin.commit("delta.txt", "the origin's second file\n")

			working, err := Provision(context.Background(), run, req)
			if err != nil {
				t.Fatalf("an issue pod's provision on its kept %s clone: %v", format, err)
			}
			origin.requireCloneOf(working.Clone)
			if !slices.ContainsFunc(logged, func(line string) bool {
				return strings.HasPrefix(line, "the clone holds "+req.Repo.String()+" already: ") && strings.Contains(line, "from GitHub for the delta")
			}) {
				t.Errorf("provisioning logged no delta into the kept clone: %q", logged)
			}
		})
	}
}
