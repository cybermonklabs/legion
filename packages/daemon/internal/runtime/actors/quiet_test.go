package actors

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/launcherconn"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
)

// sleepOwners puts hooks on the writes of a quiet suspend's record in the rig's owner store, which checks the
// revision of each write as the daemon's store does (fakeOwners.RecordSleep).
type sleepOwners struct {
	*fakeOwners
	hooks sync.Mutex
	// failSuspended fails that many writes of an actor suspended with no transition.
	failSuspended int
	// onWrite runs before each write.
	onWrite func(Sleep)
}

func (s *sleepOwners) RecordSleep(ctx context.Context, uid string, revision int64, sleep Sleep) (Owner, error) {
	s.hooks.Lock()
	on := s.onWrite
	fail := sleep.Suspended && sleep.Transition == "" && s.failSuspended > 0
	if fail {
		s.failSuspended--
	}
	s.hooks.Unlock()
	if on != nil {
		on(sleep)
	}
	if fail {
		return Owner{}, errors.New("the owner store did not take the write")
	}
	return s.fakeOwners.RecordSleep(ctx, uid, revision, sleep)
}

func (s *sleepOwners) set(change func(*sleepOwners)) {
	s.hooks.Lock()
	defer s.hooks.Unlock()
	change(s)
}

// forgetWrites drops the writes made so far, such as the records of the resume that the rig's own launch of the actor
// makes, so that written holds only what a test does after it.
func (s *sleepOwners) forgetWrites() {
	s.fakeOwners.mu.Lock()
	defer s.fakeOwners.mu.Unlock()
	s.fakeOwners.writes = nil
}

// runsFree says that the record holds the actor running, with no transition, no open owed and no resume owed.
func runsFree(sleep Sleep) bool {
	return !sleep.Suspended && sleep.Transition == "" && sleep.Phase == "" && len(sleep.Opens) == 0 && !sleep.ResumeOwed
}

// quietRig is a rig with a running actor of LEGION-208 whose tester runs, and a quiet decision over the actor
// runtime. Each role launcher takes the admission orders and answers them from launchers, and connects again with
// the agent it runs when its actor resumes.
type quietRig struct {
	*rig
	sleeps    *sleepOwners
	ownJob    atomic.Bool
	actor     Owner
	loc       runtime.Locator
	tester    quiet.Agent
	launchers *quiettest.Launchers
	timers    *quiettest.ManualTimers
	d         *quiet.Decider
}

func newQuietRig(t *testing.T, opts ...func(*Options)) *quietRig {
	t.Helper()
	q := &quietRig{launchers: &quiettest.Launchers{}, timers: &quiettest.ManualTimers{}}
	q.rig = newRig(t, append([]func(*Options){func(o *Options) {
		q.sleeps = &sleepOwners{fakeOwners: o.Owners.(*fakeOwners)}
		o.Owners = q.sleeps
		o.OwnJobWaits = func(string) bool { return q.ownJob.Load() }
	}}, opts...)...)
	q.mu.Lock()
	q.admit = q.launchers
	q.mu.Unlock()
	spec := q.spec(testIssue, claim.RoleTester, 1)
	loc, err := q.r.Spawn(q.ctx, spec)
	if err != nil {
		t.Fatal(err)
	}
	q.loc = loc
	q.actor = q.owner(testIssue)
	q.tester = q.agentOf(spec.Claim, q.actor)
	q.sleeps.forgetWrites()
	q.d = q.decider()
	return q
}

// decider starts a quiet decision over the actor runtime, as the daemon configures it, and boots it.
func (q *quietRig) decider() *quiet.Decider {
	q.t.Helper()
	d := quiet.New(quiet.Config{Sleeper: q.r, Release: q.r.Launchers().Agents(), Hold: q.r.SuspendHold, Timers: q.timers})
	q.t.Cleanup(d.Close)
	if err := d.Boot(q.ctx); err != nil {
		q.t.Fatal(err)
	}
	return d
}

// agentOf waits until every slot of the owner's actor is connected and the launcher of token runs an agent whose
// session it has reported, and returns that agent as the launcher's connection shows it. A launcher's confirmed start
// gives the generation before the state that reports the agent's session, and an admission order needs that session.
func (q *quietRig) agentOf(token claim.Token, owner Owner) quiet.Agent {
	q.t.Helper()
	run := testwait.Until(q.t, "each slot of "+owner.Name+" connected, with the agent of "+string(token)+" running in its session", func() (launcherconn.PodRun, bool) {
		for _, slot := range q.r.slots(owner.Kind) {
			claimed, _, err := q.r.roleClaim(owner, slot, nil)
			if err != nil {
				return launcherconn.PodRun{}, false
			}
			if _, connected := q.r.Launchers().State(claimed, owner.UID); !connected {
				return launcherconn.PodRun{}, false
			}
		}
		run, ok := q.r.Launchers().PodRuns(owner.UID)[token]
		state, _ := q.r.Launchers().State(token, owner.UID)
		return run, ok && run.Generation != 0 && state.Child != nil && state.Child.Generation == run.Generation &&
			state.Child.Agent != nil && state.Child.Agent.Session != ""
	})
	return quiet.Agent{Token: token, PodUID: owner.UID, Generation: run.Generation, Connection: run.Connection}
}

// wake plays a wake of the issue as the daemon applies it: the wake's transaction writes it into the owner record,
// and the decision takes it once the transaction commits. It does not wait for what the decision starts.
func (q *quietRig) wake() {
	q.d.Wake(testIssue, q.sleeps.oweResume(q.actor.UID))
}

func (q *quietRig) quietPeriod() {
	q.d.Told(quiet.Report{Agent: q.tester, Admits: true})
	q.timers.Advance(quiet.Period)
	q.d.Wait()
}

