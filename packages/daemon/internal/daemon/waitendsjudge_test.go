package daemon

// Scratch tests of the tester of INFRA-8609 (#18092): random orders against a small model of the declared wait, the real
// wiring of a turn's start to a read of the issue, and the look and the wait's row at once.

import (
	"context"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	wejSeeds        = 300
	wejOutsideSeeds = 150
	wejTwoRounds    = 45
)

// wejTarget is one task whose agent, run by a launcher, declared the wait deadWaitID in a turn.
type wejTarget interface {
	look() error
	told(agent shimwire.LauncherAgent)
	ended(end shimwire.LauncherTurnEnd) error
	restart()
	kill()
	stop()
	canStop() bool
	forget()
	launch() uint64
	starts() int
	confirms() int
	ends() []report.WaitEndReason
	sent() []notify.Message
	refuse(n int)
	refusesLeft() int
	reveal()
	clock() *time.Time
	session() string
	wakeAt() time.Time
}

// wejOwn is the task of the team's own issue (the rig of task_wait_ends_test.go).
type wejOwn struct {
	r      *liveWaitRig
	people *dispatch.WorkflowPeople
}

func newWejOwn(t *testing.T, ownJob *bool, hidden bool) *wejOwn {
	t.Helper()
	r := newLiveWaitRig(t)
	o := &wejOwn{r: r, people: r.snapshot.People}
	// Whole minutes of the rig's clock never meet the time of the wait exactly.
	o.people.Waits[0].TaskWait.OwnJob = ownJob
	o.people.Waits[0].TaskWait.WakeAt = r.now.Add(time.Hour + 30*time.Second)
	if hidden {
		r.snapshot.People = nil
	}
	return o
}

func (o *wejOwn) look() error {
	err := o.r.w.applyTaskSnapshot(o.r.ctx, o.r.snapshot, nil, nil)
	return errors.Join(err, o.r.runner.RunOnce(o.r.ctx))
}

func (o *wejOwn) told(agent shimwire.LauncherAgent) { o.r.says(agent) }

func (o *wejOwn) ended(end shimwire.LauncherTurnEnd) error {
	end.Reason, end.At = launcherwire.EndReasonCompleted, o.r.now
	return o.r.runs.TurnEnded(o.r.ctx, o.r.second.Claim, "pod-1", shimwire.LauncherTurnEnded{ID: end.Turn,
		Generation: o.r.second.ProcessGeneration, Session: o.r.board.proof.Session, End: end})
}

func (o *wejOwn) restart() { o.r.restarts() }

func (o *wejOwn) kill() {
	f := o.r.secondDeathRepair
	f.t.Helper()
	f.clock.advance(time.Second)
	f.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := f.m.Handle(f.ctx, supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *f.second.ProcessLocator, Kind: runtime.Gone, At: f.clock.Now()}}); err != nil {
		f.t.Fatalf("observe the death of launch two: %v", err)
	}
	f.m.Wait()
}

func (o *wejOwn) stop()         { o.r.stops() }
func (o *wejOwn) canStop() bool { return true }
func (o *wejOwn) forget()       { o.r.runs.Forgot(o.r.second.Claim) }
func (o *wejOwn) launch() uint64 {
	return o.r.latest().Launch
}
func (o *wejOwn) starts() int { return o.r.starts() }
func (o *wejOwn) confirms() int {
	n := 0
	for _, c := range o.r.client.confirms {
		n += c
	}
	return n
}
func (o *wejOwn) ends() []report.WaitEndReason { return slices.Clone(o.r.board.ended) }
func (o *wejOwn) sent() []notify.Message       { return slices.Clone(o.r.sent) }
func (o *wejOwn) refuse(n int)                 { o.r.board.refuses = n }
func (o *wejOwn) refusesLeft() int             { return o.r.board.refuses }
func (o *wejOwn) reveal()                      { o.r.snapshot.People = o.people }
func (o *wejOwn) clock() *time.Time            { return &o.r.now }
func (o *wejOwn) session() string              { return o.r.board.proof.Session }
func (o *wejOwn) wakeAt() time.Time            { return o.people.Waits[0].TaskWait.WakeAt }

// wejOutsideBoard is Dispatch for a task of SOURCE-7 that the team of LEGION-209 works on. It can refuse ends of the wait, and
// can hold the wait back as a Dispatch that has not got it yet.
type wejOutsideBoard struct {
	*outsideWaitDispatch
	refuses int
	hidden  bool
}

func (b *wejOutsideBoard) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	snapshot, err := b.outsideWaitDispatch.WorkflowSnapshot(ctx, issue)
	if b.hidden && issue == b.source.Issue {
		snapshot.People = nil
	}
	return snapshot, err
}

func (b *wejOutsideBoard) EndTaskWait(ctx context.Context, issue, id string, end report.TaskWaitEnd) (report.TaskWait, error) {
	if b.refuses > 0 {
		b.refuses--
		return report.TaskWait{}, errors.New("Dispatch returned 503")
	}
	return b.outsideWaitDispatch.EndTaskWait(ctx, issue, id, end)
}

