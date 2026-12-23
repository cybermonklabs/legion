// The whole-daemon test of a session the release before left running with an edit it had not
// committed (R20 of the working-copy change), on the rig of an issue the release before left
// (leftIssueRig, tasks_release_rig_test.go).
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

// leftInImplementing is an issue the release before left with its implementer at work: one task,
// a, `implementer reviewer`, standing at its implementer, its owner's plan at version 1, its branch
// on GitHub at main.
var leftInImplementing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 1}

// editInProgress is the file the implementer of leftInImplementing had written in the issue's
// workspace and not committed when the release before stopped, and what it holds.
const (
	editInProgress     = "work-in-progress.txt"
	editInProgressText = "the implementer's edit, not committed at the move\n"
)

// R20. The store holds the issue as the release before left it, at a migration before every one of
// this release's (seedLeftIssueRig), and the pod that release made for it outlives the move, on that
// release's worker image, whose `legion` has no working-copy command (tasksPod.olderImage), its
// workspace checked out whole on the issue's branch, with an edit the implementer had not committed:
// a new file, and a line added to a file the branch tracks (podWithAnEditInProgress). The store is
// migrated to this release's schema, this release's daemon boots on it and resumes the implementer
// in the session the release before recorded, and sends it its task.
//
// The task reaches the implementer, naming the issue's own working copy and no `legion
// working-copy`, since it works on the issue's own branch with no start at a branch, so the
// implementer, starting its turn as the rig's roles do (startChange), runs nothing the pod's older
// `legion` lacks. Nothing the daemon or the implementer's start did touched that working copy: the
// runtime was asked to change no working copy (no adoption and no start at a branch), the
// workspace's commit and its status are as the implementer left them, the edit holds the same
// bytes, and the pod and its workspace are the ones the release before made, with no workspace
// removal queued. A task that names the command gives its plain-jj form beside it, which the
// supervise and workflow text tests run against a real jj layout
// (TestTheStartLinesPlainJJStartsTheCopyOnlyWhereItLeavesNoWork,
// TestTheOfferOfATasksCopyMakesItInPlainJJWhereItIsNotThere).
//
// The fault it catches is a delivery that changes the working copy before the task reaches the
// agent, as the adoption on main did: main's send of that task asks the runtime to adopt the
// issue's working copy first, and the test fails on its count of those asks.
func TestASessionOfTheReleaseBeforeKeepsItsUncommittedEditAndGetsItsTaskAfterTheMove(t *testing.T) {
	t.Parallel()
	r := seedLeftIssueRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), leftInImplementing)
	before := r.podWithAnEditInProgress()
	r.boot()
	implementer := r.meet(claim.RoleImplementer)
	r.meet(claim.RoleArchitect)
	r.resumedInItsSession(claim.RoleImplementer)

	prompt := implementer.receive()
	line := "Working copy: branch " + claim.IssueBranch(r.key) + ", directory " + r.issueDir() + "."
	if !strings.Contains(prompt.Message, line) || !strings.Contains(prompt.Message, "Issue: "+r.key+". Phase: implementing.") {
		t.Fatalf("the implementer was sent %q, want its task of implementing %s naming the issue's own working copy, %q", prompt.Message, r.key, line)
	}
	if strings.Contains(prompt.Message, "legion working-copy") {
		t.Fatalf("the implementer in a pod on the older image was sent %q, want a task that names no `legion working-copy`, which that image's `legion` lacks", prompt.Message)
	}
	for _, method := range []string{"AdoptWorkingCopy", "StartAtBranch"} {
		if calls := r.rt.CallsOf(method); len(calls) != 0 {
			t.Fatalf("the daemon asked the runtime %d times to %s before or with the implementer's task (%+v), want none: a delivery changes no working copy",
				len(calls), method, calls)
		}
	}
	// The implementer starts its turn on the task as the rig's roles do, in the pod on the older
	// image: a `legion working-copy` its task offered would be refused there and fail the test.
	step, _ := taskStepOf(prompt)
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

// workspaceState is what a check of the issue's workspace on its pod's disk compares: its commit,
// its status, the bytes of the edit in progress and those of the tracked file the edit changed.
type workspaceState struct {
	head, status, edit, tracked string
}

// podWithAnEditInProgress makes the issue's pod before the boot, as the release before left it
// running, on that release's worker image (tasksPod.olderImage): the pod's clone and its workspace
// on the issue's branch, checked out whole, as the tasks rig's pod makes them (tasksPod.provision),
// registered as the issue's Sandbox's pod so the boot's launches go into it; then the implementer's
// edit, not committed: a new file (editInProgress) and a line added to the first file the branch
// tracks. It answers the workspace's state then.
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
	// gitLocked trims the output, so the first line's leading space of ` M <file>` may be gone.
	if !strings.Contains(state.status, "?? "+editInProgress) || !strings.Contains(state.status, "M "+tracked) {
		r.t.Fatalf("the workspace's status before the move is %q, want the new file %s and the change to %s not committed: the case's own premise",
			state.status, editInProgress, tracked)
	}
	return state
}

// trackedFile is the first file the issue's workspace tracks.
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

// workspaceState reads the issue's workspace on its pod's disk (workspaceState's fields).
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