// order is a suspend order of the tester alone, with no check of its own.
func (q *quietRig) order(transition string) runtime.SleepOrder {
	return runtime.SleepOrder{Transition: transition,
		Agents: []runtime.SuspendAgent{{Token: q.tester.Token, Generation: q.tester.Generation, Connection: q.tester.Connection}},
		Final:  func(string, []runtime.SlotAnswer) (time.Time, error) { return time.Time{}, nil }}
}

func (q *quietRig) state() substrate.Actor {
	q.t.Helper()
	actor, ok := q.actorState(q.actor)
	if !ok {
		q.t.Fatalf("Agent Substrate holds no actor %s of uid %s", q.actor.Name, q.actor.UID)
	}
	return actor
}

// gateOpen says whether the tester's launcher holds its turn admission open, with its roles and registration.
func (q *quietRig) gateOpen() bool {
	status := q.launchers.Status(q.tester.Token)
	return !status.Closed && !status.Released
}

// suspendSent says whether a record of the actor suspended with no transition was written, which only the answer
// of SuspendActor writes.
func (q *quietRig) suspendSent() bool {
	return slices.ContainsFunc(q.sleeps.written(), func(sleep Sleep) bool { return sleep.Suspended && sleep.Transition == "" })
}

// sleepsAre checks what IssueSleeps reads, with each deadline compared as an instant.
func (q *quietRig) sleepsAre(want ...runtime.IssueSleep) {
	q.t.Helper()
	got, err := q.r.IssueSleeps(q.ctx)
	if err != nil {
		q.t.Fatal(err)
	}
	same := len(got) == len(want)
	for i := 0; same && i < len(got); i++ {
		a, b := got[i], want[i]
		same = a.Deadline.Equal(b.Deadline)
		a.Deadline, b.Deadline = time.Time{}, time.Time{}
		same = same && a == b
	}
	if !same {
		q.t.Fatalf("IssueSleeps = %+v, want %+v", got, want)
	}
}

func (q *quietRig) starts() int {
	q.mu.Lock()
	defer q.mu.Unlock()
	starts := 0
	for _, frame := range q.commands[q.tester.Token] {
		if _, ok := frame.(shimwire.LauncherStart); ok {
			starts++
		}
	}
	return starts
}

// pids are the processes that run the actor's PID 1 in atefake, each found by the share that it was given.
func (q *quietRig) pids() []int {
	q.t.Helper()
	paths, err := q.ate.Paths(&ateapi.ObjectRef{Atespace: q.actor.Atespace, Name: q.actor.Name})
	if err != nil {
		q.t.Fatal(err)
	}
	mark := []byte("ATEFAKE_SHARE=" + paths.Share + "\x00")
	entries, err := os.ReadDir("/proc")
	if err != nil {
		q.t.Fatal(err)
	}
	var pids []int
	for _, entry := range entries {
		pid, err := strconv.Atoi(entry.Name())
		if err != nil {
			continue
		}
		environ, err := os.ReadFile(filepath.Join("/proc", entry.Name(), "environ"))
		if err == nil && bytes.Contains(environ, mark) {
			pids = append(pids, pid)
		}
	}
	slices.Sort(pids)
	return pids
}

func orderNames(orders []quiettest.Order) []string {
	out := make([]string, len(orders))
	for i, order := range orders {
		out[i] = order.String()
	}
	return out
}