const wejOutsideSession = "outside-worker"

// wejOutside is such a task whose first agent registered, runs, and declared the wait in launch one.
type wejOutside struct {
	t        *testing.T
	task     string
	st       *store.Store
	rig      *issueRig
	w        *workflowRuntime
	runner   *outbox
	board    *wejOutsideBoard
	now      time.Time
	messages []notify.Message
	m        *supervise.Machine
	first    store.SavedTaskLaunch
	runs     *taskwayRuns
	said     uint64
}

func newWejOutside(t *testing.T, task string, ownJob *bool, hidden bool) *wejOutside {
	t.Helper()
	ctx := t.Context()
	st, take := newOutsideTakeOf(t, task)
	r := &wejOutside{t: t, task: task, st: st, rig: newIssueRig(t), now: time.Now().UTC().Truncate(time.Microsecond)}
	r.rig.sup.store, r.rig.sup.deps.Store = st, st
	r.rig.sup.deps.TaskClaim, r.rig.sup.deps.TaskProcessHeld = st.HasTaskClaim, st.TaskProcessHeld
	r.rig.sup.deps.Runtime = &outsideScopeFixture{Runtime: r.rig.rt, prove: func(context.Context, runtime.Locator, uint64) error { return nil }}
	source := outsideBeforeReservationSnapshot(take, true)
	source.Repository = new("example/project")
	if task == "@plan" {
		slot := source.Tasks[0]
		slot.Role, slot.LaunchReady = "planner", false
		source.Attempts[0].Definition.Role = "planner"
		source.Plan, source.Tasks, source.PlanTask = nil, nil, &slot
	}
	team := dispatch.WorkflowSnapshot{Issue: custodyTestIssue, Project: "LEGION", Open: true, Status: "in_progress", Labeled: true}
	grantTeamPlan(&team, take.TeamRun)
	r.board = &wejOutsideBoard{outsideWaitDispatch: &outsideWaitDispatch{source: source, team: team}}
	clock := func() time.Time { return r.now }
	r.w = &workflowRuntime{pool: st.Pool(), bootStore: st, dispatch: r.board, dispatchProject: "LEGION", projectID: r.rig.project,
		records: record.NewStore(), outbox: &outbox{supervisor: r.rig.sup}, log: quietLogger(), now: clock}
	r.runner = &outbox{pool: st.Pool(), records: r.w.records, now: clock, project: r.rig.project, dispatchProject: "LEGION",
		dispatch: r.board, log: quietLogger(), supervisor: r.rig.sup, reportSender: func(_ context.Context, m notify.Message) error {
			r.messages = append(r.messages, m)
			return nil
		}}
	if err := r.look(); err != nil {
		t.Fatalf("the first look: %v", err)
	}
	first := r.latest()
	if first.Launch != 1 || first.ProcessLocator == nil || r.starts() != 1 {
		t.Fatalf("the task stands at %+v after %d starts, want launch 1 after one", first, r.starts())
	}
	m, unpin, found, err := r.rig.sup.MachineOf(ctx, first.Claim)
	if err != nil || !found {
		t.Fatalf("read the agent's claim: found %t, %v", found, err)
	}
	t.Cleanup(unpin)
	r.rig.conns.Register(first.Claim, fake.NewConn())
	for _, ev := range []supervise.Event{
		supervise.RequestRegister{Claim: first.Claim, Generation: first.ProcessGeneration, Session: wejOutsideSession,
			SessionFile: "/sessions/" + wejOutsideSession + ".jsonl", PluginContract: api.DaemonAPIVersion()},
		supervise.RequestReady{Claim: first.Claim, Generation: first.ProcessGeneration, Session: wejOutsideSession},
	} {
		if err := m.Handle(ctx, ev); err != nil {
			t.Fatalf("register the agent: %v", err)
		}
	}
	if err := st.RecordTaskSession(ctx, first, wejOutsideSession); err != nil {
		t.Fatal(err)
	}
	r.board.source.Attempts[0].Launches = []dispatch.WorkflowLaunch{{Number: 1, Session: wejOutsideSession, BindingID: first.BindingID}}
	held := report.TaskWait{ID: deadWaitID, Task: first.Task, Attempt: first.Attempt, Launch: 1, Session: wejOutsideSession,
		WaitingOn: "the merge queue", WakeAt: r.now.Add(time.Hour + 30*time.Second), DeclaredAt: r.now, Current: true, OwnJob: ownJob}
	r.board.source.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{ID: deadWaitID, Current: true, TaskWait: &held}}}
	r.board.hidden = hidden
	r.m, r.first = m, first
	r.restart()
	return r
}

func (r *wejOutside) latest() store.SavedTaskLaunch {
	r.t.Helper()
	launch, found, err := r.st.LatestTaskLaunch(r.t.Context(), r.board.source.Issue, r.task, custodyTestAttempt)
	if err != nil || !found {
		r.t.Fatalf("read the newest launch: found %t, %v", found, err)
	}
	return launch
}

