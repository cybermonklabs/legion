package daemon

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const (
	startTaskGeneration = 8
	startTaskSession    = "ses-8"
	startTaskIssue      = "S1-2"
	startTaskAttempt    = "attempt-1"
)

type startTaskLaunches struct {
	rows []store.SavedTaskLaunch
	err  error
}

func (l startTaskLaunches) TaskProcessLaunches(context.Context, claim.Token, uint64) ([]store.SavedTaskLaunch, error) {
	return l.rows, l.err
}

type startTaskAuthority struct {
	eligible bool
	err      error
	asked    int
	session  string
}

func (a *startTaskAuthority) TaskLaunchEligible(_ context.Context, _ claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (bool, error) {
	a.asked++
	a.session = session
	if proof.TeamRun == "" || proof.BindingID == "" {
		return false, errors.New("the ask carried no exact proof of the launch")
	}
	return a.eligible, a.err
}

func startTaskLaunchRow(token claim.Token, session string, generation uint64) store.SavedTaskLaunch {
	row := store.SavedTaskLaunch{Claim: token, Session: session, ProcessGeneration: generation}
	row.Issue, row.Task, row.Attempt, row.Launch = startTaskIssue, "build", startTaskAttempt, 1
	row.TeamRun, row.BindingID = "team-1", "binding-1"
	return row
}

type startTaskRig struct {
	runs      *taskwayRuns
	token     claim.Token
	authority *startTaskAuthority
}

func givesWork(context.Context, string) (bool, error) { return true, nil }

func newStartTaskRig(t *testing.T, claimOf supervise.Claim, found bool, launches startTaskLaunches, authority *startTaskAuthority) *startTaskRig {
	return newStartTaskRigWith(t, claimOf, found, launches, givesWork, authority)
}

func newStartTaskRigWith(t *testing.T, claimOf supervise.Claim, found bool, launches startTaskLaunches,
	allowed func(context.Context, string) (bool, error), authority *startTaskAuthority,
) *startTaskRig {
	t.Helper()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	recorder := &endRecorder{runs: map[claim.Token]store.TaskwayRun{
		token: {Claim: token, Generation: startTaskGeneration, Session: startTaskSession, Conversation: "conv-8"}}}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		recorder, time.Now, quietLogger())
	runs.decide(launches, func(claim.Token) (supervise.Claim, bool) { return claimOf, found }, allowed, authority)
	return &startTaskRig{runs: runs, token: token, authority: authority}
}

func (r *startTaskRig) ask(t *testing.T, generation uint64, session string) shimwire.LauncherStartTaskAnswer {
	t.Helper()
	return r.runs.StartTask(context.Background(), r.token, shimwire.LauncherStartTask{ID: "ask-1", Generation: generation, Session: session})
}

func workingClaim() supervise.Claim {
	return supervise.Claim{Issue: startTaskIssue, Role: claim.RoleImplementer, Generation: startTaskGeneration, State: supervise.StateReady}
}

func TestAnAgentOfTheRunningLaunchMayStartItsTask(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	authority := &startTaskAuthority{eligible: true}
	rig := newStartTaskRig(t, workingClaim(), true,
		startTaskLaunches{rows: []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}}, authority)
	answer := rig.ask(t, startTaskGeneration, startTaskSession)
	if answer.State != shimwire.StartTaskMayStart || answer.Launch == nil {
		t.Fatalf("the answer = %+v, want may-start with its launch", answer)
	}
	if answer.Launch.Issue != startTaskIssue || answer.Launch.Attempt != startTaskAttempt || answer.Launch.Launch != 1 ||
		answer.Launch.BindingID != "binding-1" {
		t.Errorf("the launch of the answer = %+v, want the current launch of %s", answer.Launch, startTaskAttempt)
	}
	if authority.asked != 1 {
		t.Errorf("Dispatch was asked %d times, want once", authority.asked)
	}
	if authority.session != startTaskSession {
		t.Errorf("Dispatch was asked under the session %q, want the run's own session %q", authority.session, startTaskSession)
	}
}