// v-no-restart-release, run 1, on the actor runtime: a quiet issue's agents release their roles and
// registration with no process stopped, admission closes, and the actor is suspended, never deleted, with no
// relaunch. Its record keeps the open that the tester owes. A wake resumes the same actor with the same processes,
// and the open that the record holds lets the agents register and claim their roles again.
//
// Controls (run first): a build whose quiet pass deletes the actor, as idle release did, leaves no actor to
// resume and fails; a resume that does not send the opens that the record holds leaves the tester's gate closed and
// fails.
func TestAQuietActorSuspendsAndResumesWithTheSameProcesses(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	before := q.pids()
	if len(before) == 0 {
		t.Fatal("the test finds no process of the actor's PID 1, so it cannot tell that the processes stay: UNKNOWN")
	}
	starts := q.starts()
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateSuspended || state.UID != q.actor.UID {
		t.Fatalf("after the quiet period the actor is %s with uid %s, want suspended with uid %s", state.State, state.UID, q.actor.UID)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !sleep.Suspended || sleep.Transition != "" || !slices.Equal(sleep.Opens, []string{string(q.tester.Token)}) {
		t.Errorf("the owner record holds %+v, want the actor suspended with no transition, and the open that %s owes", sleep, q.tester.Token)
	}
	want := []string{string(q.tester.Token) + " close", string(q.tester.Token) + " release", string(q.tester.Token) + " status"}
	if got := orderNames(q.launchers.Orders()); !slices.Equal(got, want) {
		t.Errorf("the tester's launcher got %q, want %q", got, want)
	}
	if during := q.pids(); !slices.Equal(during, before) {
		t.Errorf("the actor's processes are %v while it is suspended, want %v kept", during, before)
	}

	q.wake()
	q.d.Wait()
	if state := q.state(); state.State != substrate.StateRunning || state.UID != q.actor.UID {
		t.Fatalf("after the wake the actor is %s with uid %s, want running with uid %s", state.State, state.UID, q.actor.UID)
	}
	if after := q.pids(); !slices.Equal(after, before) {
		t.Errorf("the actor's processes are %v after the resume, want the same %v", after, before)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !runsFree(sleep) {
		t.Errorf("the owner record holds %+v after the wake, want the actor running with nothing owed", sleep)
	}
	if got := orderNames(q.launchers.Orders()); got[len(got)-1] != string(q.tester.Token)+" open" {
		t.Errorf("the tester's launcher got %q, want an open after the resume, which starts its registration and roles again", got)
	}
	if !q.gateOpen() {
		t.Errorf("the tester's gate is %+v after the resume, want open", q.launchers.Status(q.tester.Token))
	}
	if got := q.d.Phase(testIssue); got != "awake" {
		t.Errorf("the decision holds the issue %s after the resume, want awake", got)
	}
	if q.starts() != starts {
		t.Errorf("the tester's launcher got %d starts, want %d: no relaunch", q.starts(), starts)
	}
	q.mu.Lock()
	deleted := len(q.deleted)
	q.mu.Unlock()
	if deleted != 0 {
		t.Errorf("DeleteActor was called %d times, want never", deleted)
	}
}

// v-no-restart-release, run 2, on the actor runtime: a wake that comes during the release, before SuspendActor,
// calls the suspend off, and the actor keeps running with its gate open again. Each of the two signs of the wake
// calls it off alone: the decision's (it marks the transition), and the record's (the wake's write changes the
// revision that the suspend read at its close). The suspend reads the record again right after the release, so the
// record's sign calls it off before any slot is asked for its status.
//
// Controls (run first): a decision that does not check the mark of a wake suspends the actor in the decision's
// case; a suspend that does not read the record again after the release asks the tester for its status in the
// record's case, and only its write at the old revision calls it off; an abort that sends no open leaves the gate
// closed in both.
func TestAWakeDuringTheReleaseKeepsTheActorRunning(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		wake func(q *quietRig)
		// early says that the suspend is called off right after the release, before it asks for a status.
		early bool
	}{
		{"the decision's wake", func(q *quietRig) { q.d.Wake(testIssue, false) }, false},
		{"the record's wake", func(q *quietRig) { q.sleeps.oweResume(q.actor.UID) }, true},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := newQuietRig(t)
			q.launchers.OnOrder(func(order quiettest.Order) {
				if order.Op == shimwire.AdmissionOpRelease {
					c.wake(q)
				}
			})
			q.quietPeriod()
			if state := q.state(); state.State != substrate.StateRunning {
				t.Fatalf("the actor is %s after a wake during the release, want running", state.State)
			}
			if q.suspendSent() {
				t.Errorf("the owner records were %+v, want no record of the actor suspended: SuspendActor must not be sent", q.sleeps.written())
			}
			if sleep := q.sleeps.sleepOf(q.actor.UID); !runsFree(sleep) {
				t.Errorf("the owner record holds %+v, want the actor running with nothing owed", sleep)
			}
			if !q.gateOpen() {
				t.Errorf("the tester's gate is %+v, want open, so that it takes the message", q.launchers.Status(q.tester.Token))
			}
			if got := q.d.Phase(testIssue); got != "awake" {
				t.Errorf("the decision holds the issue %s, want awake", got)
			}
			status := func(o quiettest.Order) bool { return o.Op == shimwire.AdmissionOpStatus }
			if orders := q.launchers.Orders(); c.early && slices.ContainsFunc(orders, status) {
				t.Errorf("the launchers got %q, want the suspend called off right after the release, before any status", orderNames(orders))
			}
		})
	}
}

// SuspendActor that gets no response goes again until one comes: a reply lost after Agent Substrate suspended
// the actor is not taken for a refusal.
//
// Control (run first): a build that takes a call with no response for a refusal records the actor running while
// Agent Substrate holds it suspended, and the case fails.
func TestASuspendWithNoResponseGoesAgainUntilOneComes(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	q.ate.LoseReplyAfterCommit("SuspendActor")
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s, want suspended", state.State)
	}
	if got := q.d.Phase(testIssue); got != "asleep" {
		t.Errorf("the decision holds the issue %s, want asleep", got)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !sleep.Suspended || sleep.Transition != "" {
		t.Errorf("the owner record holds %+v, want the actor suspended with no transition", sleep)
	}
}

// The actor runtime's own hold, the daemon's read of the agents that wait for their own job, refuses a suspend
// before its record: no actor suspends while an agent in it waits for its own job.
//
// Control (run first): a SleepIssue that does not read the hold suspends the actor, and the case fails.
func TestTheActorRuntimeRefusesToSuspendWhileAnAgentWaitsForItsOwnJob(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	q.ownJob.Store(true)
	if _, err := q.r.SleepIssue(q.ctx, testIssue, q.order("t-1")); !errors.Is(err, runtime.ErrSleepHeld) || !errors.Is(err, runtime.ErrSleepRefused) {
		t.Fatalf("SleepIssue while the agent waits for its own job = %v, want ErrSleepHeld, which says the actor runs", err)
	}
	if written := q.sleeps.written(); len(written) != 0 {
		t.Fatalf("the held suspend wrote %+v, want no record", written)
	}
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateRunning {
		t.Fatalf("the actor is %s while its agent waits for its own job, want running", state.State)
	}
	q.ownJob.Store(false)
	q.d.HoldChanged(testIssue)
	q.timers.Advance(quiet.Period)
	q.d.Wait()
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s a quiet period after the wait ended, want suspended", state.State)
	}
}

// planAgentSlot is the slot of a plan agent that a later adoption adds to the issue actor's live launcher.
const planAgentSlot claim.Agent = "reviewer-2"

// withPlanAgent lets the runtime add the plan agent's slot to an issue actor's live launcher.
func withPlanAgent(o *Options) {
	o.PlanAgents = func(context.Context, string) (map[claim.Agent]claim.Role, error) {
		return map[claim.Agent]claim.Role{planAgentSlot: claim.RoleReviewer}, nil
	}
}

