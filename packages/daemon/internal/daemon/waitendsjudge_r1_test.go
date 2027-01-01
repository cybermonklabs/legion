package daemon

// Scratch tests of the tester of INFRA-8609, R1 of spec v35: while an agent has an open declared wait, the daemon holds the
// message that a task waits for it, and sends it when the wait ends, however it ended, also when it ended while the daemon
// was down.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	r1jSeeds      = 160
	r1jOtherIssue = "SOURCE-31"
	r1jAttemptA   = "5d1e2f3a-4b5c-4d6e-8f70-8192a3b4c5d6"
	r1jAttemptB   = "6e2f3a4b-5c6d-4e7f-9081-92a3b4c5d6e7"
	r1jAttemptC   = "7f3a4b5c-6d7e-4f80-a192-a3b4c5d6e7f8"
)

// r1jBoard is Dispatch as the notices read it: the issue of the wait, an issue of another project, waits of other agents beside
// the agent's own wait, and a time while Dispatch is away.
type r1jBoard struct {
	*deadWaitDispatch
	rig       *r1jRig
	foreign   map[string][]report.TaskWait
	awayUntil time.Time
	reads     int
}

func (b *r1jBoard) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	b.reads++
	if b.rig.now.Before(b.awayUntil) {
		return dispatch.WorkflowSnapshot{}, errors.New("Dispatch returned 503")
	}
	snapshot := dispatch.WorkflowSnapshot{Issue: issue, Project: "SOURCE"}
	if issue != r1jOtherIssue {
		var err error
		if snapshot, err = b.deadWaitDispatch.WorkflowSnapshot(ctx, issue); err != nil {
			return snapshot, err
		}
	}
	if extra := b.foreign[issue]; len(extra) > 0 {
		people := &dispatch.WorkflowPeople{}
		if snapshot.People != nil {
			people.Waits = append(people.Waits, snapshot.People.Waits...)
		}
		for _, held := range extra {
			people.Waits = append(people.Waits, dispatch.WorkflowWait{ID: held.ID, Current: held.Current, TaskWait: &held})
		}
		snapshot.People = people
	}
	return snapshot, nil
}

// r1jOther is the launch of another task for the waiting agent, and what the agent heard of it.
type r1jOther struct {
	launch store.SavedTaskLaunch
	at     time.Time
	unread bool
	msgs   int
	last   time.Time
}

// r1jRig is the agent of launch two (the rig of task_wait_ends_test.go) with the daemon's notices about its other tasks.
type r1jRig struct {
	*liveWaitRig
	b         *r1jBoard
	people    *dispatch.WorkflowPeople
	notices   *taskwayNotices
	told      []notify.Message
	others    []*r1jOther
	texts     int
	alive     bool
	hasWait   bool
	start     time.Time
	blockedAt time.Time
	deadHeld  int
	ops       []string
	failed    bool
}

func newR1jRig(t *testing.T) *r1jRig {
	t.Helper()
	r := &r1jRig{liveWaitRig: newLiveWaitRig(t), alive: true}
	r.start = r.now
	r.people = r.snapshot.People
	r.snapshot.People = nil
	r.b = &r1jBoard{deadWaitDispatch: r.board, rig: r, foreign: map[string][]report.TaskWait{}}
	r.w.dispatch = r.b
	r.startsNotices()
	return r
}

func (r *r1jRig) startsNotices() {
	agents, registry, _ := r.runs.held()
	r.notices = newTaskwayNotices(registry, agents, r.st, r, givesWork, r.w.declaredWaitStands,
		func(_ context.Context, m notify.Message) error {
			r.told = append(r.told, m)
			return nil
		}, "LEGION", r.w.now, quietLogger())
}

// TaskLaunchText says that the agent read each task but the other tasks whose text it has not read yet.
func (r *r1jRig) TaskLaunchText(_ context.Context, launch claim.TaskLaunch, _ string, _ claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	r.texts++
	now := r.now
	text := &report.SavedTaskText{BoundAt: &now}
	if o := r.other(launch); o == nil || !o.unread {
		text.ReadAt = &now
	}
	return dispatch.TaskLaunchWord{Eligible: true, TaskText: text}, nil
}

func (r *r1jRig) other(launch claim.TaskLaunch) *r1jOther {
	for _, o := range r.others {
		if o.launch.TaskLaunch == launch {
			return o
		}
	}
	return nil
}

func (r *r1jRig) op(format string, args ...any) { r.ops = append(r.ops, fmt.Sprintf(format, args...)) }
func (r *r1jRig) rel() time.Duration            { return r.now.Sub(r.start) }

func (r *r1jRig) failf(format string, args ...any) {
	r.t.Helper()
	if !r.failed {
		r.t.Errorf("the order so far: %s", strings.Join(r.ops, " "))
		r.failed = true
	}
	r.t.Errorf(format, args...)
}

