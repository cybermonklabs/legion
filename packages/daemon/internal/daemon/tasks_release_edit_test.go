package daemon

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
)

var leftInImplementing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 1}

const (
	editInProgress     = "work-in-progress.txt"
	editInProgressText = "the implementer's edit, not committed at the move\n"
)

// The task names the issue's own working copy without a command the older image lacks.
// Compare its commit, status and edited files before delivery and after the implementer
// starts the task, so an early workspace change fails without relying on a fake runtime.
// Tasks that do need the command carry plain jj beside it; the supervise and workflow tests
// run those forms against real jj workspaces.
func TestASessionOfTheReleaseBeforeKeepsItsUncommittedEditAndGetsItsTaskAfterTheMove(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInImplementing)
	before := r.podWithAnEditInProgress()
	r.boot()
	implementer := r.meet(claim.RoleImplementer)
	r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleImplementer)

	task := implementer.receive()
	line := "Working copy: branch " + claim.IssueBranch(r.key) + ", directory " + r.issueDir() + "."
	if !strings.Contains(task.Message, line) || !strings.Contains(task.Message, "Issue: "+r.key+". Phase: implementing.") {
		t.Fatalf("the implementer was sent %q, want its task of implementing %s naming the issue's own working copy, %q", task.Message, r.key, line)
	}
	if strings.Contains(task.Message, "legion working-copy") {
		t.Fatalf("the implementer in a pod on the older image was sent %q, want a task that names no `legion working-copy`, which that image's `legion` lacks", task.Message)
	}
	step, _ := taskStepOf(task)
	r.startChange(implementer, step)
	if after := r.workspaceState(); after != before {
		t.Fatalf("the issue's workspace after the task's delivery is %+v, want it as the implementer left it before the move, %+v", after, before)
	}
	r.pod.mu.Lock()
	creates := slices.Clone(r.pod.creates)
	r.pod.mu.Unlock()
	if len(creates) != 1 {
		t.Fatalf("the runtime made the pods %q, want the one the release before made and no other", creates)
	}
	if queued := r.queued(); slices.Contains(queued, string(record.OutboxKindWorkspaceRemove)) || slices.Contains(queued, string(record.OutboxKindTaskCopyRemove)) {
		t.Fatalf("the daemon queued the rows %q for %s after the move, want no removal of a workspace or a working copy", queued, r.key)
	}
}

type workspaceState struct {
	head, status, edit, tracked string
}

func (r *leftIssueRig) podWithAnEditInProgress() workspaceState {
	r.t.Helper()
	if r.pod == nil {
		r.pod = &tasksPod{Runtime: fake.NewRuntime(), rig: r.tasksRig, pods: map[string]string{}, copies: map[string]podCopy{}}
	}
	r.pod.olderImage = true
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
	dir := r.local(r.key, r.issueDir())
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