// planAgent starts the plan agent in the actor, whose slot the runtime adds to the actor's launcher, and waits until
// it runs in its session.
func (q *quietRig) planAgent() (runtime.Locator, quiet.Agent) {
	q.t.Helper()
	spec := q.spec(testIssue, claim.RoleReviewer, 1)
	spec.Claim = q.claimOf(testIssue, planAgentSlot)
	loc, err := q.r.Spawn(q.ctx, spec)
	if err != nil {
		q.t.Fatalf("the spawn of the plan agent %s = %v, want its slot added to the live actor", planAgentSlot, err)
	}
	return loc, q.agentOf(spec.Claim, q.actor)
}

// The final check of a quiet suspend asks each slot of the actor, also a slot that a later adoption added to the
// actor's launcher, a plan agent's. A plan agent that runs there and that the decision did not close calls the suspend
// off, and the actor keeps running with the tester's gate open again. Once the plan agent stopped, the actor suspends.
//
// Control (run first): a final check that asks only the slots the daemon adopts into every issue actor suspends the
// actor while the plan agent runs, and the case fails.
func TestAPlanAgentThatRunsInTheActorHoldsItsQuietSuspend(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t, withPlanAgent)
	loc, plan := q.planAgent()
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateRunning {
		t.Fatalf("the actor is %s while the plan agent %s runs and the decision did not close it, want running", state.State, planAgentSlot)
	}
	if !slices.Contains(orderNames(q.launchers.Orders()), string(plan.Token)+" status") {
		t.Errorf("the launchers got %q, want the plan agent %s asked for its status", orderNames(q.launchers.Orders()), plan.Token)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !runsFree(sleep) || !q.gateOpen() {
		t.Errorf("the owner record holds %+v and the tester's gate %+v after the called-off suspend, want the actor running with its gate open",
			sleep, q.launchers.Status(q.tester.Token))
	}
	q.stopRole(loc)
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s a quiet period after the plan agent %s stopped, want suspended", state.State, planAgentSlot)
	}
}

// A delete that resumes an actor for its checks waits for the launcher of each slot that the actor's launcher serves,
// as a plan agent's that a later adoption added, as it waits for each slot that the daemon adopts into every issue
// actor. The plan agent's launcher tells its first state 300 ms after the actor runs again; the delete then reads it,
// finds no role running, and deletes the actor.
//
// Control (run first): a delete that waits only for the slots the daemon adopts into every issue actor reads the plan
// agent's launcher before it connects again and holds the actor for it, and the case fails.
func TestADeleteWaitsForAPlanAgentsLauncherAfterItsResume(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t, withPlanAgent)
	loc, _ := q.planAgent()
	q.stopRole(loc)
	q.stopRole(q.loc)
	order := runtime.SleepOrder{Transition: "t-1", Final: func(string, []runtime.SlotAnswer) (time.Time, error) { return time.Time{}, nil }}
	if _, err := q.r.SleepIssue(q.ctx, testIssue, order); err != nil {
		t.Fatalf("SleepIssue of the actor in which no role runs = %v, want it suspended", err)
	}
	release := make(chan struct{})
	q.mu.Lock()
	q.late = map[claim.Agent]<-chan struct{}{planAgentSlot: release}
	q.mu.Unlock()
	go func() {
		running := testwait.Holds(30*time.Second, time.Millisecond, func() bool {
			actor, ok := q.actorState(q.actor)
			return q.ctx.Err() != nil || ok && actor.State == substrate.StateRunning
		})
		if running {
			time.AfterFunc(300*time.Millisecond, func() { close(release) })
		}
	}()
	if err := q.r.DeleteRescuedIssueActor(q.ctx, testIssue); err != nil {
		t.Fatalf("the delete of the suspended actor in which no role runs = %v, want the actor resumed, each launcher read once it "+
			"connected again, also the plan agent's, and the actor deleted", err)
	}
	if _, held := q.actorState(q.actor); held {
		t.Error("Agent Substrate still holds the actor after the delete")
	}
}

// IssueSleeps reads what the owner record holds of a suspend: the actor asleep with its deadline, a resume that a
// wake owes, and a transition that did not end, which is not asleep.
//
// Controls (run first): a read that counts a transition as asleep, and one that drops the resume owed, each fail.
func TestTheActorRuntimeReadsWhatItRecordedOfASuspend(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	deadline := time.Now().Add(3 * time.Hour).UTC().Truncate(time.Second)
	q.launchers.Set(q.tester.Token, func(s *shimwire.LauncherAdmissionStatus) { s.EarliestDeadline = deadline })
	q.quietPeriod()
	want := runtime.IssueSleep{Key: testIssue, UID: q.actor.UID, Asleep: true, Deadline: deadline}
	q.sleepsAre(want)
	if !q.sleeps.oweResume(q.actor.UID) {
		t.Fatal("the record of the suspended actor owes no resume after a wake")
	}
	want.ResumeOwed = true
	q.sleepsAre(want)
	q.sleeps.setSleep(q.actor.UID, Sleep{Suspended: true, Transition: "t-2", Phase: SleepSuspending, Opens: []string{string(q.tester.Token)}})
	q.sleepsAre(runtime.IssueSleep{Key: testIssue, UID: q.actor.UID, Transition: "t-2", Phase: SleepSuspending})
}

