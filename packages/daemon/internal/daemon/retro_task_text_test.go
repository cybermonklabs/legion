// A later version of an owner's plan that changes only the text of a running task reaches the retro
// beside the merge, a task of no phase, at its send, through the whole daemon over the real
// Dispatch of this package's tests (ownerStepsRig, owner_steps_rig_test.go).
package daemon

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The words that tell which retro of no phase a retro's task is of: the task of the retro after a
// close says the issue is closed (workflow's retroAfterCloseTask, the first clause of R2), and the
// task of the retro beside the merge says it is not (workflow's retroBesideMergeTask). They stand
// in this file, which builds without the e2e tag, beside the one reading of a retro's task
// (retroTaskText), so the live proof (retro_after_close_live_test.go) and this test read the same
// words.
const (
	retroClosedClause     = "This issue is closed"
	retroBesideMergeWords = "This issue is not closed: the merger merges its pull request beside this retro."
)

// retroTaskText says whether message is a retro's task, and, with closed, one after a close.
func retroTaskText(message string, closed bool) bool {
	return strings.Contains(message, "Phase: retro.") && (!closed || strings.Contains(message, retroClosedClause))
}

// retroTaskOfTheMerge fails the test unless task is the task of the retro beside the merge.
func retroTaskOfTheMerge(t *testing.T, who, task string) {
	t.Helper()
	if !retroTaskText(task, false) || !strings.Contains(task, retroBesideMergeWords) {
		t.Fatalf("the %s's task = %q, want the task of the retro beside the merge", who, task)
	}
}

// suspendIdleWorker models the end of the implementer's session after its turn and pending task
// end. It writes the queued claim with no process while the fake daemon is down, keeping the
// session. The next boot does not start the implementer, whose phase has ended; the retro's
// start launches it again. The rig drops the old pane and reconnects it in reattach.
//
// Wait for the claim to be idle, its starts to finish, and the architect to be between turns,
// so the restart cuts off no work.
func (r *ownerStepsRig) suspendIdleWorker(c *stepClaimant) {
	t := r.t
	t.Helper()
	c.waitState(supervise.StateIdle)
	architect := r.worker(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "nothing of "+r.key+" on its way before its implementer stops", func() bool {
		return r.unfinishedRows(record.OutboxKindSupervise) == 0 && r.d.claim(c.token).Pending == nil && r.d.claim(architect.token).Pending == nil
	})
	architect.awaitAlone(architect.workedAlone())
	delete(r.claims, c.token)
	r.restartWith(func() {
		r.exec(`update claims set state = $2, locator = null where token = $1`,
			string(c.token), string(supervise.StateQueued))
	})
	if held := r.d.claim(c.token); !claimHeldIn(held, supervise.StateQueued, nil) ||
		held.Locator != nil || held.Pending != nil {
		t.Fatalf("the implementer after its session ended = %s, process %v, holding %+v; want it queued with no process and no task",
			held.State, held.Locator, held.Pending)
	}
}

// heldRetroTask waits for c's claim to hold the task of the retro beside the merge, and answers it.
func (r *ownerStepsRig) heldRetroTask(c *stepClaimant) api.DeliveryView {
	r.t.Helper()
	var held api.DeliveryView
	testwait.WithinPolling(r.t, stepRecordsWait, 50*time.Millisecond, "the retro's task on "+string(c.token)+"'s claim", func() bool {
		pending := r.d.claim(c.token).Pending
		if pending == nil || !retroTaskText(pending.Task, false) {
			return false
		}
		held = *pending
		return true
	})
	return held
}

// Issue A runs its owner's task a, `implementer tester acceptance:owner`, with text "Text one".
// The tester passes and the implementer is stopped. The owner's sign-off starts the merge and
// the retro beside it. The retro's task, composed with "Text one", waits for the implementer's
// new launch to be ready. The owner changes only the text to "Text two" in version 2 while it
// waits. The merge and step records stay as they were, and the held task still has "Text one".
// When the implementer is ready, the sent and stored retro task must carry "Text two": the send
// reads the current plan text (supervise's currentTaskText, the daemon's taskText).
func TestALaterTextReachesTheRetroBesideTheMergeAtItsSend(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two = "Text one", "Text two"
	plan := r.document("plan.md", textPlan("a", "implementer tester acceptance:owner", one))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's version 1 = %d %s, want 200", r.key, status, body)
	}
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)
	if !r.github.opened(r.number) {
		r.github.open("legion/"+r.key, r.number)
	}
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Testing)
	r.runStep("tester", answerPass, phase.Accepting)
	r.suspendIdleWorker(implementer)

	if into := r.signOff(r.key); into != phase.Merging {
		t.Fatalf("the owner's sign-off of %s moved it into %s, want merging", r.key, into)
	}
	r.awaitLaunch(implementer.token)
	held := r.heldRetroTask(implementer)
	retroTaskOfTheMerge(t, "held retro", held.Task)
	holdsText(t, "held retro", held.Task, one, two)
	if held.Phase != "" || held.DeliveredAt != nil || held.ConfirmedAt != nil {
		t.Fatalf("the retro's task the implementer holds = %+v, want a task of no phase that no send has carried", held)
	}

	starts, row := r.stepStarts(), r.taskRow("a")
	r.editPlan(plan, map[string]any{"op": "replace", "find": one, "with": two}, 2)
	if got, want := r.registeredRunning(plan, 2)["a"], []runningAct{{Kind: "merge", Place: 0, Role: string(claim.RoleMerger)}}; !slices.Equal(got, want) {
		t.Fatalf("register_plan of version 2 names task a running at %+v, want %+v: the merge", got, want)
	}
	if after := r.stepStarts(); !slices.Equal(after, starts) {
		t.Fatalf("the step starts of %s after version 2 read %v, want them as they were: %v", r.key, after, starts)
	}
	if after := r.taskRow("a"); after != row {
		t.Fatalf("task a after version 2 is %s, want it as it was: %s", after, row)
	}
	if got := r.d.state().Issues[r.key].Phase; got != phase.Merging {
		t.Fatalf("%s stands in %s after version 2, want merging", r.key, got)
	}
	// Nothing is written for the version: the record still holds the retro's task as its start
	// composed it, and the send's read of the plan (Deps.TaskText) is what carries "Text two".
	if pending := r.d.claim(implementer.token).Pending; pending == nil || pending.ID != held.ID || pending.DeliveredAt != nil {
		t.Fatalf("after version 2 the implementer holds %+v, want the retro's task %s unsent", pending, held.ID)
	} else {
		holdsText(t, "held retro after version 2", pending.Task, one, two)
	}

	// The implementer comes back: the resumed process says ready in the implementer's own session,
	// and the held task is sent to it.
	r.reattach(implementer)
	retro := takeText(implementer)
	retroTaskOfTheMerge(t, "retro", retro)
	holdsText(t, "retro", retro, two, one)
	if pending := r.d.claim(implementer.token).Pending; pending == nil {
		t.Fatal("the implementer in the retro's turn holds no task, want the retro's")
	} else {
		holdsText(t, "stored retro", pending.Task, two, one)
	}
}
