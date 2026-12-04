package daemon

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

// The engine names, in each task's working copy fields, the directory the runtime the daemon runs
// starts the issue's agents in: the pod's WorkspaceDir under Kubernetes, the pane's under tmux, for
// the repository the issue's record names (TestTheWorkspaceDirIsTheAgentContainersWorkingDirectory
// and TestTheWorkspaceDirIsThePanesStartDirectory hold each runtime's own process to that
// directory). The reviewer is told its own clone of the issue instead (workspace.ReviewLocation),
// on the issue's volume under Kubernetes and under the state directory under tmux, at its phase's
// composing and at every send to a reviewer's process, since it works there and in no other role's
// workspace. A task on a branch of its own asks for the name of its working copy, <KEY>.<part>, in
// place of the key, and gets that name's directory beside the issue's, lower-cased as the issue's
// is (workspace.Location), for the reviewer too, since the reviewer's adoption of a task's branch
// takes that task's working copy in the issue's clone. An issue whose record holds no repository,
// or one that does not parse, names the branch alone on both runtimes: no launch of such a record
// reaches the runtime (specs.workerSpawnSpec refuses it). A send to a process whose launch named
// none is asked of the runtime for the zero Repository, as its launch was: tmux starts such a pane
// in `<state_dir>/workspaces/<issue>`, and the Sandbox runtime refuses it, so the fields name the
// branch alone there.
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
	podReview, err := workspace.ReviewLocation(sandbox.TreeRoot, repo, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	paneReview, err := workspace.ReviewLocation(stateDir, repo, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	for name, tc := range map[string]struct {
		cfg          config.Config
		want, review string
		// unnamed is the directory of a send to a process whose launch named no repository.
		unnamed string
	}{
		"kubernetes": {config.Config{Runtime: config.Runtime{Name: "kubernetes"}, StateDir: stateDir}, pod, podReview, ""},
		"tmux":       {config.Config{Runtime: config.Runtime{Name: "tmux"}, StateDir: stateDir}, pane, paneReview, unnamedPane},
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
			for _, working := range []string{"LEGION-208.b", "LEGION-208.b.2"} {
				wantTask := filepath.Join(filepath.Dir(tc.want), strings.ToLower(working))
				if got := dir(working, repo, claim.RoleImplementer); got != wantTask {
					t.Fatalf("the engine's workspace of the working copy %s = %q, want %q, beside the issue's %q", working, got, wantTask, tc.want)
				}
				if got := dir(working, repo, claim.RoleReviewer); got != wantTask {
					t.Fatalf("the engine's workspace of the reviewer of the working copy %s = %q, want %q, beside the issue's %q", working, got, wantTask, tc.want)
				}
			}
			if got, want := workflow.WorkingCopy(issue, dir).Facts(), (texts.Standing{Branch: "legion/LEGION-208", Directory: tc.want}); !reflect.DeepEqual(got, want) {
				t.Fatalf("the working copy fields = %+v, want %+v", got, want)
			}
			reviewing := issue
			reviewing.Phase = phase.Reviewing
			if got, want := workflow.WorkingCopy(reviewing, dir).Facts(), (texts.Standing{Branch: "legion/LEGION-208", Directory: tc.review}); !reflect.DeepEqual(got, want) {
				t.Fatalf("the reviewer's working copy fields = %+v, want %+v", got, want)
			}
			unparsed := issue
			unparsed.Repo = "not a repository"
			if got, want := workflow.WorkingCopy(unparsed, dir).Facts(), (texts.Standing{Branch: "legion/LEGION-208"}); !reflect.DeepEqual(got, want) {
				t.Fatalf("the working copy fields of a repository that does not parse = %+v, want %+v", got, want)
			}
			unfilled := issue
			unfilled.Repo = ""
			if got, want := workflow.WorkingCopy(unfilled, dir).Facts(), (texts.Standing{Branch: "legion/LEGION-208"}); !reflect.DeepEqual(got, want) {
				t.Fatalf("the working copy fields of a record that holds no repository = %+v, want %+v", got, want)
			}
			engine := workflow.New(nil, cfg, quietLogger())
			kept, err := texts.Render(workflow.PhaseResume(issue, workflow.WorkingCopy(unparsed, dir)))
			if err != nil {
				t.Fatalf("render the task kept for a record that names no repository: %v", err)
			}
			wantSent, err := texts.Render(workflow.PhaseResume(issue, workflow.WorkingCopy(issue, func(string, ghrepo.Repository, claim.Role) string { return tc.unnamed })))
			if err != nil {
				t.Fatalf("render the task sent to a process whose launch named no repository: %v", err)
			}
			if got := engine.WorkingCopyAtSend(kept, issue.Key, ghrepo.Repository{}, claim.RoleImplementer); got != wantSent {
				t.Fatalf("the task sent to a process whose launch named no repository = %q, want %q", got, wantSent)
			}
			implementers, err := texts.Render(workflow.PhaseResume(issue, workflow.WorkingCopy(issue, dir)))
			if err != nil {
				t.Fatalf("render the task naming the issue's workspace: %v", err)
			}
			reviewers, err := texts.Render(workflow.PhaseResume(issue, workflow.WorkingCopy(reviewing, dir)))
			if err != nil {
				t.Fatalf("render the task naming the reviewer's clone: %v", err)
			}
			if got := engine.WorkingCopyAtSend(implementers, issue.Key, repo, claim.RoleReviewer); got != reviewers {
				t.Fatalf("a task naming the issue's workspace in its fields, sent to the reviewer = %q, want %q", got, reviewers)
			}
			// A task the release before this one kept names the working copy as a line of prose, which the
			// send writes again for the reviewer's process as well.
			const rest = "\nContinue root. Issue: LEGION-208. Phase: implementing."
			prose := "Working copy: branch legion/LEGION-208, directory " + tc.want + "." + rest
			if got, want := engine.WorkingCopyAtSend(prose, issue.Key, repo, claim.RoleReviewer), "Working copy: branch legion/LEGION-208, directory "+tc.review+"."+rest; got != want {
				t.Fatalf("a task naming the issue's workspace in prose, sent to the reviewer = %q, want %q", got, want)
			}
			wantTaskB := filepath.Join(filepath.Dir(tc.want), "legion-208.b")
			taskB := "Working copy: branch legion/LEGION-208.b, directory " + wantTaskB + "." + rest
			if got := engine.WorkingCopyAtSend(taskB, issue.Key, repo, claim.RoleReviewer); got != taskB {
				t.Fatalf("a task naming a task's working copy sent to the reviewer = %q, want %q", got, taskB)
			}
		})
	}
}