// An actor that Agent Substrate suspended stays recorded suspended when the first record of it fails: the record
// keeps the suspend's transition, the decision settles it, and the settle sends the same suspend again and records
// its answer. The issue ends asleep, not resumed.
//
// Control (run first): a settle that ends a suspend whose answer was not recorded by a resume wakes the actor, and
// the case fails.
func TestARecordThatFailsAfterTheSuspendIsWrittenAgain(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	q.sleeps.set(func(s *sleepOwners) { s.failSuspended = 1 })
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s, want suspended", state.State)
	}
	if got := q.d.Phase(testIssue); got != "asleep" {
		t.Errorf("the decision holds the issue %s, want asleep", got)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !sleep.Suspended || sleep.Transition != "" {
		t.Errorf("the owner record holds %+v, want the actor suspended with no transition", sleep)
	}
}

// A suspend whose outcome was not recorded before the decision ended keeps its transition in the record; the next
// boot settles it by its phase, which sends the same suspend again until Agent Substrate answers, so the issue ends
// asleep. A wake then resumes it.
//
// Control (run first): a boot that resumes an actor whose transition did not end wakes it, and the case fails.
func TestASuspendWhoseRecordDidNotComeIsSettledAsleepByTheBoot(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	closed := make(chan struct{})
	var once sync.Once
	q.sleeps.set(func(s *sleepOwners) {
		s.failSuspended = 1 << 20
		s.onWrite = func(sleep Sleep) {
			if sleep.Suspended && sleep.Transition == "" {
				// The decision ends after the actor was suspended, while the record of it fails.
				once.Do(func() { go func() { q.d.Close(); close(closed) }() })
			}
		}
	})
	q.quietPeriod()
	<-closed
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s after a decision that ended during the record of its suspend, want suspended", state.State)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); sleep.Phase != SleepSuspending {
		t.Fatalf("the owner record holds %+v after a suspend whose record did not come, want its transition kept for the boot", sleep)
	}
	q.sleeps.set(func(s *sleepOwners) { s.onWrite, s.failSuspended = nil, 0 })
	q.d = q.decider()
	q.d.Wait()
	if state := q.state(); state.State != substrate.StateSuspended || state.UID != q.actor.UID {
		t.Fatalf("after the boot the actor is %s with uid %s, want the same actor suspended", state.State, state.UID)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !sleep.Suspended || sleep.Transition != "" {
		t.Errorf("the owner record holds %+v after the boot, want the actor suspended with no transition", sleep)
	}
	if got := q.d.Phase(testIssue); got != "asleep" {
		t.Errorf("the decision holds the issue %s after the boot, want asleep", got)
	}
	q.wake()
	q.d.Wait()
	if state := q.state(); state.State != substrate.StateRunning {
		t.Fatalf("the actor is %s after the wake, want running", state.State)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !runsFree(sleep) || !q.gateOpen() {
		t.Errorf("the owner record holds %+v and the gate %+v after the wake, want the actor running with its gate open", sleep,
			q.launchers.Status(q.tester.Token))
	}
}

// A resume that Agent Substrate refuses leaves the actor recorded suspended, with its opens and the resume that a
// wake owes, so the next settle resumes it.
//
// Controls (run first): a refused resume that records the actor running, and one that drops the resume owed, each
// fail.
func TestAFailedResumeKeepsTheActorRecordedSuspended(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s, want suspended", state.State)
	}
	if !q.sleeps.oweResume(q.actor.UID) {
		t.Fatal("the record of the suspended actor owes no resume after a wake")
	}
	q.ate.FailNext("ResumeActor", codes.FailedPrecondition)
	// A refusal counts once no launcher connects within its bound; this settle's own bound is shorter.
	ctx, cancel := context.WithTimeout(q.ctx, 3*time.Second)
	sleep, err := q.r.SettleIssue(ctx, q.actor.UID, true)
	cancel()
	if err == nil {
		t.Fatal("a settle whose resume was refused answered nil")
	}
	recorded := q.sleeps.sleepOf(q.actor.UID)
	if !recorded.Suspended || recorded.Transition != "" || !recorded.ResumeOwed || !slices.Equal(recorded.Opens, []string{string(q.tester.Token)}) {
		t.Fatalf("the owner record holds %+v after a refused resume, want the actor suspended with its open and the resume owed", recorded)
	}
	if !sleep.Asleep || !sleep.ResumeOwed {
		t.Errorf("the settle answered %+v, want the actor asleep with its resume owed", sleep)
	}
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s after a refused resume, want suspended", state.State)
	}
	if _, err := q.r.SettleIssue(q.ctx, q.actor.UID, false); err != nil {
		t.Fatalf("the next settle, which the resume owed makes a resume: %v", err)
	}
	if state := q.state(); state.State != substrate.StateRunning {
		t.Fatalf("the actor is %s after the next settle, want running", state.State)
	}
	if recorded := q.sleeps.sleepOf(q.actor.UID); !runsFree(recorded) || !q.gateOpen() {
		t.Errorf("the owner record holds %+v and the gate %+v, want the actor running with its gate open", recorded, q.launchers.Status(q.tester.Token))
	}
}

// A wake that the record takes after the decision's last check and before the suspend's record calls the suspend
// off: the record of the suspend is written at the revision that the close read, which the wake changed, so
// SuspendActor is never sent.
//
// Control (run first): a record of the suspend that is written again at the revision read anew, once the store
// answers that the record changed, sends SuspendActor, and the wake is lost.
func TestAWakeRecordedBeforeTheSuspendsRecordCallsItOff(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	var once sync.Once
	q.sleeps.set(func(s *sleepOwners) {
		s.onWrite = func(sleep Sleep) {
			if sleep.Phase == SleepSuspending {
				once.Do(func() { q.sleeps.oweResume(q.actor.UID) })
			}
		}
	})
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateRunning {
		t.Fatalf("the actor is %s, want running", state.State)
	}
	if q.suspendSent() {
		t.Errorf("the owner records were %+v, want no record of the actor suspended: SuspendActor must not be sent", q.sleeps.written())
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); !runsFree(sleep) || !q.gateOpen() {
		t.Errorf("the owner record holds %+v and the gate %+v, want the actor running with its gate open", sleep, q.launchers.Status(q.tester.Token))
	}
}

