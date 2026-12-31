package daemon

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestR57HeldStopWaitsForLaunchEnd(t *testing.T) {
	t.Parallel()
	natsURL := workflowNATS(t)
	r := newOwnerStepsRig(t, newLiveProofOn(t, natsURL), startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL}), 1, config.Project{})
	root := r.key
	if status, body := r.registerPlan(r.document("plan.md", implementedThenReviewed(root)), 1); status != http.StatusOK {
		t.Fatalf("register the plan of %s: %d %s", root, status, body)
	}
	r.openTaskGate()
	worker := r.launched(r.taskLaunchOf(root, claim.RoleImplementer, 0), root, claim.RoleImplementer, false)
	initialWork := worker.take()
	if got := taskPhaseOf(t, initialWork); got != phase.Implementing {
		t.Fatalf("first task phase = %s, want %s", got, phase.Implementing)
	}

	original := r.taskSlotOf(root, "a")
	if original.Attempt == "" || original.ClosedAt != nil {
		t.Fatalf("initial Dispatch slot = %+v, want an open attempt", original)
	}
	if initialWork.TaskLaunch == nil || initialWork.TaskLaunch.Issue != root ||
		initialWork.TaskLaunch.Task != original.Key || initialWork.TaskLaunch.Attempt != original.Attempt {
		t.Fatalf("first task delivery names launch %+v, want issue %s task %s attempt %s",
			initialWork.TaskLaunch, root, original.Key, original.Attempt)
	}
	old, err := r.st.ReadTaskLaunch(t.Context(), *initialWork.TaskLaunch, original.TeamRun)
	if err != nil || old.BindingID == "" || old.Claim != worker.token || old.Session != worker.session || old.ProcessGeneration == 0 ||
		old.ProcessLocator == nil || old.ProcessLocator.Claim != old.Claim || old.ProcessLocator.Incarnation == "" || old.EndedAt != nil {
		t.Fatalf("attempt %s has no live, bound implementer process: %+v, err=%v", original.Attempt, old, err)
	}
	locator := *old.ProcessLocator
	t.Logf("initial Dispatch issue=%s task=%s attempt=%s closedAt=%v release=%s binding=%s launch=%d generation=%d incarnation=%s",
		root, original.Key, original.Attempt, original.ClosedAt, original.ReleaseID, old.BindingID, old.Launch, old.ProcessGeneration, locator.Incarnation)

	from := len(r.rt.Calls())
	before := len(r.issueLaunches(root))
	refused := errors.New("the old implementer process has yet to stop")
	t.Cleanup(func() {
		for line := range strings.Lines(r.logs.String()) {
			if strings.Contains(line, root) && (strings.Contains(line, "task custody") || strings.Contains(line, refused.Error())) {
				t.Logf("daemon %s", line)
			}
		}
	})
	r.rt.FailStop(refused)
	r.rt.FailReleaseOf(old.Claim, refused)
	allowStop := func() {
		r.rt.FailStop(nil)
		r.rt.FailReleaseOf(old.Claim, nil)
	}
	t.Cleanup(allowStop)

	path := "/api/v1/issues/" + root
	r.person(http.MethodPatch, path, map[string]any{"status": "backlog"}, http.StatusOK, nil)
	r.waitPhaseOf(root, phase.Done)
	var closed dispatch.WorkflowTaskSlot
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "Dispatch to close the old custody and the daemon to attempt the implementer's shutdown", func() bool {
		closed = r.taskSlotOf(root, original.ID)
		if closed.ClosedAt == nil {
			return false
		}
		for _, call := range r.rt.Calls()[from:] {
			if call.Method == "Stop" && call.Locator.Claim == old.Claim && call.Locator.Incarnation == locator.Incarnation ||
				call.Method == "Release" && call.Released.Claim == old.Claim && call.Released.Locator != nil && call.Released.Locator.Incarnation == locator.Incarnation {
				return true
			}
		}
		return false
	})
	if closed.Attempt != original.Attempt || closed.ReleaseID == "" {
		t.Fatalf("Backlog closed attempt=%s release=%q, want the old attempt %s with a release ID", closed.Attempt, closed.ReleaseID, original.Attempt)
	}

	assertHeld := func(stage string) {
		t.Helper()
		slot := r.taskSlotOf(root, original.ID)
		saved, err := r.st.ReadTaskLaunch(t.Context(), old.TaskLaunch, old.TeamRun)
		if err != nil || saved.BindingID != old.BindingID || saved.EndedAt != nil {
			t.Fatalf("%s: old launch binding=%s endedAt=%v err=%v, want binding %s with its end unresolved",
				stage, saved.BindingID, saved.EndedAt, err, old.BindingID)
		}
		process, live, err := r.rt.FindTaskProcess(t.Context(), old.Claim, old.ProcessGeneration)
		if err != nil || !live || process.Incarnation != locator.Incarnation {
			t.Fatalf("%s: old process incarnation=%s live=%t err=%v, want %s still live", stage, process.Incarnation, live, err, locator.Incarnation)
		}
		stops, releases := processEnds(r.rt, old.Claim)
		t.Logf("%s Dispatch issue=%s attempt=%s closedAt=%v release=%s binding=%s endedAt=%v incarnation=%s live=%t stops=%d releases=%d",
			stage, root, slot.Attempt, slot.ClosedAt, slot.ReleaseID, saved.BindingID, saved.EndedAt, process.Incarnation, live, stops, releases)
		if slot.ClosedAt == nil || !slot.ClosedAt.Equal(*closed.ClosedAt) || slot.Attempt != closed.Attempt || slot.ReleaseID != closed.ReleaseID {
			t.Fatalf("%s: Dispatch slot = %+v, want attempt %s still closed at %v under release %s",
				stage, slot, closed.Attempt, closed.ClosedAt, closed.ReleaseID)
		}
		if launches := r.issueLaunches(root); len(launches) > before {
			t.Fatalf("%s: root launched %v while the old process remained live, want no launches since Backlog", stage, launches[before:])
		}
	}
	assertHeld("Backlog")

	var todo createdIssue
	r.person(http.MethodPatch, path, map[string]any{"status": "todo"}, http.StatusOK, &todo)
	if todo.LastSeq <= 0 {
		t.Fatalf("Dispatch did not return a revision for the person's Todo of %s", root)
	}
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon to defer the person's Todo while the task is still shutting down", func() bool {
		if launches := r.issueLaunches(root); len(launches) > before {
			t.Fatalf("root launched %v before the old implementer process was allowed to end", launches[before:])
		}
		for _, entry := range logLines[struct {
			Issue    string `json:"issue"`
			Revision int64  `json:"revision"`
			Event    int64  `json:"event"`
			Error    string `json:"error"`
		}](r.stepRecordsRig, "intake: the issue worker could not settle the notification") {
			if entry.Issue == root && entry.Revision == todo.LastSeq && entry.Event > 0 && strings.Contains(entry.Error, "waits for its task custody to be released") {
				t.Logf("daemon deferred Todo issue=%s revision=%d event=%d error=%q", root, entry.Revision, entry.Event, entry.Error)
				return true
			}
		}
		return false
	})
	assertHeld("Todo while shutdown is unresolved")

	allowStop()
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "the daemon to record the end of the old implementer launch", func() bool {
		saved, err := r.st.ReadTaskLaunch(t.Context(), old.TaskLaunch, old.TeamRun)
		if err != nil || saved.BindingID != old.BindingID {
			t.Fatalf("old launch binding=%s err=%v, want binding %s", saved.BindingID, err, old.BindingID)
		}
		if saved.EndedAt == nil {
			return false
		}
		t.Logf("daemon recorded binding=%s launch=%d endedAt=%v", saved.BindingID, saved.Launch, saved.EndedAt)
		return true
	})
	if _, live, err := r.rt.FindTaskProcess(t.Context(), old.Claim, old.ProcessGeneration); err != nil || live {
		t.Fatalf("old generation %d after its recorded end: live=%t err=%v", old.ProcessGeneration, live, err)
	}
	architect := r.worker(claim.RoleArchitect)
	r.taskLaunchOf(root, claim.RoleArchitect, from)
	architect.attach(lastLaunch(t, r.rt, architect.token))
	r.openTaskGate()
	newClaim := r.taskLaunchOf(root, claim.RoleImplementer, from)
	if newClaim == worker.token {
		worker.attach(lastLaunch(t, r.rt, newClaim))
	} else {
		worker = r.launched(newClaim, root, claim.RoleImplementer, false)
	}
	replacementWork := worker.take()
	if replacementWork.TaskLaunch == nil {
		t.Logf("replacement implementer took a notice before its task: %s", replacementWork.Message)
		worker.endTurn()
		replacementWork = worker.take()
	}
	if got := taskPhaseOf(t, replacementWork); got != phase.Implementing {
		t.Fatalf("new task phase = %s, want %s", got, phase.Implementing)
	}

	r.d.stop()
	opened := r.taskSlotOf(root, original.ID)
	t.Logf("after shutdown Dispatch issue=%s attempt=%s closedAt=%v release=%s", root, opened.Attempt, opened.ClosedAt, opened.ReleaseID)
	if opened.ClosedAt != nil || opened.Attempt == "" || opened.Attempt == old.Attempt {
		t.Fatalf("Dispatch slot = %+v, want it open under a new attempt distinct from %s", opened, old.Attempt)
	}
	if replacementWork.TaskLaunch == nil || replacementWork.TaskLaunch.Issue != root ||
		replacementWork.TaskLaunch.Task != opened.Key || replacementWork.TaskLaunch.Attempt != opened.Attempt {
		t.Fatalf("replacement delivery names launch %+v, want issue %s task %s attempt %s",
			replacementWork.TaskLaunch, root, opened.Key, opened.Attempt)
	}
	var workflow dispatch.WorkflowSnapshot
	if err := r.personRead("/api/v2/issues/"+root+"/workflow", &workflow); err != nil {
		t.Fatalf("read Dispatch attempt history of %s: %v", root, err)
	}
	var attempts []string
	for _, attempt := range workflow.Attempts {
		if attempt.TaskKey == original.Key {
			attempts = append(attempts, attempt.ID)
		}
	}
	if len(attempts) != 2 || !slices.Contains(attempts, old.Attempt) || !slices.Contains(attempts, opened.Attempt) {
		t.Fatalf("Dispatch attempts for task %s = %v, want exactly %s and %s", original.Key, attempts, old.Attempt, opened.Attempt)
	}
	var starts int
	for _, call := range r.rt.Calls()[from:] {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == root {
			t.Logf("launcher %s issue=%s claim=%s role=%s generation=%d", call.Method, root, call.Spec.Claim, call.Spec.Role, call.Spec.Generation)
			if call.Spec.Role == claim.RoleImplementer {
				starts++
			}
		}
	}
	stops, releases := processEnds(r.rt, old.Claim)
	t.Logf("launcher old claim=%s stops=%d releases=%d replacement implementer launches=%d", old.Claim, stops, releases, starts)
	if starts != 1 {
		t.Fatalf("implementer launches since Backlog = %d, want exactly one", starts)
	}
}
