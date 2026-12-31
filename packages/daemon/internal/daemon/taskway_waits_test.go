package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

const savedWaitKey = "5b0b5a3c-7f0e-4c53-9a53-1f2a8d1f4f11"

type declaredWait struct {
	issue, id string
	in        report.TaskWaitDeclaration
}

type waitBoard struct {
	dispatch.TaskWaitClient
	answers  error
	declared []declaredWait
}

func (b *waitBoard) DeclareTaskWait(_ context.Context, issue, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	b.declared = append(b.declared, declaredWait{issue, id, in})
	return report.TaskWait{ID: id, Current: true}, b.answers
}

type keptWaits map[string]bool

func (k keptWaits) KeepTakenWait(_ context.Context, id string, ownJob bool) error {
	k[id] = ownJob
	return nil
}

type noKeptWaits struct{}

func (noKeptWaits) KeepTakenWait(context.Context, string, bool) error {
	return errors.New("the database is away")
}

func savedWaitFile(t *testing.T, change func(*launcherwire.SavedWait)) json.RawMessage {
	t.Helper()
	saved := launcherwire.SavedWait{
		Key: savedWaitKey, Body: `{"waiting_on":"my build","wake_at":"2026-12-31T09:00:00Z","own_job":true}`, Issue: custodyTestIssue,
		Attempt: custodyTestAttempt, Launch: 3, BindingID: "saved-binding", Session: "saved-session", SavedAt: time.Date(2026, 12, 31, 7, 0, 0, 0, time.UTC),
	}
	change(&saved)
	file, err := json.Marshal(saved)
	if err != nil {
		t.Fatal(err)
	}
	return file
}

func waitRuns(t *testing.T) (*taskwayRuns, *savedReportRig, *waitBoard, keptWaits) {
	t.Helper()
	rig, board, kept := newSavedReportRig(t), &waitBoard{}, keptWaits{}
	runs := newTaskwayRuns()
	runs.sends(rig.savedReports)
	if _, _, err := runs.SendReport(t.Context(), rig.role, savedWaitFile(t, func(*launcherwire.SavedWait) {})); !errors.Is(err, errReportsUnwired) {
		t.Fatalf("a daemon that cannot declare a wait yet gave the error %v, want errReportsUnwired, so that the launcher sends the wait again", err)
	}
	runs.declares(savedWaits{launches: rig.record, dispatch: board, taken: kept, log: quietLogger()})
	return runs, rig, board, kept
}

func TestASavedWaitIsDeclaredUnderItsKeyForItsRecordedLaunch(t *testing.T) {
	t.Parallel()
	runs, rig, board, kept := waitRuns(t)
	launch := rig.record.launches[0]
	want := declaredWait{custodyTestIssue, savedWaitKey, report.TaskWaitDeclaration{TaskWaitProof: launch.TaskWaitProof(), WaitingOn: "my build",
		WakeAt: time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)}}
	for range 2 {
		status, body, err := runs.SendReport(t.Context(), rig.role, savedWaitFile(t, func(*launcherwire.SavedWait) {}))
		if err != nil || status != http.StatusOK || !strings.Contains(body, savedWaitKey) {
			t.Fatalf("got the status %d, the body %q and the error %v, want the wait of Dispatch", status, body, err)
		}
	}
	if !reflect.DeepEqual(board.declared, []declaredWait{want, want}) {
		t.Errorf("Dispatch got %+v, want twice %+v: a repeat is the same wait", board.declared, want)
	}
	if !reflect.DeepEqual(kept, keptWaits{savedWaitKey: true}) || len(rig.taker.sent) != 0 {
		t.Errorf("the daemon kept the waits %v and sent %d reports, want the one wait for an own job and no report", kept, len(rig.taker.sent))
	}
}