// A wake that comes while SuspendActor runs resumes the actor right after it. Each of the two signs of the wake does
// it alone: the decision's (it marks the transition), and the record's (the suspend's record keeps the resume that
// the wake owes, written again at the wake's revision).
//
// Controls (run first): a decision that does not resume a marked transition leaves the actor asleep in the
// decision's case; a suspend's record that drops the resume owed leaves it asleep in the record's case.
func TestAWakeDuringTheSuspendResumesTheActorRightAfterIt(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name string
		wake func(q *quietRig)
	}{
		{"the decision's wake", func(q *quietRig) { q.d.Wake(testIssue, false) }},
		{"the record's wake", func(q *quietRig) { q.sleeps.oweResume(q.actor.UID) }},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			q := newQuietRig(t)
			var once sync.Once
			q.sleeps.set(func(s *sleepOwners) {
				s.onWrite = func(sleep Sleep) {
					if sleep.Suspended && sleep.Transition == "" {
						once.Do(func() { c.wake(q) })
					}
				}
			})
			q.quietPeriod()
			if !q.suspendSent() {
				t.Fatalf("the owner records were %+v, want the actor suspended before the resume", q.sleeps.written())
			}
			if state := q.state(); state.State != substrate.StateRunning {
				t.Fatalf("the actor is %s after a wake during its suspend, want running", state.State)
			}
			if sleep := q.sleeps.sleepOf(q.actor.UID); !runsFree(sleep) || !q.gateOpen() {
				t.Errorf("the owner record holds %+v and the gate %+v, want the actor running with its gate open", sleep, q.launchers.Status(q.tester.Token))
			}
			if got := q.d.Phase(testIssue); got != "awake" {
				t.Errorf("the decision holds the issue %s, want awake", got)
			}
		})
	}
}

// A write in a transition whose record a wake changed since it was read is written again at the new revision, with
// the resume that the wake owes: the suspend's record of its answer, and the resume's record of the opens.
//
// Control (run first): a write that is not tried again at the new revision ends the suspend and the resume with an
// error, and the case fails.
func TestAWriteInATransitionThatAWakeChangedIsWrittenAgain(t *testing.T) {
	t.Parallel()
	t.Run("suspend", func(t *testing.T) {
		t.Parallel()
		q := newQuietRig(t)
		var once sync.Once
		q.sleeps.set(func(s *sleepOwners) {
			s.onWrite = func(sleep Sleep) {
				if sleep.Suspended && sleep.Transition == "" {
					once.Do(func() { q.sleeps.oweResume(q.actor.UID) })
				}
			}
		})
		sleep, err := q.r.SleepIssue(q.ctx, testIssue, q.order("t-1"))
		if err != nil || !sleep.Asleep || !sleep.ResumeOwed {
			t.Fatalf("SleepIssue = %+v, %v, want the actor asleep with the resume that the wake owes", sleep, err)
		}
		if recorded := q.sleeps.sleepOf(q.actor.UID); !recorded.Suspended || recorded.Transition != "" || !recorded.ResumeOwed {
			t.Errorf("the owner record holds %+v, want the actor suspended with the resume owed", recorded)
		}
	})
	t.Run("resume", func(t *testing.T) {
		t.Parallel()
		q := newQuietRig(t)
		if _, err := q.r.SleepIssue(q.ctx, testIssue, q.order("t-1")); err != nil {
			t.Fatal(err)
		}
		var once sync.Once
		q.sleeps.set(func(s *sleepOwners) {
			s.onWrite = func(sleep Sleep) {
				if sleep.Phase == SleepOpening {
					once.Do(func() { q.sleeps.oweResume(q.actor.UID) })
				}
			}
		})
		if _, err := q.r.SettleIssue(q.ctx, q.actor.UID, true); err != nil {
			t.Fatalf("the resume whose record a wake changed: %v", err)
		}
		if state := q.state(); state.State != substrate.StateRunning {
			t.Fatalf("the actor is %s, want running", state.State)
		}
		if recorded := q.sleeps.sleepOf(q.actor.UID); !runsFree(recorded) || !q.gateOpen() {
			t.Errorf("the owner record holds %+v and the gate %+v, want the actor running with its gate open", recorded, q.launchers.Status(q.tester.Token))
		}
	})
}

// A suspend holds the actor's lock, which a launch and a delete of the actor take: none of them comes between the
// suspend's record and its call.
//
// Control (run first): a SleepIssue that does not take the lock writes its record while a launch holds it.
func TestASuspendWaitsForTheLockOfItsActor(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	unlock := q.r.lock(testIssue)
	done := make(chan error, 1)
	go func() {
		_, err := q.r.SleepIssue(q.ctx, testIssue, q.order("t-1"))
		done <- err
	}()
	select {
	case err := <-done:
		unlock()
		t.Fatalf("SleepIssue returned %v while a launch held the actor's lock", err)
	case <-time.After(300 * time.Millisecond):
	}
	if written := q.sleeps.written(); len(written) != 0 {
		unlock()
		t.Fatalf("the owner records were %+v while a launch held the actor's lock, want the suspend's records after it", written)
	}
	unlock()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s, want suspended once the lock was free", state.State)
	}
}