func (r *wejOutside) look() error {
	source, err := r.board.WorkflowSnapshot(r.t.Context(), r.board.source.Issue)
	if err != nil {
		return err
	}
	err = r.w.applyTaskSnapshot(r.t.Context(), source, r.board, nil)
	return errors.Join(err, r.runner.RunOnce(r.t.Context()))
}

func (r *wejOutside) told(agent shimwire.LauncherAgent) {
	r.said++
	agent.Session, agent.Conversation = wejOutsideSession, wejOutsideSession
	r.runs.AgentStateTold(r.first.Claim, "pod-1", r.said, shimwire.LauncherChild{Generation: r.first.ProcessGeneration, PID: 42, Agent: &agent})
}

func (r *wejOutside) ended(end shimwire.LauncherTurnEnd) error {
	end.Reason, end.At = launcherwire.EndReasonCompleted, r.now
	return r.runs.TurnEnded(r.t.Context(), r.first.Claim, "pod-1", shimwire.LauncherTurnEnded{ID: end.Turn,
		Generation: r.first.ProcessGeneration, Session: wejOutsideSession, End: end})
}

func (r *wejOutside) restart() {
	registry := taskway.NewRegistry()
	registry.Ordered(r.first.Claim, taskway.Run{Generation: r.first.ProcessGeneration, PodUID: "pod-1"})
	r.runs = newTaskwayRuns()
	r.runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, r.st,
		func() time.Time { return r.now }, quietLogger())
	r.w.agentRuns = r.runs
	old := r.runner
	r.runner = &outbox{pool: old.pool, records: record.NewStore(), now: old.now, project: old.project, dispatchProject: old.dispatchProject,
		dispatch: old.dispatch, log: old.log, supervisor: old.supervisor, reportSender: old.reportSender, agentRuns: r.runs}
}

func (r *wejOutside) kill() {
	r.t.Helper()
	r.rig.rt.ScriptProbe(fake.ProbeResult{Kind: runtime.Gone})
	if err := r.m.Handle(r.t.Context(), supervise.RuntimeObservation{Observation: runtime.Observation{
		Locator: *r.first.ProcessLocator, Kind: runtime.Gone, At: time.Now()}}); err != nil {
		r.t.Fatalf("observe the death of the agent: %v", err)
	}
}

func (r *wejOutside) stop()          {}
func (r *wejOutside) canStop() bool  { return false }
func (r *wejOutside) forget()        { r.runs.Forgot(r.first.Claim) }
func (r *wejOutside) launch() uint64 { return r.latest().Launch }
func (r *wejOutside) starts() int {
	return len(r.rig.rt.CallsOf("Spawn")) + len(r.rig.rt.CallsOf("Resume"))
}
func (r *wejOutside) confirms() int     { return r.board.confirmed }
func (r *wejOutside) refuse(n int)      { r.board.refuses = n }
func (r *wejOutside) refusesLeft() int  { return r.board.refuses }
func (r *wejOutside) reveal()           { r.board.hidden = false }
func (r *wejOutside) clock() *time.Time { return &r.now }
func (r *wejOutside) session() string   { return wejOutsideSession }
func (r *wejOutside) wakeAt() time.Time {
	if r.board.source.People == nil {
		return time.Time{}
	}
	return r.board.source.People.Waits[0].TaskWait.WakeAt
}
func (r *wejOutside) ends() []report.WaitEndReason {
	return slices.Clone(r.board.ended)
}
func (r *wejOutside) sent() []notify.Message { return slices.Clone(r.messages) }

// wejTurn is a turn of the agent as the launcher ends it.
type wejTurn struct {
	id         string
	number     uint64
	compaction bool
	saved      []string
}

// wejOrder is one random order and its model: what is true, and what the daemon was told.
type wejOrder struct {
	t    *testing.T
	x    wejTarget
	rnd  *rand.Rand
	ops  []string
	wake time.Time

	turns   []wejTurn // started turns, in order
	running bool      // the last started turn runs
	d       int       // the index of the turn that declared the wait
	alive   bool
	visible bool
	ownJob  *bool

	connected bool
	lagging   bool      // the launcher's newest state has not reached the daemon yet, while ends can
	pending   []wejTurn // ended turns whose end the daemon has not saved, in order
	told      *shimwire.LauncherAgent
	delivered map[string]wejTurn

	startLaunch   uint64
	startStarts   int
	startConfirms int
	everRefused   bool
	endedAt       string
	failed        bool
}

func (o *wejOrder) failf(format string, args ...any) {
	o.t.Helper()
	if !o.failed {
		o.t.Errorf("the order so far: %s", strings.Join(o.ops, " "))
	}
	o.failed = true
	o.t.Errorf(format, args...)
}

func (o *wejOrder) ownJobTrue() bool { return o.ownJob != nil && *o.ownJob }

func wejBool(b *bool) string {
	if b == nil {
		return "absent"
	}
	return fmt.Sprint(*b)
}

