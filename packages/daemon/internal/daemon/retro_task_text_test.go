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

// releaseIdlePod is the release of the idle pod of the walk's issue while c, its implementer, has
// ended its turn and holds no task: the store holds c's claim as the release's role stop leaves it,
// suspended by `released` (supervise.SuspendedByReleased), with no process and its session kept,
// as liveProof.admitReleased seeds one. Nothing but a start or a wake brings such a claim back:
// the boot's resume by rule resumes none. The fake runtime keeps no pod, so the release is
// written while no daemon runs (restartWith), and the next boot restores the claim released. The
// walk forgets c's pane, which the release stopped, until the claim's next launch (reattach).
//
// The stop waits for the implementer's claim to be idle in memory and in the store, for no start
// of the issue to be queued, and for the architect's pane to be out of every turn of its own, so
// the stop cuts off nothing in flight.
func (r *ownerStepsRig) releaseIdlePod(c *stepClaimant) {
	t := r.t
	t.Helper()
	c.waitState(supervise.StateIdle)
	architect := r.worker(claim.RoleArchitect)
	testwait.WithinPolling(t, stepRecordsWait, 50*time.Millisecond, "nothing of "+r.key+" on its way before its pod's release", func() bool {
		return r.unfinishedRows(record.OutboxKindSupervise) == 0 && r.d.claim(c.token).Pending == nil && r.d.claim(architect.token).Pending == nil
	})
	architect.awaitAlone(architect.workedAlone())
	delete(r.claims, c.token)
	r.restartWith(func() {
		r.exec(`update claims set state = $2, suspended_by = $3, locator = null where token = $1`,
			string(c.token), string(supervise.StateSuspended), string(supervise.SuspendedByReleased))
	})
	if held := r.d.claim(c.token); held.State != string(supervise.StateSuspended) || held.SuspendedBy != string(supervise.SuspendedByReleased) ||
		held.Locator != nil || held.Pending != nil {
		t.Fatalf("the implementer after its pod's release = %s by %q, process %v, holding %+v; want it released with no process and no task",
			held.State, held.SuspendedBy, held.Locator, held.Pending)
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

// Check s1-text. Issue A runs its owner's task a, `implementer acceptance:owner`, with the text
// "Text one". The implementer completes and ends its turn, and the idle release takes the pod
// (releaseIdlePod). The owner's sign-off then moves A into merging, which starts the merger and
// gives the implementer the retro beside the merge, a task of no phase: its start resumes the
// released claim, and the task, composed with "Text one", waits for the ready of the process that
// resume launched. While it waits, the owner gives version 2, whose one change is the text "Text
// two": register_plan answers 200 and names the merge running, and no step row starts or ends and
// task a stays as it stood. The record still holds the task as its start composed it. The pod comes
// back (reattach), and the retro's task the implementer is sent holds "Text two" and not "Text
// one", and the record holds the task that send carried. That is root R16 for the retro: every
// held task carries the plan's text at its send (supervise's currentTaskText, the daemon's
// taskText). The control answers every held delivery of no phase as it was composed: the retro's
// task is then sent with "Text one".
//
// The retro's turn ends with no report, so the retro stays open, and the merger sends the work back
// to implementing. The implementer completes again, and while A stands in accepting the owner gives
// version 3, "Text three". The owner's sign-off is the next pass of the last step, which gives the
// open retro its task again (workflow's giveOpenRetro): that task holds "Text three", the text of
// the plan at that give.
func TestALaterTextReachesTheRetroBesideTheMergeAtItsSend(t *testing.T) {
	t.Parallel()
	r := newOwnerStepsRig(t, newLiveProofOn(t, workflowNATS(t)), startScratchDispatchOn(t, scratchDispatchOptions{}), 1, config.Project{})
	const one, two, three = "Text one", "Text two", "Text three"
	plan := r.document("plan.md", textPlan("a", "implementer acceptance:owner", one))
	if status, body := r.registerPlan(plan, 1); status != http.StatusOK {
		t.Fatalf("register_plan of %s's version 1 = %d %s, want 200", r.key, status, body)
	}
	r.openGate(phase.Implementing)
	implementer := r.worker(claim.RoleImplementer)
	holdsText(t, "implementer", takeText(implementer), one, two)
	if !r.github.opened(r.number) {
		r.github.open("legion/"+r.key, r.number)
	}
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented", Commit: stepRecordsHead}, phase.Accepting)
	r.releaseIdlePod(implementer)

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

	// The pod comes back: the resumed process says ready in the implementer's own session, and the
	// held task is sent to it.
	r.reattach(implementer)
	retro := takeText(implementer)
	retroTaskOfTheMerge(t, "retro", retro)
	holdsText(t, "retro", retro, two, one)
	if pending := r.d.claim(implementer.token).Pending; pending == nil {
		t.Fatal("the implementer in the retro's turn holds no task, want the retro's")
	} else {
		holdsText(t, "stored retro", pending.Task, two, one)
	}

	// The retro's turn ends with no report, and the merger sends the work back.
	implementer.endTurn()
	implementer.waitState(supervise.StateIdle)
	merger := r.worker(claim.RoleMerger)
	takeText(merger)
	if status, body := r.d.request(http.MethodPost, "/legion/v1/phase/backward", api.PhaseBackwardRequest{GrantID: merger.grant(),
		To: phase.Implementing, Reason: "the head needs one more change before it merges"}, false); status != http.StatusOK {
		t.Fatalf("the merger's backward move of %s to implementing = %d %s, want 200", r.key, status, body)
	}
	merger.endTurn()
	r.waitPhase(phase.Implementing)
	holdsText(t, "returned implementer", takeText(implementer), two, one)
	r.finish(implementer, "implement", api.HandoffCompleteRequest{Summary: "implemented again", Commit: stepRecordsHead}, phase.Accepting)

	r.editPlan(plan, map[string]any{"op": "replace", "find": two, "with": three}, 3)
	if got, want := r.registeredRunning(plan, 3)["a"], []runningAct{{Kind: "step", Place: 2, Role: string(claim.RoleArchitect)}}; !slices.Equal(got, want) {
		t.Fatalf("register_plan of version 3 names task a running at %+v, want %+v: step 2, the owner's acceptance", got, want)
	}
	if into := r.signOff(r.key); into != phase.Merging {
		t.Fatalf("the owner's second sign-off of %s moved it into %s, want merging", r.key, into)
	}
	again := takeText(implementer)
	retroTaskOfTheMerge(t, "retro given again", again)
	holdsText(t, "retro given again", again, three, two)
}