// A cleanup and a rescued delete of an actor that a quiet suspend left suspended resume it for their checks: its
// launchers connect again, the open that the record owes goes out, and each launcher is read once it has connected
// again, also a role launcher that connects late. A quiet suspend keeps each agent's process, so the checks find the
// tester's generation running and hold the actor, which now runs; once the tester stops, the delete goes on. The late
// launchers tell their first state 300 ms after the tester's open, which the resume waits for: a delete that reads
// the launchers right after its resume reads them before that.
//
// Controls (run first): a delete that does not resume the actor finds its launcher not connected and holds the actor
// for that, not for the tester's generation; a delete that reads the launchers without waiting for each role's
// launcher to connect again holds it for a late launcher. Each fails the case.
func TestADeleteResumesASuspendedActorForItsChecks(t *testing.T) {
	t.Parallel()
	for _, rescued := range []bool{false, true} {
		t.Run(map[bool]string{false: "cleanup", true: "rescued delete"}[rescued], func(t *testing.T) {
			t.Parallel()
			q := newQuietRig(t)
			q.quietPeriod()
			if state := q.state(); state.State != substrate.StateSuspended {
				t.Fatalf("the actor is %s, want suspended", state.State)
			}
			// Each role launcher but the tester's connects again late, and one of them is read before the tester's.
			slots := q.r.slots(OwnerIssue)
			if len(slots) < 2 || slots[0] == claim.Agent(claim.RoleTester) {
				t.Fatalf("the actor's slots are %v: the test needs a slot read before the tester's, or it cannot see a late launcher: UNKNOWN", slots)
			}
			release := make(chan struct{})
			var opened sync.Once
			q.launchers.OnOrder(func(order quiettest.Order) {
				if order.Token == q.tester.Token && order.Op == shimwire.AdmissionOpOpen {
					opened.Do(func() { time.AfterFunc(300*time.Millisecond, func() { close(release) }) })
				}
			})
			q.mu.Lock()
			q.late = map[claim.Agent]<-chan struct{}{}
			for _, slot := range slots {
				if slot != claim.Agent(claim.RoleTester) {
					q.late[slot] = release
				}
			}
			q.mu.Unlock()
			del := func() error {
				if rescued {
					return q.r.DeleteRescuedIssueActor(q.ctx, testIssue)
				}
				return q.r.CleanupTree(q.ctx, testTree)
			}
			if err := del(); err == nil || !strings.Contains(err.Error(), "its tester runs generation 1") {
				t.Fatalf("the delete of a suspended actor whose tester runs = %v, want the actor resumed and each launcher read, "+
					"which holds it for the tester's generation", err)
			}
			if state := q.state(); state.State != substrate.StateRunning {
				t.Fatalf("the actor is %s after the checks of the delete, want running: resumed for them", state.State)
			}
			if sleep := q.sleeps.sleepOf(q.actor.UID); !runsFree(sleep) || !q.gateOpen() {
				t.Errorf("the owner record holds %+v and the gate %+v after the checks, want the actor running with the open it owed sent",
					sleep, q.launchers.Status(q.tester.Token))
			}
			q.stopRole(q.loc)
			if err := del(); err != nil {
				t.Fatalf("the delete once the tester stopped = %v, want the actor deleted", err)
			}
			if _, held := q.actorState(q.actor); held {
				t.Error("Agent Substrate still holds the actor after the delete")
			}
		})
	}
}

// A03 of the review of #21747, the delete's side (A13): a record in a phase that the delete does not finish, such as
// a phase of a recovery, holds the delete before any resume. The actor stays suspended, and the record keeps the
// recovery's phase for its writer.
//
// Controls (run first): a delete that does not read the phase first ends with another reason; a delete that
// resumes the suspended actor before it reads the phase overwrites the recovery's record and runs the actor.
func TestADeleteHoldsAnActorWhoseRecordIsInARecoveryPhase(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	q.quietPeriod()
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Fatalf("the actor is %s, want suspended", state.State)
	}
	recovery := Sleep{Suspended: true, Transition: "recover-1", Phase: "cold-updating", Opens: []string{string(q.tester.Token)}}
	q.sleeps.setSleep(q.actor.UID, recovery)
	err := q.r.DeleteRescuedIssueActor(q.ctx, testIssue)
	var hold *runtime.ActorHeldError
	if !errors.As(err, &hold) || !strings.Contains(hold.Reason, `in the phase "cold-updating", which the delete does not finish or resume`) {
		t.Fatalf("the delete of an actor in a recovery phase = %v, want it held for that phase", err)
	}
	if state := q.state(); state.State != substrate.StateSuspended {
		t.Errorf("the actor is %s after the held delete, want suspended: no resume", state.State)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); sleep.Transition != recovery.Transition || sleep.Phase != recovery.Phase || !sleep.Suspended {
		t.Errorf("the owner record holds %+v after the held delete, want the recovery's %+v kept", sleep, recovery)
	}
}

