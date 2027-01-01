package actors

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"sync"
	"sync/atomic"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/quiet"
	"github.com/sjawhar/legion/daemon/internal/quiet/quiettest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/actors/substrate"
	"github.com/sjawhar/legion/daemon/internal/shimwire"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
)

// sleepOwners adds the record of a quiet suspend to the rig's owner store, as the daemon's store keeps it.
type sleepOwners struct {
	*fakeOwners
	mu     sync.Mutex
	sleeps map[string]Sleep // by actor UID
	writes []Sleep
}

func (s *sleepOwners) RecordSleep(ctx context.Context, uid string, _ int64, sleep Sleep) (Owner, error) {
	owner, ok, err := s.ByUID(ctx, uid)
	if err != nil || !ok {
		return Owner{}, errors.Join(ErrNoOwner, err)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.sleeps == nil {
		s.sleeps = map[string]Sleep{}
	}
	s.sleeps[uid] = sleep
	s.writes = append(s.writes, sleep)
	return owner, nil
}

func (s *sleepOwners) Sleeps(ctx context.Context) ([]OwnerSleep, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []OwnerSleep
	for uid, sleep := range s.sleeps {
		if !sleep.Suspended && sleep.Transition == "" {
			continue
		}
		owner, ok, err := s.fakeOwners.ByUID(ctx, uid)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, OwnerSleep{Owner: owner, Sleep: sleep})
		}
	}
	return out, nil
}

func (s *sleepOwners) sleepOf(uid string) Sleep {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.sleeps[uid]
}

// quietRig is a rig with a running actor of LEGION-208 whose tester runs, and a quiet decision over the actor
// runtime, with the tester's launcher played for its admission orders.
type quietRig struct {
	*rig
	sleeps    *sleepOwners
	ownJob    atomic.Bool
	actor     Owner
	tester    quiet.Agent
	launchers *quiettest.Launchers
	timers    *quiettest.ManualTimers
	d         *quiet.Decider
}

func newQuietRig(t *testing.T) *quietRig {
	t.Helper()
	q := &quietRig{launchers: &quiettest.Launchers{}, timers: &quiettest.ManualTimers{}}
	q.rig = newRig(t, func(o *Options) {
		q.sleeps = &sleepOwners{fakeOwners: o.Owners.(*fakeOwners)}
		o.Owners = q.sleeps
		o.OwnJobWaits = func(string) bool { return q.ownJob.Load() }
	})
	spec := q.spec(testIssue, claim.RoleTester, 1)
	if _, err := q.r.Spawn(q.ctx, spec); err != nil {
		t.Fatal(err)
	}
	q.actor = q.owner(testIssue)
	q.tester = quiet.Agent{Token: spec.Claim, PodUID: q.actor.UID, Generation: 1}
	q.d = quiet.New(quiet.Config{Sleeper: q.r, Admit: q.launchers, Hold: q.r.SuspendHold, Timers: q.timers})
	t.Cleanup(q.d.Close)
	return q
}

func (q *quietRig) quietPeriod() {
	q.d.Told(quiet.Report{Agent: q.tester, Admits: true})
	q.timers.Advance(quiet.Period)
	q.d.Wait()
}

