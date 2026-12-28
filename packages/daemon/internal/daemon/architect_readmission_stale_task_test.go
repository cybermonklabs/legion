package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// A person's backlog and todo of the root go through the task workflow's lifecycle path, which reads the
// moves' events and history from Dispatch (spec R36, spec.md:293-295). The re-admitted architect takes no
// first turn on the unconfirmed task of the run the backlog ended (spec R45, spec.md:367).
func TestAReadmittedArchitectIsNotSentTheUnconfirmedTaskOfTheRunBefore(t *testing.T) {
	t.Parallel()
	r := newMainPathRig(t, true)
	r.put(r.waitingRoot())
	r.admitPass()
	r.runStarts()
	r.bringUp()
	held := r.machine().Claim().Pending
	if held == nil || held.Generation != 1 || !held.ConfirmedAt.IsZero() {
		t.Fatalf("the architect's task before the park = %#v, want its generation-1 task, sent and unconfirmed", held)
	}

	lifecycle := r.personLifecycle()
	r.parkByPerson(lifecycle)
	r.runSuspend()
	r.handBackByPerson(lifecycle)
	r.runStarts()
	sent := len(r.prompts())
	r.bringUp()

	prompts := r.prompts()[sent:]
	if len(prompts) == 0 {
		t.Fatalf("the re-admitted architect was sent nothing; it holds %#v", r.machine().Claim().Pending)
	}
	if first := prompts[0]; strings.Contains(first.Message, workflow.ArchitectFreshTreeLabel+" 1") || strings.Contains(first.Message, "open at generation 1") {
		t.Fatalf("the re-admitted architect's first prompt is %s: %q, the unconfirmed task of the run re-admission ended, want the task of generation 2",
			first.DeliveryID, first.Message)
	}
	if pending := r.machine().Claim().Pending; pending != nil && pending.Generation != 2 {
		t.Fatalf("the re-admitted architect holds %#v, want nothing of generation 1", pending)
	}
}

type mainPathLifecycle struct {
	board *lifecycleBoard
	queue *taskIssueQueue
}

// personLifecycle is the task receiver's lifecycle path over the rig's engine and admission, reading a
// Dispatch board that the person moves the root on.
func (r *mainPathRig) personLifecycle() mainPathLifecycle {
	board := newLifecycleBoard(mainPathProject)
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatch: board, dispatchProject: mainPathProject, projectID: "legion",
		log: quietLogger(), now: time.Now}
	return mainPathLifecycle{board: board, queue: &taskIssueQueue{work: w, lifecycleHandlers: []intake.Handler{r.engine, r.admission}}}
}

func (r *mainPathRig) parkByPerson(l mainPathLifecycle) {
	r.t.Helper()
	applyPersonMove(r.t, l.queue, l.board, r.key, "backlog")
	if got := r.issue(); got.Status != "backlog" || !got.Lingers() {
		r.t.Fatalf("the parked root = %+v, want it out of the workflow with its tree lingering", got)
	}
}

// handBackByPerson is a person's todo of the parked root. The todo re-admits the root at its next
// generation, and the admission's next pass runs it again.
func (r *mainPathRig) handBackByPerson(l mainPathLifecycle) {
	r.t.Helper()
	before := r.issue().Generation
	applyPersonMove(r.t, l.queue, l.board, r.key, "todo")
	if got := r.issue(); got.Generation != before+1 || got.Lingers() {
		r.t.Fatalf("the root after a person's todo = %+v, want it re-admitted at generation %d", got, before+1)
	}
	r.admitPass()
	if got := r.issue(); got.Status != "in_progress" {
		r.t.Fatalf("the re-admitted root after the admission's pass = %+v, want generation %d running again", got, before+1)
	}
}
