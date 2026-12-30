package daemon

import (
	"context"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/dispatch"

	"github.com/sjawhar/envoy/dispatchwire/report"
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

func (l startTaskLaunches) TaskClaimLaunches(context.Context, claim.Token) ([]store.SavedTaskLaunch, error) {
	return l.rows, l.err
}

type startTaskAuthority struct {
	eligible bool
	noText   bool
	textRead bool
	err      error
	errOf    map[string]error
	asked    int
	session  string
	current  []store.SavedTaskLaunch
}

func dispatchStatus(status int) error {
	return &dispatch.Error{Status: status, Message: "Dispatch refused the launch"}
}

func (a *startTaskAuthority) TaskLaunchText(_ context.Context, launch claim.TaskLaunch, session string, proof claim.TaskLaunchProof) (dispatch.TaskLaunchWord, error) {
	a.asked++
	a.session = session
	current := a.current
	if current == nil {
		current = []store.SavedTaskLaunch{startTaskLaunchRow("", startTaskSession, startTaskGeneration)}
	}
	found := false
	for _, row := range current {
		if row.TaskLaunch != launch {
			continue
		}
		found = true
		if row.Session != session || row.TaskLaunchProof != proof {
			return dispatch.TaskLaunchWord{}, &dispatch.Error{Status: http.StatusForbidden,
				Code: "RUN_REPORT_FORBIDDEN", Message: "the session, team or binding does not hold this launch"}
		}
		break
	}
	if !found {
		return dispatch.TaskLaunchWord{}, &dispatch.Error{Status: http.StatusConflict,
			Code: "RUN_REPORT_CONFLICT", Message: "the task launch is not current"}
	}
	if err, named := a.errOf[proof.BindingID]; named {
		return dispatch.TaskLaunchWord{}, err
	}
	if a.err != nil {
		return dispatch.TaskLaunchWord{}, a.err
	}
	if !a.eligible {
		return dispatch.TaskLaunchWord{}, dispatchStatus(http.StatusConflict)
	}
	word := dispatch.TaskLaunchWord{Eligible: true}
	if !a.noText {
		bound := time.Date(2026, 12, 29, 9, 0, 0, 0, time.UTC)
		word.TaskText = &report.SavedTaskText{Text: "", BoundAt: &bound}
		if a.textRead {
			read := bound.Add(time.Minute)
			word.TaskText.ReadAt = &read
		}
	}
	return word, nil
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

func givesWork(context.Context, string) (taskWorkHold, error) { return taskWorkFree, nil }

func newStartTaskRig(t *testing.T, claimOf supervise.Claim, found bool, launches startTaskLaunches, authority *startTaskAuthority) *startTaskRig {
	return newStartTaskRigWith(t, claimOf, found, launches, givesWork, authority)
}

func newStartTaskRigWith(t *testing.T, claimOf supervise.Claim, found bool, launches startTaskLaunches,
	hold func(context.Context, string) (taskWorkHold, error), authority *startTaskAuthority,
) *startTaskRig {
	t.Helper()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	recorder := &endRecorder{runs: map[claim.Token]store.TaskwayRun{
		token: {Claim: token, Generation: startTaskGeneration}}}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true },
		recorder, time.Now, quietLogger())
	runs.decide(launches, func(claim.Token) (supervise.Claim, bool) { return claimOf, found }, hold, authority)
	return &startTaskRig{runs: runs, token: token, authority: authority}
}