// knownPassed is the model of what the daemon knows: the end of the declaring turn is saved, and it was told of a later turn
// that is no compaction, as a running turn whose end it has not saved or as a saved end.
func (o *wejOrder) knownPassed() bool {
	if _, ok := o.delivered[o.turns[o.d].id]; !ok {
		return false
	}
	if o.told != nil && o.told.Turn != "" && !o.told.Compacting {
		if _, ended := o.delivered[o.told.Turn]; !ended {
			return true
		}
	}
	for _, e := range o.delivered {
		if e.number > o.turns[o.d].number && !e.compaction {
			return true
		}
	}
	return false
}

// truthPassed says that a turn after the declaring one started, and is no compaction.
func (o *wejOrder) truthPassed() bool {
	for _, turn := range o.turns[o.d+1:] {
		if !turn.compaction {
			return true
		}
	}
	return false
}

func (o *wejOrder) state() shimwire.LauncherAgent {
	if !o.running {
		return shimwire.LauncherAgent{}
	}
	last := o.turns[len(o.turns)-1]
	return shimwire.LauncherAgent{Turn: last.id, Compacting: last.compaction}
}

func (o *wejOrder) tell() {
	if !o.connected {
		return
	}
	o.lagging = false
	agent := o.state()
	o.x.told(agent)
	o.told = &agent
}

func (o *wejOrder) startTurn(compaction bool, saved []string) {
	n := len(o.turns) + 1
	o.turns = append(o.turns, wejTurn{id: fmt.Sprintf("turn-%d", n), number: uint64(n), compaction: compaction, saved: saved})
	o.running = true
	o.tellOrLag()
}

func (o *wejOrder) endTurn() {
	o.running = false
	o.pending = append(o.pending, o.turns[len(o.turns)-1])
	o.tellOrLag()
}

// tellOrLag tells the new state, or lets it come later than the ends of turns, as a line from another goroutine can.
func (o *wejOrder) tellOrLag() {
	if o.rnd.IntN(3) == 0 {
		o.lagging = true
		return
	}
	o.tell()
}

func (o *wejOrder) deliver(turn wejTurn) {
	o.t.Helper()
	if err := o.x.ended(shimwire.LauncherTurnEnd{Turn: turn.id, Number: turn.number, Saved: turn.saved, Compaction: turn.compaction}); err != nil {
		o.failf("save the end of %s: %v", turn.id, err)
	}
	o.delivered[turn.id] = turn
}

func (o *wejOrder) deliverPending() {
	for len(o.pending) > 0 {
		o.deliver(o.pending[0])
		o.pending = o.pending[1:]
	}
}

// look lets the daemon read the issue and run its outbox once, and checks the result against the model.
func (o *wejOrder) look(stage string) {
	o.t.Helper()
	x := o.x
	now := *x.clock()
	due := !now.Before(o.wake)
	known := o.knownPassed()
	gone := !o.alive
	refusing := x.refusesLeft() > 0
	endsBefore, sentBefore := x.ends(), len(x.sent())
	wasCurrent := o.visible && len(endsBefore) == 0
	o.ops = append(o.ops, fmt.Sprintf("look(due=%t,known=%t,gone=%t,refusing=%t)", due, known, gone, refusing))
	lookErr := x.look()
	if lookErr != nil && !strings.Contains(lookErr.Error(), "503") {
		o.failf("%s: the look gives %v", stage, lookErr)
	}
	ends, sent := x.ends(), x.sent()
	if len(ends) > 1 {
		o.failf("%s: the wait has the ends %q, want at most one", stage, ends)
	}
	for _, reason := range ends[len(endsBefore):] {
		o.endedAt = fmt.Sprintf("%s:%s", stage, reason)
		switch {
		case !wasCurrent:
			o.failf("%s: the wait ended with %s though Dispatch did not hold it as current", stage, reason)
		case reason == report.WaitEndInterrupted && (!known || due):
			o.failf("%s: the wait ended as interrupted, and the daemon knew of no later turn (known %t, due %t)", stage, known, due)
		case reason == report.WaitEndAgentEnded && (!gone || !o.ownJobTrue() || due || known):
			o.failf("%s: the wait ended as agent_ended with gone %t, own_job %s, due %t, known %t", stage, gone, wejBool(o.ownJob), due, known)
		case reason == report.WaitEndDeadline && !due:
			o.failf("%s: the wait ended by its deadline before its time", stage)
		case reason != report.WaitEndInterrupted && reason != report.WaitEndAgentEnded && reason != report.WaitEndDeadline:
			o.failf("%s: the wait ended with the reason %q", stage, reason)
		}
	}
	for _, m := range sent[sentBefore:] {
		if !due || known || gone || !wasCurrent {
			o.failf("%s: a message went out with due %t, known %t, gone %t, current %t: %q", stage, due, known, gone, wasCurrent, m.Text)
		}
		if m.IdempotencyKey != "legion-task-wait/"+deadWaitID || m.Target != x.session() {
			o.failf("%s: a message goes to %s with the key %q, want %s and the wait's own key", stage, m.Target, m.IdempotencyKey, x.session())
		}
	}
	current := o.visible && len(ends) == 0
	if current || !gone {
		if x.launch() != o.startLaunch || x.starts() != o.startStarts || x.confirms() != o.startConfirms {
			o.failf("%s: with the wait current %t and the agent gone %t the task is at launch %d after %d starts and %d confirmations, want none",
				stage, current, gone, x.launch(), x.starts()-o.startStarts, x.confirms()-o.startConfirms)
		}
	} else if x.launch() > o.startLaunch+1 || x.starts() > o.startStarts+1 {
		o.failf("%s: the task is at launch %d after %d starts, want at most one next launch", stage, x.launch(), x.starts()-o.startStarts)
	}
	if !wasCurrent {
		return
	}
	var want report.WaitEndReason
	message := false
	switch {
	case due && (known || gone):
		want = report.WaitEndDeadline
	case due && !o.everRefused:
		want, message = report.WaitEndDeadline, true
	case !due && known:
		want = report.WaitEndInterrupted
	case !due && gone && o.ownJobTrue():
		want = report.WaitEndAgentEnded
	}
	if refusing {
		// The look's own end was refused: the look must fail, so that the queue reads the issue again.
		if want != "" && !message && len(ends) == len(endsBefore) && lookErr == nil {
			o.failf("%s: Dispatch refused the end of the wait, and the look gives no error, so nothing repeats it", stage)
		}
		return
	}
	if want != "" && (len(ends) != 1 || ends[0] != want) {
		o.failf("%s: after the look the wait has the ends %q, want %s", stage, ends, want)
	}
	if message && len(sent) == sentBefore {
		o.failf("%s: the time came for an agent that runs, and no message went out", stage)
	}
}

