package daemon

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/report"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/notify"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
)

const deadWaitID = "4b1f3c52-6d1b-4c43-9a43-0f0c1d2e3f40"

// deadWaitDispatch serves the snapshot of the task whose agent died, and ends its wait as Dispatch does: also for a launch
// whose process ended, and for no other launch. The daemon ends this wait for its time alone, so it takes no other reason.
type deadWaitDispatch struct {
	*repairDispatch
	f     *secondDeathRepair
	proof report.TaskWaitProof
	ended []report.WaitEndReason
	// refuses is how many ends of the wait fail before Dispatch takes one.
	refuses int
}

func (d *deadWaitDispatch) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != d.f.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected read of %s", issue)
	}
	return d.f.snapshot, nil
}

func (d *deadWaitDispatch) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, _ string, _ claim.TaskLaunchProof) (bool, error) {
	return !slices.Contains(d.retired, launch.Launch), nil
}

func (d *deadWaitDispatch) DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("nobody declares a wait here")
}

func (d *deadWaitDispatch) EndTaskWait(_ context.Context, _, id string, end report.TaskWaitEnd) (report.TaskWait, error) {
	if id != deadWaitID || end.TaskWaitProof != d.proof {
		return report.TaskWait{}, fmt.Errorf("unexpected end of the wait %s with %+v", id, end)
	}
	if d.refuses > 0 {
		d.refuses--
		return report.TaskWait{}, errors.New("Dispatch returned 503")
	}
	held := *d.f.snapshot.People.Waits[0].TaskWait
	at := time.Now().UTC()
	held.EndedAt, held.Current, held.EndReason = &at, false, end.EndReason
	d.f.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: id, TaskWait: &held}}}
	d.ended = append(d.ended, end.EndReason)
	return held, nil
}

// RetireReportLaunch takes the end that the launch has when a stop ended its process: the claim then holds no end to compare.
func (d *deadWaitDispatch) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if c := d.f.persisted(); c.Locator != nil || !c.ProcessEndedAt().IsZero() {
		return d.repairDispatch.RetireReportLaunch(ctx, issue, attempt, number)
	}
	if l := d.f.latest(); l.Launch != number || l.EndedAt == nil || l.BindingID != d.confirmed[number].BindingID {
		return report.Retirement{}, fmt.Errorf("launch %d is retired without a saved end: %+v", number, l)
	}
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}

type deadWaitRig struct {
	*secondDeathRepair
	board  *deadWaitDispatch
	runner *outbox
	now    time.Time
	sent   []notify.Message
	answer error
}

// newDeadWaitRig is a task whose agent declared a wait and lost its process, by a death or by a stop: launch two is over, its
// claim is queued, and Dispatch has not retired the launch.
func newDeadWaitRig(t *testing.T, waits, stopped bool) *deadWaitRig {
	t.Helper()
	launched := newSecondDeathRepair
	if stopped {
		launched = newSecondLaunch
	}
	r := newWaitRig(launched(t), waits)
	if stopped {
		r.stops()
	}
	return r
}

