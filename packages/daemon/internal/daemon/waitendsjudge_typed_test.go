package daemon

// Scratch test of the tester of INFRA-8609 (#18092). It compiles at the base and at the head, and prints one trace for each
// seed, so that the traces of both commits can be compared: an agent of today (no launcher of its own) with a declared wait.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const wejTypedSeeds = 240

const wejTypedWaitID = "5c2a4d63-7e2c-4d54-8b54-1f1d2e3f4a51"

type wejTypedBoard struct {
	*repairDispatch
	f       *secondDeathRepair
	proof   report.TaskWaitProof
	ended   []report.WaitEndReason
	doubles int
	refuses int
	hidden  bool
}

func (d *wejTypedBoard) WorkflowSnapshot(_ context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	if issue != d.f.snapshot.Issue {
		return dispatch.WorkflowSnapshot{}, fmt.Errorf("unexpected read of %s", issue)
	}
	snapshot := d.f.snapshot
	if d.hidden {
		snapshot.People = nil
	}
	return snapshot, nil
}

func (d *wejTypedBoard) TaskLaunchEligible(_ context.Context, launch claim.TaskLaunch, _ string, _ claim.TaskLaunchProof) (bool, error) {
	return !slices.Contains(d.retired, launch.Launch), nil
}

func (d *wejTypedBoard) DeclareTaskWait(context.Context, string, string, report.TaskWaitDeclaration) (report.TaskWait, error) {
	return report.TaskWait{}, errors.New("nobody declares a wait here")
}

func (d *wejTypedBoard) EndTaskWait(_ context.Context, _, id string, end report.TaskWaitEnd) (report.TaskWait, error) {
	if id != wejTypedWaitID || end.TaskWaitProof != d.proof {
		return report.TaskWait{}, fmt.Errorf("unexpected end of the wait %s with %+v", id, end)
	}
	if d.refuses > 0 {
		d.refuses--
		return report.TaskWait{}, errors.New("Dispatch returned 503")
	}
	held := *d.f.snapshot.People.Waits[0].TaskWait
	if !held.Current {
		d.doubles++
		return held, nil
	}
	at := time.Now().UTC()
	held.EndedAt, held.Current, held.EndReason = &at, false, end.EndReason
	d.f.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: id, TaskWait: &held}}}
	d.ended = append(d.ended, end.EndReason)
	return held, nil
}

func (d *wejTypedBoard) RetireReportLaunch(ctx context.Context, issue, attempt string, number uint64) (report.Retirement, error) {
	if c := d.f.persisted(); c.Locator != nil || !c.ProcessEndedAt().IsZero() {
		return d.repairDispatch.RetireReportLaunch(ctx, issue, attempt, number)
	}
	if l := d.f.latest(); l.Launch != number || l.EndedAt == nil || l.BindingID != d.confirmed[number].BindingID {
		return report.Retirement{}, fmt.Errorf("launch %d is retired without a saved end: %+v", number, l)
	}
	d.retired = append(d.retired, number)
	return report.Retirement{}, nil
}

type wejTypedRig struct {
	*secondDeathRepair
	board       *wejTypedBoard
	runner      *outbox
	now         time.Time
	sent        []notify.Message
	startLaunch uint64
	startStarts int
	wake        time.Time
}

// newWejTypedRig is launch two of a task whose agent runs and declared a wait, due in an hour.
func newWejTypedRig(t *testing.T, ownJob *bool, hidden bool) *wejTypedRig {
	t.Helper()
	f := newSecondLaunch(t)
	r := &wejTypedRig{secondDeathRepair: f, now: time.Now().UTC().Truncate(time.Microsecond)}
	launch := f.latest()
	if launch.Session == "" {
		if err := f.st.RecordTaskSession(f.ctx, launch, f.persisted().Session); err != nil {
			t.Fatalf("bind launch two to its session: %v", err)
		}
		launch = f.latest()
	}
	r.board = &wejTypedBoard{repairDispatch: f.client, f: f, proof: launch.TaskWaitProof(), hidden: hidden}
	f.w.dispatch, f.w.records, f.w.log, f.w.now = r.board, record.NewStore(), quietLogger(), func() time.Time { return r.now }
	r.runner = r.newRunner()
	if _, err := f.st.Pool().Exec(f.ctx, `insert into slots (issue, index, admitted_at) values ($1, 0, now()) on conflict do nothing`,
		custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	f.snapshot.Status, f.snapshot.Labeled, f.snapshot.Admission.Eligible = "in_progress", true, true
	f.snapshot.Attempts[0].Launches[1].Session = launch.Session
	f.slot.ID, f.slot.Role = secondDeathTask, string(claim.RoleImplementer)
	f.snapshot.Tasks = []dispatch.WorkflowTaskSlot{f.slot}
	f.snapshot.Plan = &dispatch.WorkflowPlan{ID: "plan-1", Source: "architect", Tasks: []dispatch.WorkflowTask{f.snapshot.Attempts[0].Definition}}
	r.wake = r.now.Add(time.Hour)
	held := report.TaskWait{ID: wejTypedWaitID, Task: secondDeathTask, Attempt: custodyTestAttempt, Launch: launch.Launch, Session: launch.Session,
		WaitingOn: "the merge queue", WakeAt: r.wake, DeclaredAt: r.now, Current: true, OwnJob: ownJob}
	f.snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: wejTypedWaitID, Current: true, TaskWait: &held}}}
	r.startLaunch, r.startStarts = launch.Launch, f.starts()
	return r
}