func TestAWaitThatDispatchDidNotTakeGetsItsFinalAnswerOrIsSentAgain(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		change   func(*launcherwire.SavedWait)
		answers  error
		status   int
		says     string
		declared int
		bare     bool
		unkept   bool
	}{
		"for the launch of another role": {change: func(w *launcherwire.SavedWait) { w.Launch = 4 }, status: http.StatusForbidden, says: "SAVED_WAIT_NOT_THIS_ROLE"},
		"for a launch that nobody knows": {change: func(w *launcherwire.SavedWait) { w.Launch = 9 }, status: http.StatusForbidden, says: "SAVED_WAIT_NOT_THIS_ROLE"},
		"with a body that is no wait": {change: func(w *launcherwire.SavedWait) { w.Body = `{"waiting_on":"my build"}` },
			status: http.StatusBadRequest, says: "SAVED_WAIT_NOT_READABLE"},
		"for a launch that is over": {answers: &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT", Message: "not current"},
			status: http.StatusConflict, says: "RUN_REPORT_CONFLICT", declared: 1},
		"with a time that is too far away": {answers: &dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_ASK", Message: "at most 24 hours"},
			status: http.StatusBadRequest, says: "at most 24 hours", declared: 1},
		"while its launch has no session yet": {bare: true},
		"while the daemon cannot keep it":     {unkept: true, declared: 1},
		"while Dispatch is away":              {answers: errors.New("connection refused"), declared: 1},
		"while Dispatch fails":                {answers: &dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL"}, declared: 1},
		"while the login of the daemon ends":  {answers: &dispatch.Error{Status: http.StatusUnauthorized, Code: "UNAUTHORIZED"}, declared: 1},
		"while Dispatch gets too many calls":  {answers: &dispatch.Error{Status: http.StatusTooManyRequests}, declared: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			runs, rig, board, kept := waitRuns(t)
			board.answers = tc.answers
			if tc.bare {
				rig.record.launches[0].Session = ""
			}
			if tc.unkept {
				runs.declares(savedWaits{launches: rig.record, dispatch: board, taken: noKeptWaits{}, log: quietLogger()})
			}
			status, body, err := runs.SendReport(t.Context(), rig.role, savedWaitFile(t, func(saved *launcherwire.SavedWait) {
				if tc.change != nil {
					tc.change(saved)
				}
			}))
			if status != tc.status || !strings.Contains(body, tc.says) || (err != nil) != (tc.status == 0) {
				t.Errorf("got the status %d, the body %q and the error %v, want the status %d with %q; an error means that the wait is sent again",
					status, body, err, tc.status, tc.says)
			}
			if len(board.declared) != tc.declared || len(kept) != 0 {
				t.Errorf("Dispatch got %d declarations and the daemon kept %v, want %d and none", len(board.declared), kept, tc.declared)
			}
		})
	}
}

func (r *taskNoticeRig) endWait(_ context.Context, issue, id string, proof report.TaskWaitProof) (report.TaskWait, error) {
	if r.endFails != nil {
		return report.TaskWait{}, r.endFails
	}
	row := startTaskLaunchRow(r.token, startTaskSession, r.generation)
	if issue != startTaskIssue || proof != row.TaskWaitProof() {
		return report.TaskWait{}, errors.New("Dispatch does not know this launch")
	}
	for _, wait := range r.board.People.Waits {
		if wait.TaskWait.ID == id {
			wait.TaskWait.Current, wait.TaskWait.EndedAt = false, &r.at
		}
	}
	return report.TaskWait{ID: id}, nil
}

func (r *taskNoticeRig) saysItWaits(id string, ownJob bool) func(*shimwire.LauncherTurnEnd) {
	r.ends.taken[id] = ownJob
	r.board.People.Waits = append(r.board.People.Waits, dispatch.WorkflowWait{TaskWait: &report.TaskWait{ID: id, Task: "build",
		Attempt: startTaskAttempt, Launch: 1, Session: startTaskSession, WaitingOn: "my build", Current: true}})
	return func(end *shimwire.LauncherTurnEnd) { end.Saved = []string{id} }
}

func (r *taskNoticeRig) wantWaits(t *testing.T, when string, want ...string) {
	t.Helper()
	var stand []string
	for _, wait := range r.board.TaskWaits() {
		if wait.Current {
			stand = append(stand, wait.ID)
		}
	}
	if !slices.Equal(stand, want) {
		t.Fatalf("%s: the waits %q stand in Dispatch, want %q", when, stand, want)
	}
}