// newWaitRig gives the task of f its slot and plan, and a wait that the session of launch two declared.
func newWaitRig(f *secondDeathRepair, waits bool) *deadWaitRig {
	t := f.t
	t.Helper()
	r := &deadWaitRig{secondDeathRepair: f, now: time.Now().UTC().Truncate(time.Microsecond)}
	launch := f.latest()
	if launch.Session == "" {
		if err := f.st.RecordTaskSession(f.ctx, launch, f.persisted().Session); err != nil {
			t.Fatalf("bind launch two to its session: %v", err)
		}
		launch = f.latest()
	}
	r.board = &deadWaitDispatch{repairDispatch: f.client, f: f, proof: launch.TaskWaitProof()}
	f.w.dispatch, f.w.records, f.w.log, f.w.now = r.board, record.NewStore(), quietLogger(), func() time.Time { return r.now }
	r.runner = &outbox{pool: f.st.Pool(), records: f.w.records, now: f.w.now, project: "legion", dispatchProject: "LEGION",
		dispatch: r.board, log: quietLogger(), supervisor: f.rig.sup, reportSender: func(_ context.Context, m notify.Message) error {
			r.sent = append(r.sent, m)
			return r.answer
		}}
	if _, err := f.st.Pool().Exec(f.ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`,
		custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	f.snapshot.Status, f.snapshot.Labeled, f.snapshot.Admission.Eligible = "in_progress", true, true
	f.snapshot.Attempts[0].Launches[1].Session = launch.Session
	f.slot.ID, f.slot.Role = secondDeathTask, string(claim.RoleImplementer)
	f.snapshot.Tasks = []dispatch.WorkflowTaskSlot{f.slot}
	f.snapshot.Plan = &dispatch.WorkflowPlan{ID: "plan-1", Source: "architect", Tasks: []dispatch.WorkflowTask{f.snapshot.Attempts[0].Definition}}
	if waits {
		held := report.TaskWait{ID: deadWaitID, Task: secondDeathTask, Attempt: custodyTestAttempt, Launch: launch.Launch, Session: launch.Session,
			WaitingOn: "the merge queue", WakeAt: r.now.Add(time.Hour), DeclaredAt: r.now, Current: true}
		f.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: deadWaitID, Current: true, TaskWait: &held}}}
	}
	return r
}

// stops ends the agent's turn and then its session, as a pause does: the claim then holds neither the process nor its end.
func (r *deadWaitRig) stops() {
	r.t.Helper()
	for _, event := range []supervise.Event{supervise.StreamTurnEnd{Claim: r.second.Claim},
		supervise.RequestEnd{Claim: r.second.Claim, Reason: "the project is paused"}} {
		if err := r.m.Handle(r.ctx, event); err != nil {
			r.t.Fatalf("handle %T: %v", event, err)
		}
		r.m.Wait()
	}
	if c := r.persisted(); c.Locator != nil || !c.ProcessEndedAt().IsZero() || c.Generation != r.second.ProcessGeneration {
		r.t.Fatalf("the stopped claim is %s with the process %+v of generation %d, ended at %s, want none and no end", c.State, c.Locator, c.Generation, c.ProcessEndedAt())
	}
}

// passes lets the daemon read the issue and run what is due, five minutes apart.
func (r *deadWaitRig) passes(times int) {
	r.t.Helper()
	for range times {
		if err := r.w.applyTaskSnapshot(r.ctx, r.snapshot, nil, nil); err != nil {
			r.t.Fatalf("read the issue: %v", err)
		}
		if err := r.runner.RunOnce(r.ctx); err != nil {
			r.t.Fatalf("run the outbox: %v", err)
		}
		r.now = r.now.Add(5 * time.Minute)
	}
}

func TestTheNextLaunchStartsWhenTheWaitOfADeadAgentEnds(t *testing.T) {
	t.Parallel()
	for _, stopped := range []bool{false, true} {
		t.Run(fmt.Sprintf("without a wait the next launch starts at once (the control), stopped=%t", stopped), func(t *testing.T) {
			t.Parallel()
			r := newDeadWaitRig(t, false, stopped)
			before := r.starts()
			r.passes(1)
			if got := r.latest(); got.Launch != 3 || r.starts() != before+1 {
				t.Fatalf("the task stands at launch %d after %d starts, want launch 3 after one", got.Launch, r.starts()-before)
			}
		})
	}
	unknown := fmt.Errorf("send the message: listener returned 404: %w", notify.ErrRefused)
	for name, c := range map[string]struct {
		answer  error
		stopped bool
	}{
		"Envoy knows no such session":                            {answer: unknown},
		"Envoy knows no such session, and the agent was stopped": {answer: unknown, stopped: true},
		"Envoy has an outage of its own":                         {answer: errors.New("send the message: listener returned 503")},
		"Envoy takes the message":                                {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newDeadWaitRig(t, true, c.stopped)
			r.answer = c.answer
			before := r.starts()
			r.passes(6)
			if got := r.latest(); got.Launch != 2 || r.starts() != before || len(r.board.ended) != 0 || len(r.sent) != 0 {
				t.Fatalf("while the wait stands the task is at launch %d after %d starts, %d ends of the wait and %d messages, want nothing done",
					got.Launch, r.starts()-before, len(r.board.ended), len(r.sent))
			}
			r.now = r.now.Add(time.Hour)
			r.passes(24)
			if got := r.latest(); got.Launch != 3 || r.starts() != before+1 || !slices.Equal(r.board.ended, []report.WaitEndReason{report.WaitEndDeadline}) {
				t.Errorf("two hours after the time of the wait the task is at launch %d after %d starts and the ends %q of the wait, "+
					"want launch 3 after one start and one end by the deadline", got.Launch, r.starts()-before, r.board.ended)
			}
			if len(r.sent) != 0 {
				t.Errorf("the dead session was sent %d messages, the first %q, want none", len(r.sent), r.sent[0].Text)
			}
		})
	}
}