// wejRun plays one random order on x, then lets it settle, then lets the time of the wait come.
func wejRun(t *testing.T, seed int, makeTarget func(ownJob *bool, hidden bool) wejTarget, tally func(string)) {
	t.Helper()
	rnd := rand.New(rand.NewPCG(uint64(seed), 0x3e2d))
	var ownJob *bool
	switch rnd.IntN(3) {
	case 1:
		ownJob = new(false)
	case 2:
		ownJob = new(true)
	}
	hidden := rnd.IntN(4) == 0
	x := makeTarget(ownJob, hidden)
	o := &wejOrder{t: t, x: x, rnd: rnd, alive: true, visible: !hidden, ownJob: ownJob, connected: true,
		delivered: map[string]wejTurn{}, wake: x.wakeAt()}
	o.startLaunch, o.startStarts, o.startConfirms = x.launch(), x.starts(), x.confirms()
	o.ops = append(o.ops, fmt.Sprintf("seed=%d own_job=%s hidden=%t", seed, wejBool(ownJob), hidden))
	// Turns before the declaring one, with their ends saved up to a random point.
	o.d = rnd.IntN(3)
	cut := rnd.IntN(o.d + 1)
	for i := range o.d {
		o.startTurn(rnd.IntN(3) == 0, nil)
		o.endTurn()
		if i < cut {
			o.deliverPending()
		}
	}
	o.startTurn(false, []string{deadWaitID})
	o.ops = append(o.ops, fmt.Sprintf("declared-in-%s", o.turns[o.d].id))
	for range 30 {
		switch op := rnd.IntN(20); {
		case op < 5:
			if o.alive {
				if o.running {
					o.endTurn()
					o.ops = append(o.ops, "end-turn")
				} else {
					o.startTurn(rnd.IntN(3) == 0, nil)
					o.ops = append(o.ops, fmt.Sprintf("start-%s(compaction=%t)", o.turns[len(o.turns)-1].id, o.turns[len(o.turns)-1].compaction))
				}
			}
		case op < 8:
			if o.connected && len(o.pending) > 0 {
				o.ops = append(o.ops, "save-end-"+o.pending[0].id)
				o.deliver(o.pending[0])
				o.pending = o.pending[1:]
			}
		case op == 8:
			if o.connected && len(o.delivered) > 0 {
				ids := make([]string, 0, len(o.delivered))
				for id := range o.delivered {
					ids = append(ids, id)
				}
				slices.Sort(ids)
				id := ids[rnd.IntN(len(ids))]
				o.ops = append(o.ops, "save-again-"+id)
				o.deliver(o.delivered[id])
			}
		case op == 9:
			if o.lagging && o.connected && rnd.IntN(2) == 0 {
				o.tell()
				o.ops = append(o.ops, "state-arrives")
			} else {
				o.connected = false
				o.ops = append(o.ops, "line-down")
			}
		case op == 10:
			if o.alive && !o.connected {
				o.connected = true
				o.tell()
				o.ops = append(o.ops, "line-up")
			}
		case op == 11:
			x.restart()
			o.told, o.connected = nil, false
			o.ops = append(o.ops, "daemon-restart")
		case op < 16:
			o.look("order")
		case op == 16:
			step := time.Duration(1+rnd.IntN(25)) * time.Minute
			*x.clock() = x.clock().Add(step)
			o.ops = append(o.ops, fmt.Sprintf("time+%s", step))
		case op == 17:
			n := 1 + rnd.IntN(3)
			x.refuse(n)
			o.everRefused = true
			o.ops = append(o.ops, fmt.Sprintf("dispatch-refuses-%d", n))
		case op == 18:
			if !o.visible {
				x.reveal()
				o.visible = true
				o.ops = append(o.ops, "wait-reaches-dispatch")
			}
		default:
			if o.alive && o.visible {
				o.alive, o.connected, o.pending, o.told = false, false, nil, nil
				if x.canStop() && rnd.IntN(2) == 0 {
					x.stop()
					o.ops = append(o.ops, "agent-stopped")
				} else {
					x.kill()
					o.ops = append(o.ops, "agent-died")
				}
				x.forget()
			}
		}
	}
	// Settle: the line is up, every end is saved, Dispatch holds the wait and takes ends.
	if !o.visible {
		x.reveal()
		o.visible = true
	}
	if o.alive {
		o.connected = true
		o.tell()
		o.deliverPending()
	}
	x.refuse(0)
	o.ops = append(o.ops, "settle")
	for range 3 {
		o.look("settle")
	}
	due := !x.clock().Before(o.wake)
	known := o.knownPassed()
	ended := len(x.ends()) > 0
	if o.alive && known != o.truthPassed() {
		o.failf("the model: after the settle the daemon knows passed=%t, and the truth is %t", known, o.truthPassed())
	}
	if !due && !ended && (known || !o.alive && o.ownJobTrue()) {
		o.failf("after the settle the wait still stands, with known %t, alive %t, own_job %s", known, o.alive, wejBool(o.ownJob))
	}
	if !due && ended && o.alive && !o.truthPassed() {
		o.failf("after the settle the wait has the ends %q, and no later turn started", x.ends())
	}
	currentAtTime := !ended
	knownAtTime := known
	if x.clock().Before(o.wake) {
		*x.clock() = o.wake
	}
	*x.clock() = x.clock().Add(time.Minute)
	o.ops = append(o.ops, "the-time-came")
	for range 8 {
		o.look("late")
		*x.clock() = x.clock().Add(5 * time.Minute)
	}
	if len(x.ends()) != 1 {
		o.failf("after the time of the wait it has the ends %q, want one", x.ends())
	}
	if o.alive && (x.launch() != o.startLaunch || x.starts() != o.startStarts) {
		o.failf("the agent runs, and the task is at launch %d after %d starts, want none", x.launch(), x.starts()-o.startStarts)
	}
	if !o.alive && (x.launch() != o.startLaunch+1 || x.starts() != o.startStarts+1) {
		o.failf("the agent is gone, and the task is at launch %d after %d starts, want one next launch", x.launch(), x.starts()-o.startStarts)
	}
	if o.alive && currentAtTime && !knownAtTime && len(x.sent()) == 0 {
		o.failf("the time of the wait came for an agent that runs, and it got no message")
	}
	tally(fmt.Sprintf("%s alive=%t msgs=%d", o.endedAt, o.alive, len(x.sent())))
	if testing.Verbose() {
		t.Logf("WEJORDER %s -> %s msgs=%d", strings.Join(o.ops, " "), o.endedAt, len(x.sent()))
	}
}