func TestTheNextTurnEndsTheWaitOfAnAgent(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.endsTurn("turn-1", rig.saysItWaits("wait-1", false))
	rig.passes(time.Hour)
	rig.wantWaits(t, "while the agent waits", "wait-1")
	rig.wantHeard(t, "while the agent waits", 0, 0)
	rig.beginsTurn("turn-2")
	rig.endFails = errors.New("connection refused")
	rig.passes(time.Minute)
	rig.wantWaits(t, "while Dispatch does not answer", "wait-1")
	rig.endFails = nil
	rig.passes(time.Minute)
	rig.wantWaits(t, "in the next turn")
	rig.endsTurn("turn-2", nil)
	rig.passes(time.Minute)
	rig.wantHeard(t, "idle again without a wait", 1, 0)
}

func TestAShortTurnBetweenTwoLooksEndsTheWaitBeforeIt(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.endsTurn("turn-1", rig.saysItWaits("wait-1", false))
	rig.passes(time.Minute)
	rig.beginsTurn("turn-2")
	rig.endsTurn("turn-2", rig.saysItWaits("wait-2", false))
	rig.passes(time.Hour)
	rig.wantWaits(t, "after a turn that declared a new wait", "wait-2")
	rig.beginsTurn("turn-3")
	rig.endsTurn("turn-3", nil)
	rig.passes(time.Minute)
	rig.wantWaits(t, "after a turn without one")
	rig.wantHeard(t, "idle without a wait", 1, 0)
}

type lateWaits struct {
	dispatch.TaskWaitClient
	rig *taskNoticeRig
}

func (l lateWaits) AttemptLaunch(context.Context, string, string, uint64) (store.SavedTaskLaunch, bool, error) {
	return startTaskLaunchRow(l.rig.token, startTaskSession, l.rig.generation), true, nil
}

func (l lateWaits) DeclareTaskWait(_ context.Context, _, id string, in report.TaskWaitDeclaration) (report.TaskWait, error) {
	wait := report.TaskWait{ID: id, Task: in.Task, Attempt: in.Attempt, Launch: in.Launch, Session: in.Session, WaitingOn: in.WaitingOn, Current: true}
	l.rig.board.People.Waits = append(l.rig.board.People.Waits, dispatch.WorkflowWait{TaskWait: &wait})
	return wait, nil
}

func (l lateWaits) KeepTakenWait(_ context.Context, id string, ownJob bool) error {
	l.rig.ends.taken[id] = ownJob
	return nil
}

func TestTheDaemonLooksAgainWhenItTakesAWaitLate(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		then  func(*taskNoticeRig)
		waits []string
		rests []bool
	}{
		"while the agent rests":       {func(*taskNoticeRig) {}, []string{savedWaitKey}, []bool{false, true}},
		"while its next turn runs":    {func(rig *taskNoticeRig) { rig.beginsTurn("turn-2") }, nil, nil},
		"after its next turn is over": {func(rig *taskNoticeRig) { rig.endsTurn("turn-2", nil) }, nil, []bool{false, false}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			late, runs := lateWaits{rig: rig}, newTaskwayRuns()
			runs.sends(savedReports{})
			runs.declares(savedWaits{launches: late, dispatch: late, taken: late, log: quietLogger()})
			runs.tellAgain(rig.notices.shorten)
			rig.endsTurn("turn-1", func(end *shimwire.LauncherTurnEnd) { end.Saved = []string{savedWaitKey} })
			tc.then(rig)
			rig.passes(20 * time.Second)
			status, body, err := runs.SendReport(t.Context(), rig.token, savedWaitFile(t, func(saved *launcherwire.SavedWait) {
				saved.Issue, saved.Attempt, saved.Launch = startTaskIssue, startTaskAttempt, 1
			}))
			if err != nil || status != http.StatusOK {
				t.Fatalf("got the status %d, the body %q and the error %v, want that Dispatch took the wait", status, body, err)
			}
			rig.wantWaits(t, "when the daemon has taken the wait", savedWaitKey)
			rig.passes(20 * time.Second)
			rig.wantWaits(t, name, tc.waits...)
			rig.wantRests(t, name, tc.rests...)
		})
	}
}

