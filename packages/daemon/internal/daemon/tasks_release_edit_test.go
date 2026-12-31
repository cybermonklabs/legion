package daemon

import (
	"os"
	"path/filepath"
	"strings"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

var leftInImplementing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 1}

const (
	editInProgress     = "work-in-progress.txt"
	editInProgressText = "the implementer's edit, not committed at the move\n"
)

type workspaceState struct {
	head, status, edit, tracked string
}

func (r *leftIssueRig) podWithAnEditInProgress() workspaceState {
	r.t.Helper()
	if r.pod == nil {
		r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r.tasksRig, pods: map[string]string{}, copies: map[string]podCopy{}}
	}
	name, pod := "sandbox-"+strings.ToLower(r.key), "pod-1-"+strings.ToLower(r.key)
	r.pod.mu.Lock()
	err := r.pod.provision(runtime.SpawnSpec{Issue: r.key, Repository: r.issueRepo()})
	if err == nil {
		r.pod.pods[name] = pod
		r.pod.creates = append(r.pod.creates, name+" "+pod)
	}
	r.pod.mu.Unlock()
	if err != nil {
		r.t.Fatalf("make the pod the release before left for %s: %v", r.key, err)
	}
	r.pod.ScriptIssuePod(r.key, pod)

	dir := r.local(r.key, r.issueDir())
	if err := os.WriteFile(filepath.Join(dir, editInProgress), []byte(editInProgressText), 0o644); err != nil {
		r.t.Fatalf("write the implementer's edit in %s: %v", dir, err)
	}
	tracked := r.trackedFile()
	file, err := os.OpenFile(filepath.Join(dir, tracked), os.O_APPEND|os.O_WRONLY, 0)
	if err == nil {
		_, err = file.WriteString("a line the implementer added and did not commit\n")
		if closed := file.Close(); err == nil {
			err = closed
		}
	}
	if err != nil {
		r.t.Fatalf("change the tracked file %s in %s: %v", tracked, dir, err)
	}
	state := r.workspaceState()
	if !strings.Contains(state.status, "?? "+editInProgress) || !strings.Contains(state.status, "M "+tracked) {
		r.t.Fatalf("the workspace's status before the move is %q, want the new file %s and the change to %s not committed: the case's own premise",
			state.status, editInProgress, tracked)
	}
	return state
}

func (r *leftIssueRig) trackedFile() string {
	r.t.Helper()
	r.pod.mu.Lock()
	files, err := r.pod.gitLocked(r.local(r.key, r.issueDir()), "ls-files")
	r.pod.mu.Unlock()
	first, _, _ := strings.Cut(files, "\n")
	if err != nil || first == "" {
		r.t.Fatalf("the issue's workspace tracks no file (%q, %v): the case's own premise", files, err)
	}
	return first
}

func (r *leftIssueRig) workspaceState() workspaceState {
	r.t.Helper()
	return r.workspaceStateIn(r.issueDir())
}

func (r *leftIssueRig) workspaceStateIn(workspaceDir string) workspaceState {
	r.t.Helper()
	dir := r.local(r.key, workspaceDir)
	tracked := r.trackedFile()
	r.pod.mu.Lock()
	head, headErr := r.pod.gitLocked(dir, "rev-parse", "HEAD")
	status, statusErr := r.pod.gitLocked(dir, "status", "--porcelain", "--untracked-files=all")
	r.pod.mu.Unlock()
	if headErr != nil || statusErr != nil {
		r.t.Fatalf("read the issue's workspace %s: %v, %v", dir, headErr, statusErr)
	}
	edit, err := os.ReadFile(filepath.Join(dir, editInProgress))
	if err != nil {
		r.t.Fatalf("read the implementer's edit in %s: %v", dir, err)
	}
	trackedBytes, err := os.ReadFile(filepath.Join(dir, tracked))
	if err != nil {
		r.t.Fatalf("read %s in %s: %v", tracked, dir, err)
	}
	return workspaceState{head: head, status: status, edit: string(edit), tracked: string(trackedBytes)}
}