type wejTally struct {
	mu    sync.Mutex
	count map[string]int
}

func newWejTally(t *testing.T, name string) func(string) {
	tally := &wejTally{count: map[string]int{}}
	t.Cleanup(func() {
		tally.mu.Lock()
		defer tally.mu.Unlock()
		keys := make([]string, 0, len(tally.count))
		for k := range tally.count {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			t.Logf("WEJTALLY %s %s: %d", name, k, tally.count[k])
		}
	})
	return func(k string) {
		tally.mu.Lock()
		defer tally.mu.Unlock()
		tally.count[k]++
	}
}

func TestWaitEndsJudgeOrders(t *testing.T) {
	t.Parallel()
	tally := newWejTally(t, "own")
	for seed := range wejSeeds {
		t.Run(fmt.Sprintf("seed-%03d", seed), func(t *testing.T) {
			t.Parallel()
			wejRun(t, seed, func(ownJob *bool, hidden bool) wejTarget { return newWejOwn(t, ownJob, hidden) }, tally)
		})
	}
}

func TestWaitEndsJudgeOutsideOrders(t *testing.T) {
	t.Parallel()
	for _, task := range []string{"default/build", "@plan"} {
		name := strings.TrimPrefix(strings.ReplaceAll(task, "default/", ""), "@")
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			tally := newWejTally(t, "outside-"+name)
			for seed := range wejOutsideSeeds {
				t.Run(fmt.Sprintf("seed-%03d", seed), func(t *testing.T) {
					t.Parallel()
					wejRun(t, seed, func(ownJob *bool, hidden bool) wejTarget { return newWejOutside(t, task, ownJob, hidden) }, tally)
				})
			}
		})
	}
}