// A03 of the review of #21747: a start settles a closing record and a suspending record by their phase, never by a
// revert, of an issue's actor and of the controller's (A14) alike. A closing record ends with the actor running and
// the open of each agent that it closed sent; a suspending record sends the same SuspendActor again, so the actor
// ends asleep, and the decision's boot reads it asleep under its key.
//
// Controls (run first): an end of a closing that sends no open leaves the gate closed; a settle of a suspending
// record that reverts it leaves the actor running; a boot read that leaves out the controller's record holds the
// controller awake. Each fails its case.
func TestAStartSettlesAClosingOrSuspendingRecordByItsPhase(t *testing.T) {
	t.Parallel()
	for _, controller := range []bool{false, true} {
		for _, phase := range []string{SleepClosing, SleepSuspending} {
			t.Run(map[bool]string{false: "issue", true: "controller"}[controller]+"/"+phase, func(t *testing.T) {
				t.Parallel()
				q := newQuietRig(t)
				key, owner, agent := testIssue, q.actor, q.tester
				if controller {
					owner, agent = q.controller()
					key = string(agent.Token)
				}
				q.d.Close()
				state := func() substrate.State {
					t.Helper()
					actor, held := q.actorState(owner)
					if !held {
						t.Fatalf("Agent Substrate holds no actor %s of uid %s", owner.Name, owner.UID)
					}
					return actor.State
				}
				gateOpen := func() bool {
					status := q.launchers.Status(agent.Token)
					return !status.Closed && !status.Released
				}
				admit := q.r.Launchers().Agents()
				for _, op := range []shimwire.AdmissionOp{shimwire.AdmissionOpClose, shimwire.AdmissionOpRelease} {
					if _, err := admit.AgentAdmission(q.ctx, agent.Token, owner.UID, agent.Generation, op); err != nil {
						t.Fatal(err)
					}
				}
				q.sleeps.setSleep(owner.UID, Sleep{Suspended: true, Transition: "t-crash", Phase: phase, Opens: []string{string(agent.Token)}})
				if err := q.r.ReplayTransitions(q.ctx, 20*time.Second); err != nil {
					t.Fatal(err)
				}
				switch phase {
				case SleepClosing:
					if got := state(); got != substrate.StateRunning {
						t.Fatalf("the actor is %s after the start, want running", got)
					}
					if q.suspendSent() {
						t.Errorf("the owner records were %+v, want no record of the actor suspended", q.sleeps.written())
					}
					if sleep := q.sleeps.sleepOf(owner.UID); !runsFree(sleep) || !gateOpen() {
						t.Errorf("the owner record holds %+v and the gate %+v, want the actor running with its gate open", sleep, q.launchers.Status(agent.Token))
					}
				case SleepSuspending:
					if got := state(); got != substrate.StateSuspended {
						t.Fatalf("the actor is %s after the start, want suspended", got)
					}
					if sleep := q.sleeps.sleepOf(owner.UID); !sleep.Suspended || sleep.Transition != "" || !slices.Equal(sleep.Opens, []string{string(agent.Token)}) {
						t.Errorf("the owner record holds %+v, want the actor suspended with the open it owes", sleep)
					}
					q.d = q.decider()
					if got := q.d.Phase(key); got != "asleep" {
						t.Errorf("the decision's boot holds %s %s, want asleep", key, got)
					}
					q.d.Wake(key, q.sleeps.oweResume(owner.UID))
					q.d.Wait()
					if got := state(); got != substrate.StateRunning {
						t.Fatalf("the actor is %s after the wake, want running", got)
					}
					if sleep := q.sleeps.sleepOf(owner.UID); !runsFree(sleep) || !gateOpen() {
						t.Errorf("the owner record holds %+v and the gate %+v, want the actor running with its gate open", sleep, q.launchers.Status(agent.Token))
					}
				}
			})
		}
	}
}

// controller spawns the project's controller in its own actor, and returns its owner record and its agent as the
// launcher of its slot shows it.
func (q *quietRig) controller() (Owner, quiet.Agent) {
	q.t.Helper()
	spec := q.controllerSpec(1)
	if _, err := q.r.Spawn(q.ctx, spec); err != nil {
		q.t.Fatal(err)
	}
	owner, ok, err := q.owners.Live(q.ctx, OwnerController, testProject)
	if err != nil || !ok {
		q.t.Fatalf("the controller's owner record: %v (found %t)", err, ok)
	}
	agent := q.agentOf(spec.Claim, owner)
	q.sleeps.forgetWrites()
	return owner, agent
}

// A14 of the review of #21747: the controller's actor is a quiet key, its claim token. Its agent's quiet period
// suspends it, IssueSleeps reads it under that key, and a wake of the key resumes it, with the issue's actor left
// running.
//
// Controls (run first): a runtime that reads the key as an issue finds no actor and leaves the controller running; a
// read that keys the controller by its project fails the IssueSleeps check.
func TestTheControllerActorSleepsAndWakesAsAQuietKey(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	project, err := claim.ProjectToken(testProject)
	if err != nil {
		t.Fatal(err)
	}
	token := claim.ControllerToken(project)
	key, ok := runtime.QuietKey(token)
	if !ok || key != string(token) {
		t.Fatalf("QuietKey(%s) = %q, %t, want the claim token", token, key, ok)
	}
	controller, agent := q.controller()
	if agent.Token != token {
		t.Fatalf("the controller's agent is %s, want %s", agent.Token, token)
	}
	q.d.Told(quiet.Report{Agent: agent, Admits: true})
	q.timers.Advance(quiet.Period)
	q.d.Wait()
	if state, held := q.actorState(controller); !held || state.State != substrate.StateSuspended {
		t.Fatalf("the controller's actor is %s (held %t) after its quiet period, want suspended", state.State, held)
	}
	q.sleepsAre(runtime.IssueSleep{Key: key, UID: controller.UID, Asleep: true})
	if state := q.state(); state.State != substrate.StateRunning {
		t.Errorf("the issue's actor is %s, want running: only the controller was quiet", state.State)
	}
	q.d.Wake(key, q.sleeps.oweResume(controller.UID))
	q.d.Wait()
	if state, held := q.actorState(controller); !held || state.State != substrate.StateRunning {
		t.Fatalf("the controller's actor is %s (held %t) after the wake, want running", state.State, held)
	}
	if sleep := q.sleeps.sleepOf(controller.UID); !runsFree(sleep) {
		t.Errorf("the controller's record holds %+v after the wake, want it running with nothing owed", sleep)
	}
	if status := q.launchers.Status(token); status.Closed || status.Released {
		t.Errorf("the controller's gate is %+v after the wake, want open", status)
	}
}