func (r *r1jRig) launchOther(issue, task, attempt string) {
	r.t.Helper()
	launch := claim.TaskLaunch{Issue: issue, Task: task, Attempt: attempt, Launch: 1}
	saved, err := r.st.ReserveRunningTaskLaunch(r.ctx, launch, r.team, r.second.Claim, r.second.ProcessGeneration)
	if err == nil {
		err = r.st.RecordTaskSession(r.ctx, saved, r.board.proof.Session)
	}
	if err != nil {
		r.t.Fatalf("give the agent the launch of %s %s: %v", issue, task, err)
	}
	r.others = append(r.others, &r1jOther{launch: saved, at: r.now, unread: true})
}

func (r *r1jRig) declare(ownJob *bool, wake time.Duration) {
	held := r.people.Waits[0].TaskWait
	held.OwnJob, held.DeclaredAt, held.WakeAt = ownJob, r.now, r.now.Add(wake)
	r.snapshot.People = r.people
	r.liveWaitRig.declared()
	r.hasWait = true
}

func (r *r1jRig) wakeAt() time.Time { return r.people.Waits[0].TaskWait.WakeAt }

func (r *r1jRig) ownStands() bool {
	p := r.snapshot.People
	return p != nil && len(p.Waits) > 0 && p.Waits[0].TaskWait != nil && p.Waits[0].TaskWait.Current
}

func (r *r1jRig) look() {
	r.t.Helper()
	err := errors.Join(r.w.applyTaskSnapshot(r.ctx, r.snapshot, nil, nil), r.runner.RunOnce(r.ctx))
	if err != nil && !strings.Contains(err.Error(), "503") {
		r.failf("a look at +%s: %v", r.rel(), err)
	}
}

func (r *r1jRig) kill() {
	f := r.secondDeathRepair
	f.t.Helper()
	f.clock.advance(time.Second)
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := f.m.Handle(f.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *f.second.ProcessLocator, Kind: runtime.Gone, At: f.clock.Now()}}); err != nil {
		f.t.Fatalf("observe the death of launch two: %v", err)
	}
	f.m.Wait()
	r.runs.Forgot(r.second.Claim, false)
	r.alive = false
}

func (r *r1jRig) restart() {
	r.restarts()
	r.startsNotices()
}

func r1jGap(k int) time.Duration {
	gap := 30 * time.Second
	for i := 1; i < k && gap < 5*time.Minute; i++ {
		gap *= 2
	}
	return min(gap, 5*time.Minute)
}

// deadline is the latest time by which the agent must have a message about o: the pace of the notices without any wait
// (30 seconds, then twice as long each time, at most 5 minutes), or a minute after the last look that a wait or an absent
// Dispatch held, whichever is later.
func (r *r1jRig) deadline(o *r1jOther) time.Time {
	next := o.at
	if o.msgs > 0 {
		next = o.last.Add(r1jGap(o.msgs))
	}
	d := next.Add(10 * time.Second)
	if held := r.blockedAt.Add(time.Minute); !r.blockedAt.IsZero() && held.After(d) {
		d = held
	}
	return d
}

// pass lets the notices look once, and checks what they sent.
func (r *r1jRig) pass(stage string) {
	r.t.Helper()
	stands, away := r.ownStands(), r.now.Before(r.b.awayUntil)
	before := len(r.told)
	r.notices.pass(r.ctx)
	for _, m := range r.told[before:] {
		var o *r1jOther
		for _, c := range r.others {
			if strings.Contains(m.Text, fmt.Sprintf(": %s, attempt %s, launch 1.", c.launch.Task, c.launch.Attempt)) {
				o = c
			}
		}
		switch {
		case o == nil:
			r.failf("%s: at +%s a message about a task the agent has no other launch of: %q", stage, r.rel(), m.Text)
			continue
		case m.Target != r.board.proof.Session:
			r.failf("%s: at +%s a message about %s goes to %s, want %s", stage, r.rel(), o.launch.Task, m.Target, r.board.proof.Session)
		case stands && r.alive:
			r.failf("%s: at +%s a message about %s went out while the agent's wait stands in Dispatch", stage, r.rel(), o.launch.Task)
		case stands:
			r.deadHeld++
		}
		o.msgs, o.last = o.msgs+1, r.now
	}
	if stands || away {
		r.blockedAt = r.now
	}
	if !r.alive {
		return
	}
	for _, o := range r.others {
		if d := r.deadline(o); o.unread && r.now.After(d) {
			r.failf("%s: at +%s the agent has had no message about %s (issue %s) since +%s, want one by +%s (wait stands %t, Dispatch away %t)",
				stage, r.rel(), o.launch.Task, o.launch.Issue, r1jLater(o.last, o.at).Sub(r.start), d.Sub(r.start), stands, away)
			o.msgs, o.last = o.msgs+1, r.now
		}
	}
}

