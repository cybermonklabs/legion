package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

// A wait that an architect declared on a person ends by an answer or by its deadline, and the daemon tells the
// architect. These tests hold what becomes of that word when a person stops the architect around it: the word does not
// start the stopped agent, and the agent hears it once when the person starts it again.

// endedWaitRig is an architect that holds a task it has not taken, and a board on which a wait that it declared ended.
type endedWaitRig struct {
	*waitingStepRig
	w     *workflowRuntime
	board dispatch.WorkflowSnapshot
	asked askedReads
}

// askedReads takes each read of an issue that the daemon asks for, and answers that Dispatch has no such issue, so the
// test alone reads the board.
type askedReads struct {
	dispatch.TaskIssueClient
	issues chan string
}

func (b askedReads) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	select {
	case b.issues <- issue:
	default:
	}
	return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND"}
}

func newEndedWaitRig(t *testing.T, deadline, byCommand bool) *endedWaitRig {
	t.Helper()
	r := &endedWaitRig{waitingStepRig: &waitingStepRig{newsRuleRig: newNewsRuleRig(t, byCommand)}, board: answeredWait(pathRoot),
		asked: askedReads{issues: make(chan string, 1)}}
	if deadline {
		wait, past := &r.board.People.Waits[0], time.Now().Add(-time.Minute)
		wait.Answered, wait.Deadline = nil, &past
		r.board.People.Asks[0].State, r.board.People.Asks[0].WaitingOn = "open", "human"
	}
	client := answeredWaitBoard{Client: r.client, snapshot: r.board}
	r.runner.dispatch = client
	r.w = &workflowRuntime{pool: r.pool, records: r.records, engine: r.engine, dispatch: client, dispatchProject: "LEGION", log: quietLogger()}
	reads, err := newTaskIssueQueue(r.w, r.asked, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.w.taskIssues = reads
	r.runner.readIssueAgain = r.w.readIssueAgain
	r.sup.deps.Store.(*store.Store).QueueStoppedSteps(r.w.queueStoppedStep)
	r.sup.deps.WaitTaskCurrent = func(ctx context.Context, c supervise.Claim, id string) (bool, error) {
		return r.w.waitTaskCurrent(ctx, c, id)
	}
	r.boots()
	r.hello(r.machine)
	if byCommand {
		return r
	}
	r.step(heldStepAsk)
	r.runs(record.OutboxKindSupervise)
	if held := r.machine.Claim(); held.Pending == nil || !held.Pending.ConfirmedAt.IsZero() {
		t.Fatalf("UNKNOWN: the architect holds %+v, want a task that it has not taken", held.Pending)
	}
	return r
}

// reads is what the daemon does each time it reads the issue's workflow.
func (r *endedWaitRig) reads() {
	r.t.Helper()
	if err := r.w.reconcilePersonWaits(r.ctx, r.board); err != nil {
		r.t.Fatalf("read the waits of the issue: %v", err)
	}
}

// wantsReadAfter wants the lift of the stop to ask for a read of the issue: nothing else would queue the word of the ended
// wait.
func (r *endedWaitRig) wantsReadAfter(lift func()) {
	r.t.Helper()
	select {
	case issue := <-r.asked.issues:
		r.t.Fatalf("UNKNOWN: a read of %s was asked for before the retry", issue)
	default:
	}
	lift()
	if issue := testwait.Receive(r.t, "the read of the issue that the lift of the stop asks for", r.asked.issues); issue != pathRoot {
		r.t.Fatalf("the lift of the stop asks for a read of %s, want %s", issue, pathRoot)
	}
}

func (r *endedWaitRig) retries() {
	r.t.Helper()
	r.asks(supervise.RequestAskedRetry{Claim: r.token, By: supervise.AskedByOperator})
}

func (r *endedWaitRig) staysStopped(after string) {
	r.t.Helper()
	held := r.machine.Claim()
	if waits := r.waitingSteps(); !held.StopHolds() || held.State != supervise.StateQueued || waits != 0 {
		r.t.Fatalf("after %s the architect is %s, its stop holds: %t, and %d starts wait; want it stopped, and no start", after, held.State, held.StopHolds(), waits)
	}
}

// moves writes the issue's row as a change of its status does, and a raise starts the issue's next generation.
func (r *endedWaitRig) moves(status string, raise int) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update issues set status = $2, generation = generation + $3, tree_generation = tree_generation + $3
		where key = $1`, pathRoot, status, raise); err != nil {
		r.t.Fatalf("move %s to %s: %v", pathRoot, status, err)
	}
}

func (r *endedWaitRig) heard() (times int) {
	for _, task := range r.typed {
		times += strings.Count(task, "Your wait wait-1 on")
	}
	for _, sent := range r.sent {
		times += strings.Count(sent.Text, "Your wait wait-1 on")
	}
	return times
}

func TestTheEndOfAWaitReachesAnArchitectThatAPersonStoppedOnceItIsRetried(t *testing.T) {
	t.Parallel()
	queued := func(r *endedWaitRig) {
		r.reads()
		r.runs(record.OutboxKindSupervise)
		if waits := r.waitingSteps(); waits != 1 {
			r.t.Fatalf("UNKNOWN: %d starts wait behind the task that the architect holds, want the word of its wait", waits)
		}
	}
	for name, event := range map[string]func(r *endedWaitRig){
		"without a stop": queued,
		"the issue's next generation starts as the word waits": func(r *endedWaitRig) {
			queued(r)
			r.moves("in_progress", 1)
			r.reads()
			r.works()
			if got := r.heard(); got != 1 {
				r.t.Fatalf("no read of the issue comes after the one of its new generation, and the architect heard %d times that its wait ended, want once", got)
			}
		},
		"the issue leaves the workflow as the word waits, and comes back": func(r *endedWaitRig) {
			queued(r)
			r.moves("backlog", 0)
			r.runs(record.OutboxKindSupervise)
			if waits := r.waitingSteps(); waits != 0 {
				r.t.Fatalf("UNKNOWN: %d starts wait in an issue that left the workflow, want none", waits)
			}
			r.moves("in_progress", 1)
		},
		"the word waits, and the stop cancels it": func(r *endedWaitRig) {
			queued(r)
			r.aPersonStops()
			r.runs(record.OutboxKindSupervise)
			r.staysStopped("the end of the word's start")
			r.wantsReadAfter(r.retries)
		},
		"the word waits, and the retry comes before its start ran under the stop": func(r *endedWaitRig) {
			queued(r)
			r.aPersonStops()
			r.retries()
		},
		"the wait ends under the stop": func(r *endedWaitRig) {
			r.aPersonStops()
			for range 2 {
				r.reads()
				r.staysStopped("a read of the ended wait")
				r.runs(record.OutboxKindSupervise)
				r.staysStopped("a read of the ended wait, and the rows it queued")
			}
			r.wantsReadAfter(r.retries)
		},
		"the wait ends under the stop, and a newer start lifts it": func(r *endedWaitRig) {
			r.aPersonStops()
			r.reads()
			r.runs(record.OutboxKindSupervise)
			r.staysStopped("a read of the ended wait")
			r.inTx(func(tx pgx.Tx) error {
				root, err := r.records.Issue(r.ctx, tx, pathRoot)
				if err != nil {
					return err
				}
				row, err := record.NewOutboxRow(pathRoot, record.SuperviseRequest{Op: "start", Tree: root.Tree, Role: claim.RoleArchitect,
					Generation: root.GenerationOf("start", claim.RoleArchitect), Task: "Read the plan."}, time.Now())
				if err != nil {
					return err
				}
				return r.records.Enqueue(r.ctx, tx, row)
			})
			r.wantsReadAfter(func() { r.runs(record.OutboxKindSupervise) })
			if r.machine.Claim().StopHolds() {
				r.t.Fatal("UNKNOWN: a newer start did not lift the stop")
			}
		},
		"the word is newer than the stop": func(r *endedWaitRig) {
			r.reads()
			r.sup.deps.StopRow = func(context.Context) (int64, error) { return 1, nil }
			r.boots()
			r.hello(r.machine)
			r.aPersonStops()
			r.runs(record.OutboxKindSupervise)
			r.staysStopped("a word whose start is newer than the stop")
			r.retries()
		},
		"the stop comes once the word's start has passed the check": func(r *endedWaitRig) {
			r.reads()
			stopped := false
			r.runner.passedStartStop = func(context.Context, record.OutboxRow) {
				if !stopped {
					stopped = true
					r.aPersonStops()
				}
			}
			r.runs(record.OutboxKindSupervise)
			if held := r.machine.Claim(); !stopped || held.State != supervise.StateQueued {
				r.t.Fatalf("the stop ran: %t, and the architect is %s, want it stopped", stopped, held.State)
			}
			r.retries()
		},
		"the stop took its number before the word, and is stored once the word's start has passed the check": func(r *endedWaitRig) {
			r.sup.deps.StopRow = func(context.Context) (int64, error) { return 1, nil }
			r.boots()
			r.hello(r.machine)
			r.reads()
			stopped := false
			r.runner.passedStartStop = func(context.Context, record.OutboxRow) {
				if !stopped {
					stopped = true
					r.aPersonStops()
				}
			}
			r.runs(record.OutboxKindSupervise)
			if !stopped {
				r.t.Fatal("UNKNOWN: no start of the word passed the check")
			}
			r.staysStopped("a word that is newer than the number of a stop stored after the check")
			r.retries()
		},
		"the word is given, and the stop comes before the end of its start is stored": func(r *endedWaitRig) {
			r.works()
			r.reads()
			lost := errors.New("the connection broke before the commit")
			r.runner.failFinish = func(record.OutboxRow) error { return lost }
			r.runs(record.OutboxKindSupervise)
			r.runner.failFinish = nil
			if held := r.machine.Claim(); held.Pending == nil || !strings.Contains(held.Pending.Task, "Your wait wait-1 on") || r.waitingSteps() != 1 {
				r.t.Fatalf("UNKNOWN: the architect holds %+v, and %d starts wait; want the word of its wait, and its start still in the outbox", held.Pending, r.waitingSteps())
			}
			r.aPersonStops()
			r.runs(record.OutboxKindSupervise)
			r.staysStopped("the end of the start of a word that the architect was given")
			r.retries()
		},
		"the stop is lifted while the word's start ends": func(r *endedWaitRig) {
			queued(r)
			r.aPersonStops()
			lifted := false
			r.runner.failFinish = func(record.OutboxRow) error {
				if !lifted {
					lifted = true
					r.retries()
					r.reads()
				}
				return nil
			}
			r.runs(record.OutboxKindSupervise)
			if !lifted {
				r.t.Fatal("UNKNOWN: no start ended under the stop")
			}
			if waits := r.waitingSteps(); waits != 1 {
				r.t.Fatalf("%d starts wait after a lift that came while the word ended, want the word: the read after the lift took it for queued", waits)
			}
		},
		"two stops and two retries": func(r *endedWaitRig) {
			queued(r)
			for range 2 {
				r.aPersonStops()
				r.runs(record.OutboxKindSupervise)
				r.reads()
				r.runs(record.OutboxKindSupervise)
				r.staysStopped("the end of the word's start, and a read")
				r.retries()
			}
		},
		"the daemon starts again under the stop": func(r *endedWaitRig) {
			queued(r)
			r.aPersonStops()
			r.runs(record.OutboxKindSupervise)
			r.boots()
			r.reads()
			r.runs(record.OutboxKindSupervise)
			r.staysStopped("a restart of the daemon, and a read")
			r.retries()
		},
	} {
		for _, deadline := range []bool{false, true} {
			end := map[bool]string{false: "by an answer", true: "by its deadline"}[deadline]
			t.Run(name+", "+end, func(t *testing.T) {
				t.Parallel()
				r := newEndedWaitRig(t, deadline, false)
				event(r)
				for range 2 {
					r.reads()
					r.works()
				}
				if got := r.heard(); got != 1 {
					t.Fatalf("the architect heard %d times that its wait ended, want once", got)
				}
				r.aPersonStops()
				r.runs(record.OutboxKindSupervise)
				r.retries()
				r.reads()
				r.works()
				if got := r.heard(); got != 1 {
					t.Errorf("a stop and a retry of an architect that heard of its wait told it again: %d times", got)
				}
			})
		}
	}
}

// TestTheEndOfAWaitDoesNotStartAStoppedArchitectOfCommands: an architect that takes its tasks by command hears of the end
// of its wait as a message, and a person's stop holds there as it does for a typed one.
func TestTheEndOfAWaitDoesNotStartAStoppedArchitectOfCommands(t *testing.T) {
	t.Parallel()
	for name, event := range map[string]func(r *endedWaitRig){
		"without a stop": func(*endedWaitRig) {},
		"the issue's next generation starts as the word waits": func(r *endedWaitRig) {
			r.reads()
			r.moves("in_progress", 1)
			r.works()
			if got := r.heard(); got != 1 {
				r.t.Fatalf("the architect heard %d times that its wait ended, want once", got)
			}
		},
		"the word waits, and the stop cancels it": func(r *endedWaitRig) {
			r.reads()
			r.aPersonStops()
			r.runs(record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			r.staysStopped("the end of the word's start")
			r.retries()
		},
		"the wait ends under the stop": func(r *endedWaitRig) {
			r.aPersonStops()
			r.reads()
			r.runs(record.OutboxKindSupervise, record.OutboxKindAgentMessage)
			r.staysStopped("a read of the ended wait")
			r.retries()
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newEndedWaitRig(t, false, true)
			event(r)
			for range 2 {
				r.reads()
				r.works()
			}
			if got := r.heard(); got != 1 {
				t.Fatalf("the architect of commands heard %d times that its wait ended, want once", got)
			}
		})
	}
}