func (r *startTaskRig) ask(t *testing.T, generation uint64, session string) shimwire.LauncherStartTaskAnswer {
	t.Helper()
	return r.runs.StartTask(context.Background(), r.token, "pod-8", shimwire.LauncherStartTask{ID: "ask-1", Generation: generation, Session: session})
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
		hold       func(context.Context, string) (taskWorkHold, error)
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
		{name: "no open launch while the project is paused", generation: startTaskGeneration, session: startTaskSession,
			claimOf: workingClaim(), found: true, launches: startTaskLaunches{rows: []store.SavedTaskLaunch{otherSession}},
			authority: &startTaskAuthority{eligible: true},
			hold:      func(context.Context, string) (taskWorkHold, error) { return taskWorkPaused, nil }, want: shimwire.StartTaskNone},
		{name: "the project is paused", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			hold: func(context.Context, string) (taskWorkHold, error) { return taskWorkPaused, nil }, want: shimwire.StartTaskWait},
		{name: "the daemon is being replaced", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			hold: func(context.Context, string) (taskWorkHold, error) { return taskWorkReplaced, nil }, want: shimwire.StartTaskWait},
		{name: "the issue is stopped", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{eligible: true},
			hold: func(context.Context, string) (taskWorkHold, error) { return taskWorkStopped, nil }, want: shimwire.StartTaskNone},
		{name: "the daemon cannot read what holds the work", generation: startTaskGeneration, session: startTaskSession,
			claimOf: workingClaim(), found: true, launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			authority: &startTaskAuthority{eligible: true},
			hold: func(context.Context, string) (taskWorkHold, error) {
				return taskWorkUnread, errors.New("the store did not answer")
			},
			want: shimwire.StartTaskWait},
		{name: "Dispatch refuses the launch", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, authority: &startTaskAuthority{},
			want: shimwire.StartTaskNone},
		{name: "Dispatch does not know the attempt, 404", generation: startTaskGeneration, session: startTaskSession,
			claimOf: workingClaim(), found: true, launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			authority: &startTaskAuthority{eligible: true, errOf: map[string]error{"binding-1": dispatchStatus(http.StatusNotFound)}},
			want:      shimwire.StartTaskNone},
		{name: "the launch is not the current one, 409", generation: startTaskGeneration, session: startTaskSession,
			claimOf: workingClaim(), found: true, launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			authority: &startTaskAuthority{eligible: true, errOf: map[string]error{"binding-1": dispatchStatus(http.StatusConflict)}},
			want:      shimwire.StartTaskNone},
		{name: "control: Dispatch fails with 500", generation: startTaskGeneration, session: startTaskSession,
			claimOf: workingClaim(), found: true, launches: startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			authority: &startTaskAuthority{eligible: true, errOf: map[string]error{"binding-1": dispatchStatus(http.StatusInternalServerError)}},
			want:      shimwire.StartTaskWait},
		{name: "Dispatch does not answer", generation: startTaskGeneration, session: startTaskSession, claimOf: workingClaim(), found: true,
			launches:  startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
			authority: &startTaskAuthority{err: errors.New("Dispatch did not answer")}, want: shimwire.StartTaskWait},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			hold := tc.hold
			if hold == nil {
				hold = givesWork
			}
			rig := newStartTaskRigWith(t, tc.claimOf, tc.found, tc.launches, hold, tc.authority)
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
		token: {Claim: token, Generation: startTaskGeneration}}}
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, recorder, time.Now, quietLogger())
	runs.decide(startTaskLaunches{rows: []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}},
		claimOf, givesWork, &startTaskAuthority{eligible: true})
	answer := runs.StartTask(context.Background(), token, "pod-8", shimwire.LauncherStartTask{ID: "ask-2", Generation: startTaskGeneration, Session: startTaskSession})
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
	answer := runs.StartTask(context.Background(), token, "pod-1", shimwire.LauncherStartTask{ID: "ask-3", Generation: 1, Session: "ses-1"})
	if answer.State != shimwire.StartTaskWait || answer.Reason == "" {
		t.Fatalf("the answer of a daemon that decides nothing = %+v, want wait with a reason", answer)
	}
}

func TestTheOneEligibleLaunchOfTheSessionIsTheAnswer(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	older := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	older.Attempt, older.Launch, older.BindingID = "attempt-old", 2, "binding-old"
	present := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	authority := &startTaskAuthority{eligible: true, errOf: map[string]error{"binding-old": dispatchStatus(http.StatusConflict)}}
	rig := newStartTaskRig(t, workingClaim(), true, startTaskLaunches{rows: []store.SavedTaskLaunch{older, present}}, authority)
	answer := rig.ask(t, startTaskGeneration, startTaskSession)
	if answer.State != shimwire.StartTaskMayStart || answer.Launch == nil || answer.Launch.Attempt != startTaskAttempt {
		t.Fatalf("the answer = %+v, want may-start with the launch of %s, not the higher number of the older attempt", answer, startTaskAttempt)
	}
}

func TestMoreThanOneCurrentLaunchOfARunAnswersWait(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	second := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	second.Attempt, second.BindingID = "attempt-2", "binding-2"
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	rig := newStartTaskRig(t, workingClaim(), true,
		startTaskLaunches{rows: []store.SavedTaskLaunch{first, second}},
		&startTaskAuthority{eligible: true, current: []store.SavedTaskLaunch{first, second}})
	if answer := rig.ask(t, startTaskGeneration, startTaskSession); answer.State != shimwire.StartTaskWait {
		t.Fatalf("two current launches = %+v, want wait", answer)
	}
}