// newRunner is the outbox of a daemon that started again: it holds nothing but the database.
func (r *wejTypedRig) newRunner() *outbox {
	return &outbox{pool: r.st.Pool(), records: record.NewStore(), now: r.w.now, project: "legion", dispatchProject: "LEGION",
		dispatch: r.board, log: quietLogger(), supervisor: r.rig.sup, reportSender: func(_ context.Context, m notify.Message) error {
			r.sent = append(r.sent, m)
			return nil
		}}
}

func (r *wejTypedRig) pass() error {
	snapshot, err := r.board.WorkflowSnapshot(r.ctx, r.snapshot.Issue)
	if err != nil {
		return err
	}
	return errors.Join(r.w.applyTaskSnapshot(r.ctx, snapshot, nil, nil), r.runner.RunOnce(r.ctx))
}

func (r *wejTypedRig) kill() {
	r.t.Helper()
	r.clock.advance(time.Second)
	r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := r.m.Handle(r.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *r.second.ProcessLocator, Kind: runtime.Gone, At: r.clock.Now()}}); err != nil {
		r.t.Fatalf("observe the death of launch two: %v", err)
	}
	r.m.Wait()
}

func (r *wejTypedRig) stop() {
	r.t.Helper()
	for _, event := range []supervise.Event{supervise.StreamTurnEnd{Claim: r.second.Claim},
		supervise.RequestEnd{Claim: r.second.Claim, Reason: "the project is paused"}} {
		if err := r.m.Handle(r.ctx, event); err != nil {
			r.t.Fatalf("handle %T: %v", event, err)
		}
		r.m.Wait()
	}
}

func (r *wejTypedRig) trace(seed int, step string, errs []string) string {
	keys := ""
	for _, m := range r.sent {
		if m.IdempotencyKey == "legion-task-wait/"+wejTypedWaitID {
			keys += "W"
		} else {
			keys += "R"
		}
		if m.Target != r.board.proof.Session {
			keys += "!"
		}
	}
	return fmt.Sprintf("WEJTYPED seed=%03d step=%s launch=%d starts=%d ends=%v doubles=%d sent=%d keys=%q errs=%d",
		seed, step, r.latest().Launch, r.starts()-r.startStarts, r.board.ended, r.board.doubles, len(r.sent), keys, len(errs))
}

// TestWaitEndsJudgeTyped drives random orders of looks, time, a death or a stop, a Dispatch that refuses ends, a wait that
// reaches Dispatch late and restarts of the daemon, and prints what the daemon did after each double look.
func TestWaitEndsJudgeTyped(t *testing.T) {
	t.Parallel()
	for seed := range wejTypedSeeds {
		t.Run(fmt.Sprintf("seed-%03d", seed), func(t *testing.T) {
			t.Parallel()
			rnd := rand.New(rand.NewPCG(uint64(seed), 0x7e57))
			var ownJob *bool
			own := "nil"
			switch rnd.IntN(3) {
			case 1:
				ownJob, own = new(false), "false"
			case 2:
				ownJob, own = new(true), "true"
			}
			hidden := rnd.IntN(4) == 0
			r := newWejTypedRig(t, ownJob, hidden)
			alive, visible, refused, gone, refusedAt := true, !hidden, false, "none", 99
			var errs []string
			var lines []string
			look := func(step string) {
				for range 2 {
					if err := r.pass(); err != nil {
						errs = append(errs, err.Error())
						if !strings.Contains(err.Error(), "503") {
							t.Errorf("%s: a look gives %v", step, err)
						}
					}
				}
				lines = append(lines, r.trace(seed, step, errs))
			}
			for step := range 24 {
				switch op := rnd.IntN(10); {
				case op < 4:
					look(fmt.Sprintf("%02d-look", step))
				case op < 6:
					r.now = r.now.Add(time.Duration(1+rnd.IntN(25)) * time.Minute)
				case op == 6:
					if alive && visible {
						alive = false
						if rnd.IntN(2) == 0 {
							r.kill()
							gone = fmt.Sprintf("killed@%02d", step)
						} else {
							r.stop()
							gone = fmt.Sprintf("stopped@%02d", step)
						}
					}
				case op == 7:
					if rnd.IntN(4) == 0 {
						r.board.refuses, refused = 1+rnd.IntN(3), true
						refusedAt = min(refusedAt, step)
					}
				case op == 8:
					if !visible {
						r.board.hidden, visible = false, true
					}
				default:
					r.runner = r.newRunner()
				}
			}
			r.board.hidden, r.board.refuses = false, 0
			look("settle")
			if r.now.Before(r.wake) {
				r.now = r.wake
			}
			r.now = r.now.Add(time.Minute)
			for range 6 {
				look("late")
				r.now = r.now.Add(5 * time.Minute)
			}
			lines = append(lines, r.trace(seed, "final", errs))
			t.Logf("WEJTYPED seed=%03d head own=%s hidden=%t refused=%t gone=%s refusedAt=%02d", seed, own, hidden, refused, gone, refusedAt)
			for _, line := range lines {
				t.Log(line)
			}
			if len(r.board.ended) != 1 {
				t.Errorf("after the time the wait has the ends %v, want one", r.board.ended)
			}
			if alive && (r.latest().Launch != r.startLaunch || r.starts() != r.startStarts) {
				t.Errorf("the agent runs, and the task is at launch %d after %d starts, want no next launch", r.latest().Launch, r.starts()-r.startStarts)
			}
			if !alive && (r.latest().Launch != r.startLaunch+1 || r.starts() != r.startStarts+1) {
				t.Errorf("the agent is gone, and the task is at launch %d after %d starts, want one next launch", r.latest().Launch, r.starts()-r.startStarts)
			}
		})
	}
}
