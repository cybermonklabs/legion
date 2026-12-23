package daemon

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

// The engine names, in the working copy line each task opens with, the directory the runtime the
// daemon runs starts the issue's agents in: the pod's WorkspaceDir under Kubernetes, its
// VirtualWorkspaceDir where runtime.kubernetes.sandbox.virtual names the issue, the pane's
// under tmux, for the repository the issue's record names
// (TestTheWorkspaceDirIsTheAgentContainersWorkingDirectory and
// TestTheWorkspaceDirIsThePanesStartDirectory hold each runtime's own process to that directory).
// Every role's task, the reviewer's included, names that same workspace. A task on a branch of its
// own asks for the name of its working copy, <KEY>.<part>, in place of the key, and gets that
// name's directory beside the issue's, lower-cased as the issue's is (workspace.Location). If the
// recorded repository cannot be parsed, or the record holds none, the task names only the branch.
// For a launch with no repository, tmux supplies a directory and Sandbox does not.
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
	virtualPod, err := sandbox.VirtualWorkspaceDir(repo, issue.Key)
	if err != nil {
		t.Fatal(err)
	}
	virtual := &config.Kubernetes{Sandbox: config.SandboxConfig{Type: config.SandboxMicroVM, Virtual: &config.VirtualConfig{Issues: []string{issue.Key}}}}
	const branchAlone = "Working copy: branch legion/LEGION-208."
	for name, tc := range map[string]struct {
		cfg  config.Config
		want string
		// unnamed is the working copy line of a send to a process whose launch named no repository.
		unnamed string
	}{
		"kubernetes": {config.Config{Runtime: config.Runtime{Name: "kubernetes"}, StateDir: stateDir}, pod, branchAlone},
		"kubernetes, an issue the virtual block names": {config.Config{Runtime: config.Runtime{Name: "kubernetes", Kubernetes: virtual}, StateDir: stateDir}, virtualPod, branchAlone},
		"tmux": {config.Config{Runtime: config.Runtime{Name: "tmux"}, StateDir: stateDir}, pane,
			"Working copy: branch legion/LEGION-208, directory " + unnamedPane + "."},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := engineConfig(tc.cfg, "", nil)
			dir := cfg.WorkspaceDir
			if got := dir(issue.Key, repo); got != tc.want || got == "" {
				t.Fatalf("the engine's workspace of %s = %q, want the runtime's %q", issue.Key, got, tc.want)
			}
			for _, working := range []string{"LEGION-208.b", "LEGION-208.b.2"} {
				taskRoot := tc.want
				if strings.HasPrefix(taskRoot, "/vws/") {
					taskRoot = pod
				}
				if got, want := dir(working, repo), filepath.Join(filepath.Dir(taskRoot), strings.ToLower(working)); got != want {
					t.Fatalf("the engine's workspace of the working copy %s = %q, want %q beside the issue's %q", working, got, want, tc.want)
				}
			}
			if got, want := workflow.WorkingCopy(issue, dir).String(), "Working copy: branch legion/LEGION-208, directory "+tc.want+"."; got != want {
				t.Fatalf("the working copy line = %q, want %q", got, want)
			}
			reviewing := issue
			reviewing.Phase = phase.Reviewing
			if got, want := workflow.WorkingCopy(reviewing, dir).String(), "Working copy: branch legion/LEGION-208, directory "+tc.want+"."; got != want {
				t.Fatalf("the review-phase working copy line = %q, want %q", got, want)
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
			engine := workflow.New(nil, cfg, quietLogger(), workflowtest.Core)
			if got, want := engine.WorkingCopyAtSend(branchAlone+rest, issue.Key, ghrepo.Repository{}), tc.unnamed+rest; got != want {
				t.Fatalf("the task sent to a process whose launch named no repository = %q, want %q", got, want)
			}
			sameWorkspace := "Working copy: branch legion/LEGION-208, directory " + tc.want + "." + rest
			if got := engine.WorkingCopyAtSend(sameWorkspace, issue.Key, repo); got != sameWorkspace {
				t.Fatalf("the task sent to an existing workspace = %q, want %q", got, sameWorkspace)
			}
			taskRoot := tc.want
			if strings.HasPrefix(taskRoot, "/vws/") {
				taskRoot = pod
			}
			wantTaskB := filepath.Join(filepath.Dir(taskRoot), "legion-208.b")
			taskB := "Working copy: branch legion/LEGION-208.b, directory " + wantTaskB + "." + rest
			if got := engine.WorkingCopyAtSend(taskB, issue.Key, repo); got != taskB {
				t.Fatalf("a task naming a task's working copy sent to its own workspace = %q, want %q", got, taskB)
			}
		})
	}
}

func TestLiveTaskUsesKeptPodWorkspace(t *testing.T) {
	t.Parallel()
	repo := ghrepo.MustParse("sjawhar/legion")
	for _, tc := range []struct {
		name               string
		configured, actual bool
		want               string
	}{
		{"kept checkout", true, false, "/legion/workspaces/sjawhar/legion/legion-208"},
		{"kept virtual", false, true, "/vws/workspaces/sjawhar/legion/legion-208"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			block := &config.VirtualConfig{Issues: []string{"LEGION-208"}}
			if !tc.configured {
				block = nil
			}
			cfg := config.Config{Runtime: config.Runtime{Name: "kubernetes", Kubernetes: &config.Kubernetes{Sandbox: config.SandboxConfig{Type: config.SandboxMicroVM, Virtual: block}}}}
			w := &workflowRuntime{
				engine:             workflow.New(nil, engineConfig(cfg, "", nil), quietLogger(), workflowtest.Core),
				virtualWorkspaceOf: func(runtime.Locator) (bool, error) { return tc.actual, nil },
			}
			c := supervise.Claim{Issue: "LEGION-208", WorkingRepository: &repo, Locator: &runtime.Locator{Sandbox: &runtime.SandboxLocator{}}}
			text := "Working copy: branch legion/LEGION-208, directory /old.\nContinue."
			got, _, err := w.workingCopy(t.Context(), c, supervise.Delivery{Task: text})
			want := "Working copy: branch legion/LEGION-208, directory " + tc.want + ".\nContinue."
			if err != nil || got != want {
				t.Fatalf("task = %q, %v; want %q", got, err, want)
			}
			task := "Working copy: branch legion/LEGION-208.b, directory /old.\nContinue."
			got, _, err = w.workingCopy(t.Context(), c, supervise.Delivery{Task: task})
			want = "Working copy: branch legion/LEGION-208.b, directory /legion/workspaces/sjawhar/legion/legion-208.b.\nContinue."
			if err != nil || got != want {
				t.Fatalf("task-copy text = %q, %v; want %q", got, err, want)
			}
		})
	}
}