func TestTheWorkHoldOfAnIssueComesFromTheStore(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	project, err := claim.ProjectToken("LEGION")
	if err != nil {
		t.Fatal(err)
	}
	w := &workflowRuntime{pool: st.Pool(), bootStore: st, dispatchProject: "LEGION", projectID: project, releaseMark: &projectRelease{}}

	hold, err := w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkFree {
		t.Fatalf("control: the hold of a running issue = %q, %v; want none", hold, err)
	}
	if allowed, err := w.taskLaunchAllowed(ctx, custodyTestIssue); !allowed || err != nil {
		t.Fatalf("control: taskLaunchAllowed of a running issue = %t, %v; want true", allowed, err)
	}

	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = $1 where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkStopped {
		t.Fatalf("the hold of a stopped issue = %q, %v; want %q", hold, err, taskWorkStopped)
	}
	if allowed, err := w.taskLaunchAllowed(ctx, custodyTestIssue); allowed || err != nil {
		t.Fatalf("taskLaunchAllowed of a stopped issue = %t, %v; want false, as before", allowed, err)
	}

	if _, err := st.Pool().Exec(ctx, `update issues set stopped_by = '' where key = $1`, custodyTestIssue); err != nil {
		t.Fatal(err)
	}

	if _, err := st.Pool().Exec(ctx, `insert into project_pauses (project, began_at, by_kind, reason)
		values ('LEGION', now(), 'operator', 'the model provider is down')`); err != nil {
		t.Fatal(err)
	}
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkPaused {
		t.Fatalf("the hold while the project is paused = %q, %v; want %q", hold, err, taskWorkPaused)
	}
	if _, err := st.Pool().Exec(ctx, `update project_pauses set ended_at = now(), ended_by_kind = 'operator', ended_by_session = '' where ended_at is null`); err != nil {
		t.Fatal(err)
	}

	if _, _, err := st.StartProjectRelease(ctx, "LEGION", time.Now, time.Minute); err != nil {
		t.Fatal(err)
	}
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkReleased {
		t.Fatalf("the hold while the project is being released = %q, %v; want %q", hold, err, taskWorkReleased)
	}
	if _, err := st.Pool().Exec(ctx, `update project_releases set ended_at = now() where ended_at is null`); err != nil {
		t.Fatal(err)
	}
	w.releaseMark.mark()
	hold, err = w.taskWorkHold(ctx, custodyTestIssue)
	if err != nil || hold != taskWorkReplaced {
		t.Fatalf("the hold while the daemon is being replaced = %q, %v; want %q", hold, err, taskWorkReplaced)
	}
	if allowed, err := w.taskLaunchAllowed(ctx, custodyTestIssue); allowed || err != nil {
		t.Fatalf("taskLaunchAllowed while the daemon is being replaced = %t, %v; want false, as before", allowed, err)
	}
}

func TestALaunchWhoseTextDispatchHasNotSavedYetWaits(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	authority := &startTaskAuthority{eligible: true, noText: true}
	rig := newStartTaskRig(t, workingClaim(), true,
		startTaskLaunches{rows: []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}}, authority)
	answer := rig.ask(t, startTaskGeneration, startTaskSession)
	if answer.State != shimwire.StartTaskWait || !strings.Contains(answer.Reason, "text") {
		t.Fatalf("a launch whose text Dispatch has not saved answers %+v, want a wait for the text", answer)
	}
	if answer.Launch != nil {
		t.Fatalf("the wait names a launch: %+v", answer.Launch)
	}
}

func TestAStartTaskFromAnEarlierPodCannotStartTheCurrentPodsTask(t *testing.T) {
	t.Parallel()
	token, err := claim.NewToken("s1", startTaskIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	authority := &startTaskAuthority{eligible: true}
	rig := newStartTaskRig(t, workingClaim(), true,
		startTaskLaunches{rows: []store.SavedTaskLaunch{startTaskLaunchRow(token, startTaskSession, startTaskGeneration)}}, authority)
	answer := rig.runs.StartTask(t.Context(), rig.token, "earlier-pod",
		shimwire.LauncherStartTask{ID: "stale", Generation: startTaskGeneration, Session: startTaskSession})
	if answer.State != shimwire.StartTaskNone || authority.asked != 0 {
		t.Fatalf("the earlier pod got %+v and asked Dispatch %d times, want none without a read", answer, authority.asked)
	}
	if current := rig.ask(t, startTaskGeneration, startTaskSession); current.State != shimwire.StartTaskMayStart {
		t.Fatalf("the current pod got %+v, want may-start", current)
	}
}

func TestTheStartTaskStandInRefusesAsDispatchDoes(t *testing.T) {
	t.Parallel()
	row := startTaskLaunchRow("", startTaskSession, startTaskGeneration)
	for _, tc := range []struct {
		name    string
		launch  claim.TaskLaunch
		session string
		proof   claim.TaskLaunchProof
		ready   bool
		want    int
	}{
		{name: "the exact ready launch", launch: row.TaskLaunch, session: row.Session, proof: row.TaskLaunchProof, ready: true},
		{name: "the launch is not ready", launch: row.TaskLaunch, session: row.Session, proof: row.TaskLaunchProof, want: http.StatusConflict},
		{name: "another session", launch: row.TaskLaunch, session: "someone-else", proof: row.TaskLaunchProof, ready: true, want: http.StatusForbidden},
		{name: "another team", launch: row.TaskLaunch, session: row.Session, proof: claim.TaskLaunchProof{TeamRun: "someone-else", BindingID: row.BindingID}, ready: true, want: http.StatusForbidden},
		{name: "another binding", launch: row.TaskLaunch, session: row.Session, proof: claim.TaskLaunchProof{TeamRun: row.TeamRun, BindingID: "someone-else"}, ready: true, want: http.StatusForbidden},
	} {
		t.Run(tc.name, func(t *testing.T) {
			word, err := (&startTaskAuthority{eligible: tc.ready}).TaskLaunchText(t.Context(), tc.launch, tc.session, tc.proof)
			if tc.want == 0 {
				if err != nil || !word.Eligible {
					t.Fatalf("ready launch = %+v, %v", word, err)
				}
				return
			}
			var refused *dispatch.Error
			if !errors.As(err, &refused) || refused.Status != tc.want {
				t.Fatalf("the stand-in answered %+v, %v; want status %d", word, err, tc.want)
			}
		})
	}
}