// advance lets d of daemon time pass: the notices look each 5 seconds, and the daemon reads the issue each 30 seconds.
func (r *r1jRig) advance(stage string, d time.Duration) {
	r.t.Helper()
	for until := r.now.Add(d); r.now.Before(until); {
		r.now = r.now.Add(taskNoticePace)
		if (r.now.Sub(r.start)/taskNoticePace)%6 == 0 {
			r.look()
		}
		r.pass(stage)
	}
}

func r1jLater(a, b time.Time) time.Time {
	if a.After(b) {
		return a
	}
	return b
}

func r1jBool(b *bool) string {
	if b == nil {
		return "absent"
	}
	return fmt.Sprint(*b)
}

func (r *r1jRig) foreignWait(kind int) {
	waits := []struct {
		issue string
		wait  report.TaskWait
		name  string
	}{
		{custodyTestIssue, report.TaskWait{ID: "f1", Task: "test", Attempt: r1jAttemptC, Launch: 1, Session: "another-agent", Current: true}, "another-agent"},
		{custodyTestIssue, report.TaskWait{ID: "f2", Task: secondDeathTask, Attempt: custodyTestAttempt, Launch: 1, Session: "session-of-launch-1", Current: true}, "earlier-process"},
		{custodyTestIssue, report.TaskWait{ID: "f3", Task: secondDeathTask, Attempt: custodyTestAttempt, Launch: r.second.Launch, Session: "an-earlier-session", Current: true}, "earlier-session-same-launch"},
		{r1jOtherIssue, report.TaskWait{ID: "f4", Task: "check", Attempt: r1jAttemptB, Launch: 1, Session: "an-earlier-session", Current: true}, "other-project-earlier-session"},
	}
	w := waits[kind]
	w.wait.WakeAt = r.now.Add(10 * time.Hour)
	r.b.foreign[w.issue] = append(r.b.foreign[w.issue], w.wait)
	r.op("foreign-wait(%s)", w.name)
}

var r1jTallies = struct {
	sync.Mutex
	n map[string]int
}{n: map[string]int{}}

func r1jRun(t *testing.T, seed int) {
	rnd := rand.New(rand.NewPCG(uint64(seed), 35))
	r := newR1jRig(t)
	var ownJob *bool
	switch rnd.IntN(3) {
	case 1:
		ownJob = new(false)
	case 2:
		ownJob = new(true)
	}
	r.op("seed=%d own_job=%s", seed, r1jBool(ownJob))
	launched := map[string]bool{}
	turn := 1
	for range 24 {
		switch op := rnd.IntN(16); {
		case op < 3:
			if rnd.IntN(2) == 0 && !launched["same"] {
				launched["same"] = true
				r.launchOther(custodyTestIssue, "review", r1jAttemptA)
				r.op("launch-other(same issue)@%s", r.rel())
			} else if !launched["other"] {
				launched["other"] = true
				r.launchOther(r1jOtherIssue, "check", r1jAttemptB)
				r.op("launch-other(other project)@%s", r.rel())
			}
		case op < 5:
			if !r.hasWait && r.alive {
				wake := time.Duration(10+rnd.IntN(31))*time.Minute + 2*time.Second
				r.declare(ownJob, wake)
				r.op("declare(wake +%s)@%s", wake, r.rel())
			}
		case op == 5:
			if r.alive && r.hasWait {
				turn++
				r.runsTurn(fmt.Sprintf("turn-%d", turn))
				r.op("start-turn-%d@%s", turn, r.rel())
				r.look()
			}
		case op == 6:
			if r.alive {
				r.rests()
				r.op("rests")
			}
		case op == 7:
			if r.alive && r.hasWait && rnd.IntN(2) == 0 {
				r.kill()
				r.op("process-ends@%s", r.rel())
				r.look()
			}
		case op == 8:
			r.restart()
			r.op("daemon-restart@%s", r.rel())
		case op == 9:
			down := time.Duration(1+rnd.IntN(40)) * time.Minute
			r.now = r.now.Add(down)
			r.restart()
			r.op("daemon-down-for-%s-then-restart@%s", down, r.rel())
		case op == 10:
			away := time.Duration(30+rnd.IntN(150)) * time.Second
			r.b.awayUntil = r.now.Add(away)
			r.op("dispatch-away-for-%s@%s", away, r.rel())
		case op == 11:
			for _, o := range r.others {
				if o.unread && rnd.IntN(2) == 0 {
					o.unread = false
					r.op("reads(%s)@%s", o.launch.Task, r.rel())
					break
				}
			}
		case op == 12:
			r.foreignWait(rnd.IntN(4))
		default:
			r.advance("order", time.Duration(rnd.IntN(48))*taskNoticePace)
		}
		r.advance("order", time.Duration(rnd.IntN(12))*taskNoticePace)
	}
	r.op("settle@%s", r.rel())
	r.b.awayUntil = time.Time{}
	settle := 45 * time.Minute
	if r.hasWait {
		settle = max(settle, r.wakeAt().Sub(r.now)+15*time.Minute)
	}
	r.advance("settle", settle)
	if r.alive && r.hasWait && r.ownStands() {
		r.failf("after the settle (at +%s, the time of the wait at +%s) the wait stands", r.rel(), r.wakeAt().Sub(r.start))
	}
	for _, o := range r.others {
		if r.alive && o.unread && o.msgs == 0 {
			r.failf("after the settle the agent never got a message about %s", o.launch.Task)
		}
	}
	key := fmt.Sprintf("alive=%t wait=%t ends=%q others=%d", r.alive, r.hasWait, r.board.ended, len(r.others))
	if r.deadHeld > 0 {
		key += " messages-while-a-dead-agent's-wait-stands"
	}
	r1jTallies.Lock()
	r1jTallies.n[key]++
	r1jTallies.Unlock()
	if testing.Verbose() {
		t.Logf("WEJR1ORDER %s", strings.Join(r.ops, " "))
	}
}