func TestAWaitThatCameAnotherWayStaysUntilItsTime(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.declares(func(*report.TaskWait) {})
	rig.endsTurn("turn-1", rig.saysItWaits("wait-2", false))
	rig.beginsTurn("turn-2")
	rig.passes(time.Minute)
	rig.wantWaits(t, "after the next turn", "wait-1")
}

func (r *taskNoticeRig) wantRests(t *testing.T, when string, want ...bool) {
	t.Helper()
	var got []bool
	for _, rest := range r.ends.rests {
		got = append(got, rest.activity.BackgroundWork.Running)
		if kinds := rest.activity.BackgroundWork.Kinds; rest.activity.BackgroundWork.Running != slices.Equal(kinds, []string{"async-job"}) {
			t.Errorf("%s: the claim says that a job runs: %t, of the kinds %q", when, rest.activity.BackgroundWork.Running, kinds)
		}
	}
	if !slices.Equal(got, want) {
		t.Fatalf("%s: the claim got the words %v on a job that runs, want %v", when, got, want)
	}
}

func TestTheClaimOfARestingAgentSaysIfItWaitsForItsOwnJob(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.says("", "")
	rig.passes(time.Hour)
	rig.wantRests(t, "before its first turn", false)
	rig.beginsTurn("turn-1")
	rig.passes(time.Hour)
	rig.wantRests(t, "in its first turn", false)
	rig.endsTurn("turn-1", rig.saysItWaits("wait-1", true))
	rests := rig.at
	rig.passes(time.Hour)
	rig.wantRests(t, "while it waits for its own job", false, true)
	if last := rig.ends.rests[1]; last.generation != startTaskGeneration || last.activity.At.Before(rests) {
		t.Errorf("the claim got the word %+v, want one of the generation %d from after %s", last, startTaskGeneration, rests)
	}
	rig.beginsTurn("turn-2")
	rig.endsTurn("turn-2", rig.saysItWaits("wait-2", false))
	rig.passes(time.Hour)
	rig.wantRests(t, "while it waits for an event", false, true, false)
}

func TestTheClaimOfAnAgentThatMayWorkSaysNothing(t *testing.T) {
	t.Parallel()
	for name, state := range map[string]func(*taskNoticeRig){
		"nobody has told its state": func(*taskNoticeRig) {},
		"its turn runs":             func(rig *taskNoticeRig) { rig.beginsTurn("turn-1") },
		"the end of its turn waits for the answer to a report": func(rig *taskNoticeRig) { rig.says("", "turn-1") },
		"its launcher is away":                                 func(rig *taskNoticeRig) { rig.away = true; rig.endsTurn("turn-1", nil) },
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			state(rig)
			rig.passes(time.Hour)
			rig.wantRests(t, name)
		})
	}
}

func (r *taskNoticeRig) isReplaced() {
	state, _ := r.notices.agents.State(r.token)
	r.generation++
	row := startTaskLaunchRow(r.token, startTaskSession, r.generation)
	row.Launch, row.BindingID = 2, "binding-2"
	r.authority.current, r.authority.textRead = []store.SavedTaskLaunch{row}, false
	r.board.Attempts[0].Launches = append(r.board.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: 2, Session: startTaskSession})
	for _, wait := range r.board.People.Waits {
		wait.TaskWait.Current = false
	}
	r.newDaemon(startTaskLaunches{rows: []store.SavedTaskLaunch{row}}, givesWork)
	r.says("", state.Ended)
}

func TestAnAgentThatWaitedHearsOfItsTaskWhenItsProcessIsReplaced(t *testing.T) {
	t.Parallel()
	for name, ownJob := range map[string]bool{"it waited for its own job": true, "it waited for an event": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			rig.endsTurn("turn-1", rig.saysItWaits("wait-1", ownJob))
			rig.passes(time.Hour)
			rig.wantHeard(t, "while it waits", 0, 0)
			rig.wantRests(t, "while it waits", ownJob)
			rig.isReplaced()
			rig.passes(time.Minute)
			if kinds := slices.Compact(rig.kinds(t)); !slices.Equal(kinds, []string{"task-waiting"}) {
				t.Errorf("a minute after its new start it heard %q, want only that its task waits", kinds)
			}
			rig.wantRests(t, "after its new start", ownJob, false)
		})
	}
}

