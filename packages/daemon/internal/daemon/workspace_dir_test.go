package daemon

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The engine names, in the working copy line each task opens with, the directory the runtime the
// daemon runs starts the issue's agents in: the pod's WorkspaceDir under Kubernetes, the pane's
// under tmux, for the repository the issue's record names
// (TestTheWorkspaceDirIsTheAgentContainersWorkingDirectory and
// TestTheWorkspaceDirIsThePanesStartDirectory hold each runtime's own process to that directory).
// Review roles use their own clones, including for task branches: the branch name remains the
// task's, but the directory is the role's private clone, never a writer's task working copy.
// Missing or malformed repositories name the branch alone. A process launched with no repository
// keeps the runtime's existing no-repository directory behavior.
func TestEachTaskNamesTheDirectoryItsRuntimeStartsTheAgentIn(t *testing.T) {
	t.Parallel()
	issue := record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", Phase: phase.Implementing}
	repo := ghrepo.MustParse("sjawhar/legion")
	stateDir := t.TempDir()
	pod, err := sandbox.WorkspaceDir(repo, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	pane, err := tmux.WorkspaceDir(stateDir, repo, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	unnamedPane, err := tmux.WorkspaceDir(stateDir, ghrepo.Repository{}, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	podReview, err := workspace.ReviewLocation(sandbox.TreeRoot, repo, issue.Key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	paneReview, err := workspace.ReviewLocation(stateDir, repo, issue.Key, claim.RoleReviewer)
	if err != nil {
		t.Fatal(err)
	}
	const branchAlone = "Working copy: branch legion/LEGION-208."
	for name, tc := range map[string]struct {
		cfg          config.Config
		want, review string
		// unnamed is the working copy line of a send to a process whose launch named no repository.
		unnamed string
	}{
		"kubernetes": {config.Config{Runtime: config.Runtime{Name: "kubernetes"}, StateDir: stateDir}, pod, podReview, branchAlone},
		"tmux": {config.Config{Runtime: config.Runtime{Name: "tmux"}, StateDir: stateDir}, pane, paneReview,
			"Working copy: branch legion/LEGION-208, directory " + unnamedPane + "."},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := engineConfig(tc.cfg, "", nil)
			dir := cfg.WorkspaceDir
			if got := dir(issue.Key, repo, claim.RoleImplementer); got != tc.want || got == "" {
				t.Fatalf("the engine's workspace of %s = %q, want the runtime's %q", issue.Key, got, tc.want)
			}
			if got := dir(issue.Key, repo, claim.RoleReviewer); got != tc.review || got == tc.want {
				t.Fatalf("the engine's workspace of the reviewer of %s = %q, want its own clone %q", issue.Key, got, tc.review)
			}
			custom := tc.cfg
			custom.Roles = []config.Role{{Name: "security-reviewer", Type: "review"}, {Name: "critic", Type: "review"}}
			customDir := engineWorkspaceDir(custom)
			customEngine := workflow.New(record.NewStore(), engineConfig(custom, "", nil), quietLogger())
			seen := map[string]bool{tc.review: true}
			for _, role := range []claim.Role{"security-reviewer", "critic"} {
				root := stateDir
				if name == "kubernetes" {
					root = sandbox.TreeRoot
				}
				want, err := workspace.ReviewLocation(root, repo, issue.Key, role)
				if err != nil || seen[want] || customDir(issue.Key, repo, role) != want {
					t.Fatalf("%s's task directory = %s, want distinct %s: %v", role, customDir(issue.Key, repo, role), want, err)
				}
				seen[want] = true
				task := "Working copy: branch legion/LEGION-208, directory " + tc.want + ".\nIssue text."
				sent := customEngine.WorkingCopyAtSend(task, issue.Key, repo, role)
				if expected := "Working copy: branch legion/LEGION-208, directory " + want + ".\nIssue text."; sent != expected {
					t.Fatalf("%s's send text = %q, want %q", role, sent, expected)
				}
				for _, working := range []string{"LEGION-208.b", "LEGION-208.b.2"} {
					if got := customDir(working, repo, role); got != want {
						t.Fatalf("%s's task-branch directory = %s, want its private clone %s", role, got, want)
					}
					task := "Working copy: branch legion/" + working + ", directory " + filepath.Join(filepath.Dir(tc.want), strings.ToLower(working)) + ".\nIssue text."
					sent := customEngine.WorkingCopyAtSend(task, issue.Key, repo, role)
					if expected := "Working copy: branch legion/" + working + ", directory " + want + ".\nIssue text."; sent != expected {
						t.Fatalf("%s's task branch send = %q, want %q", role, sent, expected)
					}
				}
			}
			for _, role := range []claim.Role{claim.RoleTester, claim.RoleArchitect} {
				if got := customDir(issue.Key, repo, role); got != tc.want {
					t.Fatalf("%s's directory = %s, want shared %s", role, got, tc.want)
				}
			}
			for _, working := range []string{"LEGION-208.b", "LEGION-208.b.2"} {
				wantTask := filepath.Join(filepath.Dir(tc.want), strings.ToLower(working))
				if got := dir(working, repo, claim.RoleImplementer); got != wantTask {
					t.Fatalf("the engine's workspace of the working copy %s = %q, want %q, beside the issue's %q", working, got, wantTask, tc.want)
				}
				if got := dir(working, repo, claim.RoleReviewer); got != tc.review {
					t.Fatalf("the reviewer of task branch %s uses %q, want its private clone %q, never writer directory %q", working, got, tc.review, wantTask)
				}
			}
			if got, want := workflow.WorkingCopy(issue, dir).String(), "Working copy: branch legion/LEGION-208, directory "+tc.want+"."; got != want {
				t.Fatalf("the working copy line = %q, want %q", got, want)
			}
			reviewing := issue
			reviewing.Phase = phase.Reviewing
			if got, want := workflow.WorkingCopy(reviewing, dir).String(), "Working copy: branch legion/LEGION-208, directory "+tc.review+"."; got != want {
				t.Fatalf("the reviewer's working copy line = %q, want %q", got, want)
			}
			unparsed := issue
			unparsed.Repo = "not a repository"
			if got := workflow.WorkingCopy(unparsed, dir).String(); got != branchAlone {
				t.Fatalf("the working copy line of a repository that does not parse = %q, want %q", got, branchAlone)
			}
			unfilled := issue
			unfilled.Repo = ""
			if got := workflow.WorkingCopy(unfilled, dir).String(); got != branchAlone {
				t.Fatalf("the working copy line of a record that holds no repository = %q, want %q", got, branchAlone)
			}
			const rest = "\nContinue root. Issue: LEGION-208. Phase: implementing."
			engine := workflow.New(nil, cfg, quietLogger())
			if got, want := engine.WorkingCopyAtSend(branchAlone+rest, issue.Key, ghrepo.Repository{}, claim.RoleImplementer), tc.unnamed+rest; got != want {
				t.Fatalf("the task sent to a process whose launch named no repository = %q, want %q", got, want)
			}
			implementers := "Working copy: branch legion/LEGION-208, directory " + tc.want + "." + rest
			if got, want := engine.WorkingCopyAtSend(implementers, issue.Key, repo, claim.RoleReviewer), "Working copy: branch legion/LEGION-208, directory "+tc.review+"."+rest; got != want {
				t.Fatalf("a task naming the issue's workspace sent to the reviewer = %q, want %q", got, want)
			}
			wantTaskB := filepath.Join(filepath.Dir(tc.want), "legion-208.b")
			taskB := "Working copy: branch legion/LEGION-208.b, directory " + wantTaskB + "." + rest
			if got, want := engine.WorkingCopyAtSend(taskB, issue.Key, repo, claim.RoleReviewer), "Working copy: branch legion/LEGION-208.b, directory "+tc.review+"."+rest; got != want {
				t.Fatalf("a task branch sent to the reviewer = %q, want private clone %q", got, want)
			}
		})
	}
}
