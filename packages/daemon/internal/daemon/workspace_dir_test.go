package daemon

import (
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// Each role shares the issue workspace; task branches select their own sibling workspace.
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
	for name, tc := range map[string]struct {
		cfg     config.Config
		want    string
		unnamed string
	}{
		"kubernetes": {config.Config{Runtime: config.Runtime{Name: "kubernetes"}, StateDir: stateDir}, pod, ""},
		"tmux":       {config.Config{Runtime: config.Runtime{Name: "tmux"}, StateDir: stateDir}, pane, unnamedPane},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := engineConfig(tc.cfg, "", nil)
			dir := cfg.WorkspaceDir
			if got := dir(issue.Key, repo); got != tc.want || got == "" {
				t.Fatalf("the engine's workspace of %s = %q, want the runtime's %q", issue.Key, got, tc.want)
			}
			for _, working := range []string{"LEGION-208.b", "LEGION-208.b.2"} {
				if got, want := dir(working, repo), filepath.Join(filepath.Dir(tc.want), strings.ToLower(working)); got != want {
					t.Fatalf("the engine's workspace of the working copy %s = %q, want %q beside the issue's %q", working, got, want, tc.want)
				}
			}
			if got, want := workflow.WorkingCopy(issue, dir).Facts(), (texts.Standing{Branch: "legion/LEGION-208", Directory: tc.want}); !reflect.DeepEqual(got, want) {
				t.Fatalf("the working copy fields = %+v, want %+v", got, want)
			}
			reviewing := issue
			reviewing.Phase = phase.Reviewing
			if got, want := workflow.WorkingCopy(reviewing, dir).Facts(), (texts.Standing{Branch: "legion/LEGION-208", Directory: tc.want}); !reflect.DeepEqual(got, want) {
				t.Fatalf("the review-phase working copy fields = %+v, want %+v", got, want)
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
			wantSent, err := texts.Render(workflow.PhaseResume(issue, workflow.WorkingCopy(issue, func(string, ghrepo.Repository) string { return tc.unnamed })))
			if err != nil {
				t.Fatalf("render the task sent to a process whose launch named no repository: %v", err)
			}
			if got := engine.WorkingCopyAtSend(kept, issue.Key, ghrepo.Repository{}); got != wantSent {
				t.Fatalf("the task sent to a process whose launch named no repository = %q, want %q", got, wantSent)
			}
			implementers, err := texts.Render(workflow.PhaseResume(issue, workflow.WorkingCopy(issue, dir)))
			if err != nil {
				t.Fatalf("render the task naming the issue's workspace: %v", err)
			}
			reviewers, err := texts.Render(workflow.PhaseResume(issue, workflow.WorkingCopy(reviewing, dir)))
			if err != nil {
				t.Fatalf("render the task naming the reviewer's workspace: %v", err)
			}
			if got := engine.WorkingCopyAtSend(implementers, issue.Key, repo); got != reviewers {
				t.Fatalf("a task naming the issue's workspace in its fields, sent to the reviewer = %q, want %q", got, reviewers)
			}
			const rest = "\nContinue root. Issue: LEGION-208. Phase: implementing."
			prose := "Working copy: branch legion/LEGION-208, directory " + tc.want + "." + rest
			if got := engine.WorkingCopyAtSend(prose, issue.Key, repo); got != prose {
				t.Fatalf("a task naming the shared workspace in prose = %q, want %q", got, prose)
			}
			wantTaskB := filepath.Join(filepath.Dir(tc.want), "legion-208.b")
			taskB := "Working copy: branch legion/LEGION-208.b, directory " + wantTaskB + "." + rest
			if got := engine.WorkingCopyAtSend(taskB, issue.Key, repo); got != taskB {
				t.Fatalf("a task naming a task's working copy sent to its own workspace = %q, want %q", got, taskB)
			}
		})
	}
}