// TestWaitEndsJudgeOwnJobDeathThenRestart: the agent dies with a wait for its own job, and the daemon starts again before it
// looked at the issue. The wait ends as agent_ended, and the next launch starts once.
func TestWaitEndsJudgeOwnJobDeathThenRestart(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name   string
		target func(t *testing.T) wejTarget
	}{
		{"own issue, died", func(t *testing.T) wejTarget { return newWejOwn(t, new(true), false) }},
		{"own issue, stopped", nil},
		{"outside build", func(t *testing.T) wejTarget { return newWejOutside(t, "default/build", new(true), false) }},
		{"outside plan", func(t *testing.T) wejTarget { return newWejOutside(t, "@plan", new(true), false) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			var x wejTarget
			if c.target == nil {
				x = newWejOwn(t, new(true), false)
			} else {
				x = c.target(t)
			}
			launch, starts := x.launch(), x.starts()
			x.told(shimwire.LauncherAgent{Turn: "turn-1"})
			if err := x.look(); err != nil {
				t.Fatalf("a look while the agent runs: %v", err)
			}
			if c.target == nil {
				x.stop()
			} else {
				x.kill()
			}
			x.forget()
			x.restart()
			for range 3 {
				if err := x.look(); err != nil {
					t.Fatalf("a look after the restart: %v", err)
				}
				*x.clock() = x.clock().Add(time.Minute)
			}
			if got := x.ends(); !slices.Equal(got, []report.WaitEndReason{report.WaitEndAgentEnded}) {
				t.Errorf("after the restart the wait has the ends %q, want agent_ended", got)
			}
			if x.launch() != launch+1 || x.starts() != starts+1 || len(x.sent()) != 0 {
				t.Errorf("after the restart the task is at launch %d after %d starts and %d messages, want launch %d after one start, no message",
					x.launch(), x.starts()-starts, len(x.sent()), launch+1)
			}
		})
	}
}

// wejLockedBoard lets goroutines share the Dispatch of the live rig. A second end of an ended wait is answered as Dispatch
// would answer a repeat, and counted.
type wejLockedBoard struct {
	*deadWaitDispatch
	mu      sync.Mutex
	doubles int
	ends    []report.WaitEndReason
}

func newWejLockedBoard(r *liveWaitRig) *wejLockedBoard {
	b := &wejLockedBoard{deadWaitDispatch: r.board}
	r.w.dispatch, r.runner.dispatch = b, b
	return b
}

func (b *wejLockedBoard) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deadWaitDispatch.WorkflowSnapshot(ctx, issue)
}

func (b *wejLockedBoard) TaskLaunchEligible(ctx context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.deadWaitDispatch.TaskLaunchEligible(ctx, launch, session, proof)
}

func (b *wejLockedBoard) EndTaskWait(ctx context.Context, issue, id string, end report.TaskWaitEnd) (report.TaskWait, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if held := b.f.snapshot.People.Waits[0].TaskWait; !held.Current {
		b.doubles++
		return *held, nil
	}
	ended, err := b.deadWaitDispatch.EndTaskWait(ctx, issue, id, end)
	if err == nil {
		b.ends = append(b.ends, end.EndReason)
	}
	return ended, err
}

func (b *wejLockedBoard) TaskLaunchText(context.Context, claim.TaskLaunch, string, claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	return dispatch.TaskLaunchWord{}, nil
}

func (b *wejLockedBoard) endsSoFar() []report.WaitEndReason {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.ends)
}

func (b *wejLockedBoard) snapshot() dispatch.WorkflowSnapshot {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.f.snapshot
}

// TestWaitEndsJudgeTwoAtOnce runs the look at the issue, the row of the wait's time and the launcher's lines in goroutines.
func TestWaitEndsJudgeTwoAtOnce(t *testing.T) {
	t.Parallel()
	for i := range wejTwoRounds {
		kind := []string{"the time came", "a turn starts", "the end of the declaring turn comes late"}[i%3]
		t.Run(fmt.Sprintf("%s-%02d", kind, i), func(t *testing.T) {
			t.Parallel()
			r := newLiveWaitRig(t)
			board := newWejLockedBoard(r)
			if i%3 == 2 {
				r.runsTurn("turn-1")
			} else {
				r.declared()
			}
			if err := r.w.applyTaskSnapshot(r.ctx, board.snapshot(), nil, nil); err != nil {
				t.Fatalf("the first look: %v", err)
			}
			if i%3 == 0 {
				r.now = r.now.Add(2 * time.Hour)
			}
			snapshot := board.snapshot()
			var wg sync.WaitGroup
			errs := make(chan error, 4)
			wg.Go(func() { errs <- r.w.applyTaskSnapshot(r.ctx, snapshot, nil, nil) })
			wg.Go(func() { errs <- r.runner.RunOnce(r.ctx) })
			wg.Go(func() {
				switch i % 3 {
				case 0, 1:
					r.runsTurn("turn-2")
				case 2:
					r.runsTurn("turn-2")
					errs <- r.runs.TurnEnded(r.ctx, r.second.Claim, "pod-1", shimwire.LauncherTurnEnded{ID: "turn-1",
						Generation: r.second.ProcessGeneration, Session: r.board.proof.Session,
						End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, At: r.now, Saved: []string{deadWaitID}}})
				}
			})
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Errorf("a goroutine gives %v", err)
				}
			}
			for range 3 {
				if err := r.w.applyTaskSnapshot(r.ctx, board.snapshot(), nil, nil); err != nil {
					t.Fatalf("a look after: %v", err)
				}
				if err := r.runner.RunOnce(r.ctx); err != nil {
					t.Fatalf("the outbox after: %v", err)
				}
			}
			want := report.WaitEndInterrupted
			if i%3 == 0 {
				want = report.WaitEndDeadline
			}
			if got := board.endsSoFar(); !slices.Equal(got, []report.WaitEndReason{want}) {
				t.Errorf("the wait has the ends %q, want %s once", got, want)
			}
			if len(r.sent) > 1 || i%3 != 0 && len(r.sent) != 0 {
				t.Errorf("%d messages went out", len(r.sent))
			}
			for _, m := range r.sent {
				if m.IdempotencyKey != "legion-task-wait/"+deadWaitID {
					t.Errorf("a message has the key %q", m.IdempotencyKey)
				}
			}
			if r.latest().Launch != 2 {
				t.Errorf("the task is at launch %d, want launch 2", r.latest().Launch)
			}
			t.Logf("WEJTWO %s: ends %q, repeated ends %d, messages %d", kind, board.endsSoFar(), board.doubles, len(r.sent))
		})
	}
}