func (q *quietRig) state() substrate.Actor {
	q.t.Helper()
	actor, ok := q.actorState(q.actor)
	if !ok {
		q.t.Fatalf("Agent Substrate holds no actor %s of uid %s", q.actor.Name, q.actor.UID)
	}
	return actor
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

// v-no-restart-release, run 1, on the actor runtime: a quiet issue's agents release their roles and
// registration with no process stopped, admission closes, and the actor is suspended, never deleted, with no
// relaunch. A wake resumes the same actor with the same processes, and the open lets the agents register and
// claim their roles again.
//
// Controls (run first): a build whose quiet pass deletes the actor, as idle release did, leaves no actor to
// resume and fails; a build that ends the actor's processes at the suspend shows other processes after the
// resume and fails.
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
	if sleep := q.sleeps.sleepOf(q.actor.UID); !sleep.Suspended || sleep.Transition != "" {
		t.Errorf("the owner record holds %+v, want the actor suspended with no transition", sleep)
	}
	want := []string{string(q.tester.Token) + " close", string(q.tester.Token) + " release", string(q.tester.Token) + " status"}
	if got := orderNames(q.launchers.Orders()); !slices.Equal(got, want) {
		t.Errorf("the tester's launcher got %q, want %q", got, want)
	}
	if during := q.pids(); !slices.Equal(during, before) {
		t.Errorf("the actor's processes are %v while it is suspended, want %v kept", during, before)
	}

	if err := q.d.Wake(q.ctx, testIssue); err != nil {
		t.Fatalf("the wake of the suspended issue: %v", err)
	}
	q.d.Wait()
	if state := q.state(); state.State != substrate.StateRunning || state.UID != q.actor.UID {
		t.Fatalf("after the wake the actor is %s with uid %s, want running with uid %s", state.State, state.UID, q.actor.UID)
	}
	if after := q.pids(); !slices.Equal(after, before) {
		t.Errorf("the actor's processes are %v after the resume, want the same %v", after, before)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); sleep.Suspended || sleep.Transition != "" {
		t.Errorf("the owner record holds %+v after the wake, want the actor running", sleep)
	}
	if got := orderNames(q.launchers.Orders()); got[len(got)-1] != string(q.tester.Token)+" open" {
		t.Errorf("the tester's launcher got %q, want an open after the resume, which starts its registration and roles again", got)
	}
	if status := q.launchers.Status(q.tester.Token); status.Closed || status.Released {
		t.Errorf("the tester's gate is %+v after the resume, want open", status)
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
// calls the suspend off, and the actor keeps running.
//
// Control (run first): a build that drops a wake during the release suspends the actor, and the agent sleeps.
func TestAWakeDuringTheReleaseKeepsTheActorRunning(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	var woke error
	q.launchers.OnOrder(func(order quiettest.Order) {
		if order.Op == shimwire.AdmissionOpRelease {
			woke = q.d.Wake(context.Background(), testIssue)
		}
	})
	q.quietPeriod()
	if !errors.Is(woke, quiet.ErrInTransition) {
		t.Fatalf("the wake during the release answered %v, want ErrInTransition", woke)
	}
	if state := q.state(); state.State != substrate.StateRunning {
		t.Fatalf("the actor is %s after a wake during the release, want running", state.State)
	}
	if sleep := q.sleeps.sleepOf(q.actor.UID); sleep.Suspended || sleep.Transition != "" {
		t.Errorf("the owner record holds %+v, want the actor running", sleep)
	}
	if status := q.launchers.Status(q.tester.Token); status.Closed || status.Released {
		t.Errorf("the tester's gate is %+v, want open, so that it takes the message", status)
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
	if sleep := q.sleeps.sleepOf(q.actor.UID); !sleep.Suspended {
		t.Errorf("the owner record holds %+v, want the actor suspended", sleep)
	}
}

// The actor runtime's own hold, the daemon's read of the agents that wait for their own job, refuses the record of
// a transition: no actor suspends while an agent in it waits for its own job.
func TestTheActorRuntimeRefusesToSuspendWhileAnAgentWaitsForItsOwnJob(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	q.ownJob.Store(true)
	if err := q.r.RecordIssueSleep(q.ctx, testIssue, "t-1"); !errors.Is(err, runtime.ErrSleepHeld) {
		t.Fatalf("RecordIssueSleep while the agent waits for its own job = %v, want ErrSleepHeld", err)
	}
	if err := q.r.SleepIssue(q.ctx, testIssue, "t-1"); !errors.Is(err, runtime.ErrSleepHeld) {
		t.Fatalf("SleepIssue while the agent waits for its own job = %v, want ErrSleepHeld", err)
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

// A boot reads the actors recorded suspended, and a transition that did not end, from the owner records.
func TestTheActorRuntimeReadsWhatItRecordedOfASuspend(t *testing.T) {
	t.Parallel()
	q := newQuietRig(t)
	if err := q.r.RecordIssueSleep(q.ctx, testIssue, "t-1"); err != nil {
		t.Fatal(err)
	}
	sleeps, err := q.r.IssueSleeps(q.ctx)
	if err != nil || len(sleeps) != 1 || sleeps[0] != (runtime.IssueSleep{Issue: testIssue, Transition: "t-1"}) {
		t.Fatalf("IssueSleeps = %+v, %v, want the transition t-1 of %s", sleeps, err, testIssue)
	}
	if err := q.r.SleepIssue(q.ctx, testIssue, "t-1"); err != nil {
		t.Fatal(err)
	}
	sleeps, err = q.r.IssueSleeps(q.ctx)
	if err != nil || len(sleeps) != 1 || sleeps[0] != (runtime.IssueSleep{Issue: testIssue, Asleep: true}) {
		t.Fatalf("IssueSleeps = %+v, %v, want %s asleep", sleeps, err, testIssue)
	}
	if err := q.r.WakeIssue(q.ctx, testIssue); err != nil {
		t.Fatal(err)
	}
	if sleeps, err := q.r.IssueSleeps(q.ctx); err != nil || len(sleeps) != 0 {
		t.Fatalf("IssueSleeps after the wake = %+v, %v, want none", sleeps, err)
	}
}

func orderNames(orders []quiettest.Order) []string {
	out := make([]string, len(orders))
	for i, order := range orders {
		out[i] = order.String()
	}
	return out
}