func TestAWaitStandsWhileTheLaunchersStateIsLate(t *testing.T) {
	t.Parallel()
	for name, ended := range map[string][]string{"the first turn ended": {"turn-1"}, "two turns ended": {"turn-1", "turn-2"}} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			rig.beginsTurn("turn-1")
			for _, turn := range ended[:len(ended)-1] {
				rig.savesEnd(turn, nil)
			}
			last := ended[len(ended)-1]
			rig.savesEnd(last, rig.saysItWaits("wait-1", true))
			rig.passes(time.Minute)
			rig.wantWaits(t, "while the state still shows the first turn", "wait-1")
			rig.says("", last)
			rig.passes(time.Hour)
			rig.wantWaits(t, "after the state came", "wait-1")
			rig.wantRests(t, "after the state came", true)
			rig.wantHeard(t, "after the state came", 0, 0)
			rig.beginsTurn("turn-3")
			rig.passes(time.Minute)
			rig.wantWaits(t, "in the next turn")
		})
	}
}

func TestAWaitStandsWhileItsAgentIsCompacted(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	runs := newTaskwayRuns()
	runs.agents, runs.runs = rig.notices.agents, rig.notices.registry
	runs.post = func(claim.Token, supervise.Event) bool { return true }
	tells := func(agent shimwire.LauncherAgent) {
		agent.Session, agent.Conversation = startTaskSession, startTaskSession
		runs.AgentStateTold(rig.token, "pod-8", 1, shimwire.LauncherChild{Generation: rig.generation, PID: 42, Agent: &agent})
	}
	rig.endsTurn("turn-1", rig.saysItWaits("wait-1", true))
	rig.passes(time.Minute)
	tells(shimwire.LauncherAgent{Turn: "turn-2", Ended: "turn-1", Compacting: true})
	rig.passes(time.Hour)
	rig.wantWaits(t, "during the compaction", "wait-1")
	rig.wantRests(t, "during the compaction", true)
	tells(shimwire.LauncherAgent{Ended: "turn-1"})
	rig.passes(time.Hour)
	rig.wantWaits(t, "after the compaction", "wait-1")
	rig.wantHeard(t, "after the compaction", 0, 0)
	rig.beginsTurn("turn-3")
	rig.passes(time.Minute)
	rig.wantWaits(t, "in the next turn of work")
}

func TestACompactionHidesNoTurnOfWorkThatEndedTheWait(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct {
		restarts bool
		declares []string
	}{
		"the turn declares no wait":                                  {},
		"the turn declares another wait":                             {declares: []string{"wait-2"}},
		"the daemon starts again during the compaction":              {restarts: true},
		"it starts again and the turn has declared another wait too": {restarts: true, declares: []string{"wait-2"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			compacts := func() {
				rig.notices.agents.Took(rig.token, taskway.AgentState{Connection: 1, Generation: rig.generation, Session: startTaskSession,
					Conversation: startTaskSession, Turn: "turn-3", Ended: "turn-2", Compacting: true})
			}
			rig.endsTurn("turn-1", rig.saysItWaits("wait-1", true))
			rig.passes(time.Minute)
			rig.wantWaits(t, "after its turn", "wait-1")
			rig.beginsTurn("turn-2")
			var end func(*shimwire.LauncherTurnEnd)
			for _, id := range tc.declares {
				end = rig.saysItWaits(id, false)
			}
			rig.endsTurn("turn-2", end)
			compacts()
			if tc.restarts {
				rig.newDaemon(rig.notices.launches, givesWork)
				compacts()
			}
			rig.passes(time.Minute)
			rig.wantWaits(t, "during the compaction", tc.declares...)
			rig.wantRests(t, "during the compaction", true)
			rig.says("", "turn-2")
			rig.passes(time.Hour)
			rig.wantWaits(t, "after the compaction", tc.declares...)
			rig.wantRests(t, "after the compaction", true, false)
		})
	}
}