// wejQueueClient gives the issue queue the snapshots of the rig's Dispatch.
type wejQueueClient struct {
	dispatch.TaskIssueClient
	board *wejLockedBoard
}

func (c wejQueueClient) WorkflowSnapshot(ctx context.Context, issue string) (dispatch.WorkflowSnapshot, error) {
	return c.board.WorkflowSnapshot(ctx, issue)
}

// TestWaitEndsJudgeWiring: with decideAgentRuns and a real issue queue, a turn's start or a newly saved end of a turn reads the
// issue, and that read ends the wait in Dispatch, without any other look.
func TestWaitEndsJudgeWiring(t *testing.T) {
	t.Parallel()
	for _, endFirst := range []bool{true, false} {
		t.Run(fmt.Sprintf("the end of the declaring turn comes first %t", endFirst), func(t *testing.T) {
			t.Parallel()
			r := newLiveWaitRig(t)
			board := newWejLockedBoard(r)
			applied := make(chan error, 64)
			r.w.life = r.ctx
			r.w.outbox = &outbox{supervisor: r.rig.sup, reportSender: func(context.Context, notify.Message) error { return nil }}
			queue, err := newTaskIssueQueue(r.w, wejQueueClient{board: board}, func(ctx context.Context, snapshot dispatch.WorkflowSnapshot) error {
				err := r.w.applyTaskSnapshot(ctx, snapshot, nil, nil)
				select {
				case applied <- err:
				default:
				}
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
			r.w.taskIssues = queue
			if err := decideAgentRuns(r.ctx, plan{agentRuns: r.runs}, r.rig.sup, r.w, r.st); err != nil {
				t.Fatalf("wire the agent runs: %v", err)
			}
			settled := func(what string) {
				t.Helper()
				select {
				case err := <-applied:
					if err != nil {
						t.Errorf("%s: the read gives %v", what, err)
					}
				case <-time.After(30 * time.Second):
					t.Fatalf("%s: no read of the issue in 30 seconds", what)
				}
				quiet := time.After(2 * time.Second)
				for {
					select {
					case <-applied:
						continue
					case <-quiet:
						return
					}
				}
			}
			end1 := func() {
				if err := r.runs.TurnEnded(r.ctx, r.second.Claim, "pod-1", shimwire.LauncherTurnEnded{ID: "turn-1",
					Generation: r.second.ProcessGeneration, Session: r.board.proof.Session,
					End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, At: r.now, Saved: []string{deadWaitID}}}); err != nil {
					t.Fatalf("save the end of turn-1: %v", err)
				}
			}
			r.rests()
			if endFirst {
				end1()
				settled("after the end of the declaring turn")
				if got := board.endsSoFar(); len(got) != 0 {
					t.Fatalf("the wait has the ends %q before a later turn, want none", got)
				}
				r.runsTurn("turn-2")
			} else {
				r.runsTurn("turn-2")
				settled("after the start of turn-2, before the end of turn-1 is saved")
				if got := board.endsSoFar(); len(got) != 0 {
					t.Fatalf("the wait has the ends %q before the end of its turn is saved, want none", got)
				}
				end1()
			}
			deadline := time.Now().Add(30 * time.Second)
			for time.Now().Before(deadline) && len(board.endsSoFar()) == 0 {
				time.Sleep(50 * time.Millisecond)
			}
			if got := board.endsSoFar(); !slices.Equal(got, []report.WaitEndReason{report.WaitEndInterrupted}) {
				t.Errorf("30 seconds after the last line of the launcher the wait has the ends %q, want interrupted, with no look but the wiring's", got)
			}
		})
	}
}