func TestEachCheckOfMayIStartRefusesOnItsOwn(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	row := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	ended := time.Now()
	reported := row
	reported.EndedAt = &ended
	otherSession := startTaskLaunchRow(token, "ses-7", startTaskGeneration)
	stopped := workingClaim()
	stopped.StoppedStartRow = 11
	released := workingClaim()
	released.State, released.ProjectReleaseStopped = supervise.StateQueued, true
	for _, tc := range []struct {
		name       string
		generation uint64
		session    string
		claimOf    supervise.Claim
		found      bool
		launches   startTaskLaunches
		allowed    func(context.Context, string) (bool, error)
		authority  *startTaskAuthority
		want       shimwire.StartTaskState
	}{
		{name: "another generation asks", generation: 7, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskNone},
		{name: "another session asks", generation: startTaskGeneration, session: "ses-other", claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskNone},
		{name: "no launch is bound to this run", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{otherSession}}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskNone},
		{name: "the launch is over", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{reported}}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskNone},
		{name: "the daemon cannot read the launch", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{err: errors.New("the store did not answer")}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskWait},
		{name: "the claim is stopped", generation: startTaskGeneration, session: startTaskSession, claimOf: stopped, found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskNone},
		{name: "the project is released", generation: startTaskGeneration, session: startTaskSession, claimOf: released, found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskWait},
		{name: "the daemon holds no machine of this claim", generation: startTaskGeneration, session: startTaskSession, found: false,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			want: shimwire.StartTaskWait},
		{name: "the project gives out no work", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			allowed: func(context.Context, string) (bool, error) { return false, nil }, want: shimwire.StartTaskWait},
		{name: "the daemon cannot read whether work is given out", generation: startTaskGeneration, session: startTaskSession,
			claimOf: workingClaim(), found: true, launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			authority: &startTaskAuthority{eligible: true},
			allowed:   func(context.Context, string) (bool, error) { return false, errors.New("the store did not answer") },
			want:      shimwire.StartTaskWait},
		{name: "Dispatch refuses the launch", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{},
			want: shimwire.StartTaskNone},
		{name: "Dispatch does not answer", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			authority: &startTaskAuthority{err: errors.New("Dispatch did not answer")}, want: shimwire.StartTaskWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			allowed := tc.allowed
			if allowed == nil {
				allowed = givesWork
			}
			rig := newStartTaskRigWith(t, tc.claimOf, tc.found, tc.launches, allowed, tc.authority)
			if answer := rig.ask(t, tc.generation, tc.session); answer.State != tc.want {
				t.Fatalf("%s = %+v, want %s", tc.name, answer, tc.want)
			}
		})
	}
}

func TestThePauseIsLookedAtAgainAfterDispatchAnswers(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	released := workingClaim()
	released.State, released.ProjectReleaseStopped = supervise.StateQueued, true
	looks := 0
	claimOf := func(claim.Token) (supervise.Claim, bool) {
		looks++
		if looks == 1 {
			return workingClaim(), true
		}
		return released, true
	}
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	recorder := &endRecorder{runs: map[claim.Token]store.TaskwayRun{
		token: {Claim: token, Generation: startTaskGeneration, Session: startTaskSession}}}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, recorder, time.Now, quietLogger())
	runs.decide(startTaskLaunches{rows: []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}},
		claimOf, givesWork, &startTaskAuthority{eligible: true})
	answer := runs.StartTask(context.Background(), token, shimwire.LauncherStartTask{ID: "ask-2", Generation: startTaskGeneration, Session: startTaskSession})
	if answer.State != shimwire.StartTaskWait {
		t.Fatalf("a pause that began while Dispatch answered = %+v, want wait", answer)
	}
	if looks < 2 {
		t.Errorf("the daemon looked at the pause %d times, want it looked again after Dispatch answered", looks)
	}
}

func TestADaemonThatDecidesNothingYetAnswersWait(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	answer := runs.StartTask(context.Background(), token, shimwire.LauncherStartTask{ID: "ask-3", Generation: 1, Session: "ses-1"})
	if answer.State != shimwire.StartTaskWait || answer.Reason == "" {
		t.Fatalf("the answer of a daemon that decides nothing = %+v, want wait with a reason", answer)
	}
}