func TestAWaitOfATurnThatEndsWhileTheDaemonLooksStands(t *testing.T) {
	t.Parallel()
	for name, runs := range map[string]bool{"its agent rested when the look began": false, "its turn ran when the look began": true} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			rig.endsTurn("turn-1", rig.saysItWaits("wait-1", false))
			rig.passes(time.Minute)
			rig.wantWaits(t, "after its turn", "wait-1")
			rig.notices.shorten(rig.token)
			if runs {
				rig.beginsTurn("turn-2")
			}
			rig.ends.taking = func() {
				rig.ends.taking = nil
				rig.savesEnd("turn-2", rig.saysItWaits("wait-2", true))
			}
			rig.passes(20 * time.Second)
			if rig.ends.taking != nil {
				t.Fatal("the daemon did not look at the waits")
			}
			rig.says("", "turn-2")
			rig.passes(time.Hour)
			rig.wantWaits(t, "after the look", "wait-2")
			rig.wantRests(t, "after the look", false, true)
			rig.wantHeard(t, "after the look", 0, 0)
		})
	}
}

func TestPodUpdateWaitsForTheOwnJobOfAnAgentThatTheLauncherRuns(t *testing.T) {
	t.Parallel()
	for name, ownJob := range map[string]bool{"it waits for its own job": true, "it waits for an event": false} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(claim.RoleImplementer), readyWorker(claim.RoleTester))
			rig.openRoundAnsweredBy(claim.RoleImplementer, claim.RoleTester)
			rig.reportsNothingRunning(claim.RoleTester)
			rig.sweepSettled()
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times before anybody knew what its agent does", len(calls))
			}

			c := rig.claimOf(claim.RoleImplementer)
			row := startTaskLaunchRow(c.Token, c.Session, c.Generation)
			wait := report.TaskWait{ID: savedWaitKey, Task: row.Task, Attempt: row.Attempt, Launch: row.Launch, Session: c.Session, Current: true}
			registry, agents := taskway.NewRegistry(), taskway.NewAgents()
			registry.Ordered(c.Token, taskway.Run{Generation: c.Generation, PodUID: podUpdatePod})
			notices := newTaskwayNotices(registry, agents, startTaskLaunches{rows: []store.SavedTaskLaunch{row}},
				&startTaskAuthority{eligible: true, textRead: true, current: []store.SavedTaskLaunch{row}}, givesWork,
				func(context.Context, notify.Message) error { return nil }, idleAgents{
					connection: func(claim.Token) (uint64, bool) { return 1, true },
					ends:       rig.st,
					snapshot: func(context.Context, string) (dispatch.WorkflowSnapshot, error) {
						return dispatch.WorkflowSnapshot{People: &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &wait}}}}, nil
					},
				}, "LEGION", rig.clock.Now, quietLogger())
			_, err := rig.st.SaveTurnEnd(rig.ctx, c.Token, shimwire.LauncherTurnEnded{Generation: c.Generation, Session: c.Session,
				End: shimwire.LauncherTurnEnd{Turn: "turn-1", Number: 1, Reason: launcherwire.EndReasonCompleted, Saved: []string{savedWaitKey}}}, rig.clock.Now())
			if err := errors.Join(err, rig.st.KeepTakenWait(rig.ctx, savedWaitKey, ownJob)); err != nil {
				t.Fatal(err)
			}
			agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation, Session: c.Session, Conversation: c.Session, Ended: "turn-1"})
			for range 2 {
				notices.pass(rig.ctx)
				rig.clock.advance(taskNoticePace)
			}

			rig.sweepSettled()
			if !ownJob {
				rig.awaitReplacement(1, "while its agent rests and waits for an event")
				return
			}
			if calls := rig.replacements(); len(calls) != 0 {
				t.Fatalf("the pod was replaced %d times while its agent waited for a job in it", len(calls))
			}
			lines := heldLines(t, rig)
			wantHold(t, lines[len(lines)-1], map[claim.Role][]string{claim.RoleImplementer: {"async-job"}})
			rig.clockAt(podUpdateBound)
			rig.awaitReplacement(1, "at the bound, and the job still runs")
		})
	}
}