// TestWaitEndsJudgeR1Orders plays random orders and checks the messages about the agent's other tasks after each look.
func TestWaitEndsJudgeR1Orders(t *testing.T) {
	t.Cleanup(func() {
		r1jTallies.Lock()
		defer r1jTallies.Unlock()
		keys := make([]string, 0, len(r1jTallies.n))
		for k := range r1jTallies.n {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			t.Logf("WEJR1TALLY %s: %d", k, r1jTallies.n[k])
		}
	})
	for seed := range r1jSeeds {
		t.Run(fmt.Sprintf("seed-%03d", seed), func(t *testing.T) {
			t.Parallel()
			r1jRun(t, seed)
		})
	}
}

// TestWaitEndsJudgeR1ForeignWaitsHoldNothing: a wait of another agent, of an earlier process or of an earlier session of the
// same launch holds no message.
func TestWaitEndsJudgeR1ForeignWaitsHoldNothing(t *testing.T) {
	t.Parallel()
	for kind, name := range []string{"another agent", "an earlier process", "an earlier session of the same launch", "an earlier session of the other project's launch"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newR1jRig(t)
			r.launchOther(custodyTestIssue, "review", r1jAttemptA)
			r.launchOther(r1jOtherIssue, "check", r1jAttemptB)
			r.foreignWait(kind)
			r.notices.pass(r.ctx)
			if len(r.told) != 2 {
				t.Errorf("with a wait of %s the agent got %d messages at the first look, want one for each of its 2 other tasks", name, len(r.told))
			}
		})
	}
}

// TestWaitEndsJudgeR1ReadsWhileAWaitStands counts Dispatch's reads while the agent's wait stands for three hours.
func TestWaitEndsJudgeR1ReadsWhileAWaitStands(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		others [][3]string
		issues int
	}{
		{"one other task of the same issue", [][3]string{{custodyTestIssue, "review", r1jAttemptA}}, 1},
		{"one other task of another project", [][3]string{{r1jOtherIssue, "check", r1jAttemptB}}, 2},
		{"two other tasks", [][3]string{{custodyTestIssue, "review", r1jAttemptA}, {r1jOtherIssue, "check", r1jAttemptB}}, 2},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			r := newR1jRig(t)
			r.declare(nil, 5*time.Hour)
			for _, o := range c.others {
				r.launchOther(o[0], o[1], o[2])
			}
			reads, texts := r.b.reads, r.texts
			const hours = 3
			for range hours * 3600 / int(taskNoticePace/time.Second) {
				r.notices.pass(r.ctx)
				r.now = r.now.Add(taskNoticePace)
			}
			looks := hours * 3600 / 30
			gotReads, gotTexts := r.b.reads-reads, r.texts-texts
			t.Logf("WEJR1READS %s: %d reads of Dispatch's waits and %d reads of task texts in %d hours", c.name, gotReads, gotTexts, hours)
			if len(r.told) != 0 {
				t.Errorf("while the wait stands the agent got %d messages, want none", len(r.told))
			}
			if gotTexts > (looks+2)*len(c.others) || gotTexts < (looks-2)*len(c.others) {
				t.Errorf("%s: %d reads of task texts in %d hours, want about %d (one each 30 seconds for each held launch)",
					c.name, gotTexts, hours, looks*len(c.others))
			}
			if gotReads > (looks+2)*c.issues || gotReads < (looks-2)*c.issues {
				t.Errorf("%s: %d reads of Dispatch's waits in %d hours, want about %d (one each 30 seconds for each of %d issues)",
					c.name, gotReads, hours, looks*c.issues, c.issues)
			}
		})
	}
}
