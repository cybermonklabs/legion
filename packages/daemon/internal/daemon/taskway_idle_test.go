package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/launcherwire"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func (r *taskNoticeRig) says(turn, ended string) {
	r.notices.agents.Took(r.token, taskway.AgentState{Connection: 1, Generation: r.generation,
		Session: startTaskSession, Conversation: startTaskSession, Turn: turn, Ended: ended})
}

func (r *taskNoticeRig) beginsTurn(turn string) {
	state, _ := r.notices.agents.State(r.token)
	r.says(turn, state.Ended)
}

func (r *taskNoticeRig) savesEnd(turn string, change func(*shimwire.LauncherTurnEnd)) {
	end := shimwire.LauncherTurnEnd{Turn: turn, Number: uint64(len(r.ends.ends())) + 1, Reason: launcherwire.EndReasonCompleted}
	if change != nil {
		change(&end)
	}
	_, _ = r.ends.SaveTurnEnd(context.Background(), r.token, shimwire.LauncherTurnEnded{Generation: r.generation, Session: startTaskSession, End: end}, r.at)
	r.notices.shorten(r.token)
}

func (r *taskNoticeRig) endsTurn(turn string, change func(*shimwire.LauncherTurnEnd)) {
	r.says("", turn)
	r.savesEnd(turn, change)
}

func (r *taskNoticeRig) kinds(t *testing.T) (kinds []string) {
	t.Helper()
	for _, message := range r.sent {
		var payload taskWaitingNotice
		if err := json.Unmarshal([]byte(message.Payload), &payload); err != nil {
			t.Fatalf("the payload %q: %v", message.Payload, err)
		}
		kinds = append(kinds, payload.Kind)
	}
	return kinds
}

func (r *taskNoticeRig) wantHeard(t *testing.T, when string, agent, architect int) {
	t.Helper()
	if len(r.sent) != agent || len(r.architect) != architect {
		t.Fatalf("%s: the agent got %d messages and its architect %d, want %d and %d\nthe agent: %+v\nthe architect: %q",
			when, len(r.sent), len(r.architect), agent, architect, r.sent, r.architect)
	}
}

func newAskedRig(t *testing.T) *taskNoticeRig {
	t.Helper()
	rig := newNoticeRigOf(t)
	rig.authority.textRead = true
	return rig
}

func TestAnIdleAgentWithATaskIsAskedOnceAndThenItsArchitectHearsOnce(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.beginsTurn("turn-1")
	rig.passes(time.Hour)
	rig.wantHeard(t, "in its first turn", 0, 0)
	rig.endsTurn("turn-1", nil)
	rig.passes(idleBeforeQuestion)
	rig.wantHeard(t, "before half a minute without a turn", 0, 0)
	rig.passes(time.Hour)
	rig.wantHeard(t, "an hour after its turn", 1, 0)

	asked := rig.sent[0]
	if asked.Target != startTaskSession || !asked.LiveOnly || rig.kinds(t)[0] != "report-missing" {
		t.Errorf("the question is %+v, want the kind report-missing for the live session %s", asked, startTaskSession)
	}
	for _, said := range []string{startTaskIssue, "build", startTaskAttempt, "`dispatch start-task`", "report", "wait"} {
		if !strings.Contains(asked.Text, said) {
			t.Errorf("the question does not name %q:\n%s", said, asked.Text)
		}
	}

	rig.beginsTurn("turn-2")
	rig.passes(time.Hour)
	rig.wantHeard(t, "in the turn of the question", 1, 0)
	rig.endsTurn("turn-2", nil)
	rig.passes(time.Hour)
	rig.wantHeard(t, "idle again", 1, 1)
	for key, reason := range rig.architect {
		if !strings.Contains(reason, "implementer of "+startTaskIssue) || !strings.Contains(reason, "build") || !strings.Contains(reason, startTaskAttempt) {
			t.Errorf("the notice %s names no agent and no task:\n%s", key, reason)
		}
	}
	for _, turn := range []string{"turn-3", "turn-4"} {
		rig.beginsTurn(turn)
		rig.pass()
		rig.endsTurn(turn, nil)
		rig.passes(time.Hour)
	}
	rig.wantHeard(t, "after two more turns", 1, 1)
}

func reportWith(status string) func(*taskNoticeRig) {
	return func(rig *taskNoticeRig) {
		rig.board.Attempts[0].Report = &report.Receipt{ID: "report-1", Issue: startTaskIssue, Run: startTaskAttempt, Launch: 1,
			Session: startTaskSession, Status: status}
	}
}

func TestAnIdleAgentIsNotAskedWhileItOwesNoReport(t *testing.T) {
	t.Parallel()
	ends := func(reason launcherwire.EndReason) func(*taskNoticeRig) {
		return func(rig *taskNoticeRig) {
			rig.endsTurn("turn-1", func(end *shimwire.LauncherTurnEnd) { end.Reason = reason })
		}
	}
	next := func(rig *taskNoticeRig) { rig.endsTurn("turn-2", nil) }
	for name, tc := range map[string]struct{ before, after func(*taskNoticeRig) }{
		"its turn runs": {func(rig *taskNoticeRig) { rig.endsTurn("turn-1", nil); rig.beginsTurn("turn-2") }, next},
		"the end of its turn waits for the answer to a report": {
			func(rig *taskNoticeRig) { rig.endsTurn("turn-1", nil); rig.says("", "turn-2") },
			func(rig *taskNoticeRig) { rig.savesEnd("turn-2", nil) },
		},
		"its report counts":         {reportWith(report.Applied), func(rig *taskNoticeRig) { reportWith(report.Returned)(rig); next(rig) }},
		"another attempt counts":    {func(rig *taskNoticeRig) { rig.board.Attempts[0].Current = false }, func(rig *taskNoticeRig) { rig.board.Attempts[0].Current = true; next(rig) }},
		"another team has it":       {func(rig *taskNoticeRig) { rig.board.Attempts[0].TeamRun = "team-2" }, func(rig *taskNoticeRig) { rig.board.Attempts[0].TeamRun = "team-1"; next(rig) }},
		"another launch counts":     {func(rig *taskNoticeRig) { rig.board.Attempts[0].Launches[0].Number = 2 }, func(rig *taskNoticeRig) { rig.board.Attempts[0].Launches[0].Number = 1; next(rig) }},
		"its launch is retired":     {func(rig *taskNoticeRig) { rig.board.Attempts[0].Launches[0].Retired = true }, func(rig *taskNoticeRig) { rig.board.Attempts[0].Launches[0].Retired = false; next(rig) }},
		"a person stopped its turn": {ends(launcherwire.EndReasonStopped), next},
		"its model failed":          {ends(launcherwire.EndReasonFailed), next},
		"it declared a wait": {
			func(rig *taskNoticeRig) { rig.declares(func(*report.TaskWait) {}) },
			func(rig *taskNoticeRig) { rig.board.People.Waits[0].TaskWait.Current = false },
		},
		"Dispatch refuses its launch": {
			func(rig *taskNoticeRig) {
				rig.authority.err = &dispatch.Error{Status: http.StatusConflict, Code: "RUN_REPORT_CONFLICT"}
			},
			func(rig *taskNoticeRig) { rig.authority.err = nil },
		},
		"Dispatch does not answer about its report": {
			func(rig *taskNoticeRig) { rig.unread = errors.New("connection refused") },
			func(rig *taskNoticeRig) { rig.unread = nil },
		},
		"its launcher is away": {func(rig *taskNoticeRig) { rig.away = true }, func(rig *taskNoticeRig) { rig.away = false }},
		"its launcher has said nothing on its new connection": {
			func(rig *taskNoticeRig) {
				rig.notices.idle.connection = func(claim.Token) (uint64, bool) { return 2, true }
			},
			func(rig *taskNoticeRig) {
				rig.notices.idle.connection = func(claim.Token) (uint64, bool) { return 1, true }
			},
		},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			tc.before(rig)
			if state, _ := rig.notices.agents.State(rig.token); state.Ended == "" {
				rig.endsTurn("turn-1", nil)
			}
			rig.passes(time.Hour)
			rig.wantHeard(t, "while it owes no report", 0, 0)
			tc.after(rig)
			rig.passes(10 * time.Minute)
			rig.wantHeard(t, "when it owes one", 1, 0)
		})
	}
}

func TestTheArchitectHearsOfAnIdleAgentAgainAfterItsNextLaunch(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	for _, turn := range []string{"turn-1", "turn-2"} {
		rig.endsTurn(turn, nil)
		rig.passes(time.Hour)
	}
	rig.wantHeard(t, "in the first launch", 1, 1)

	first := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
	second := first
	second.Launch, second.BindingID, first.EndedAt = 2, "binding-2", &rig.at
	rig.authority.current = []store.SavedTaskLaunch{second}
	rig.board.Attempts[0].Launches = append(rig.board.Attempts[0].Launches, dispatch.WorkflowLaunch{Number: 2, Session: startTaskSession})
	rig.newDaemon(startTaskLaunches{rows: []store.SavedTaskLaunch{first, second}}, givesWork)
	for _, turn := range []string{"turn-3", "turn-4"} {
		rig.endsTurn(turn, nil)
		rig.passes(time.Hour)
	}
	rig.wantHeard(t, "in the second launch of the attempt", 1, 2)
}

func TestAPausedProjectAsksForNoReportUntilItGoesOn(t *testing.T) {
	t.Parallel()
	held := taskWorkPaused
	rig := newTaskNoticeRig(t, func(context.Context, string) (taskWorkHold, error) { return held, nil }, nil)
	rig.authority.textRead = true
	rig.endsTurn("turn-1", nil)
	rig.passes(time.Hour)
	rig.wantHeard(t, "in the pause", 0, 0)
	held = taskWorkFree
	rig.passes(time.Minute)
	rig.wantHeard(t, "after the pause", 1, 0)
}

func (r *taskNoticeRig) declares(change func(*report.TaskWait)) {
	wait := &report.TaskWait{ID: "wait-1", Task: "build", Attempt: startTaskAttempt, Launch: 1, Session: startTaskSession, Current: true}
	change(wait)
	r.board.People.Waits = []dispatch.WorkflowWait{{TaskWait: wait}}
}

func (r *taskNoticeRig) waitsForAPerson() {
	link := "dispatch://" + startTaskIssue + "/ask/ask-1"
	r.board.People = &dispatch.WorkflowPeople{
		Asks: []dispatch.WorkflowAsk{{ID: "ask-1", Link: link, State: "open", WaitingOn: "human", Revision: 3}},
		Waits: []dispatch.WorkflowWait{{ID: "wait-1", AskID: "ask-1", AskRevision: 3, Link: link, Current: true,
			Declared: &dispatch.WorkflowPeopleSource{EventID: 6, Actor: dispatch.Actor{Kind: "session", ID: startTaskSession}}}},
	}
}

func TestAWaitOfAnotherLaunchDoesNotKeepAnIdleAgentFromTheQuestion(t *testing.T) {
	t.Parallel()
	ended := time.Date(2026, 12, 29, 9, 30, 0, 0, time.UTC)
	for name, waits := range map[string]func(*taskNoticeRig){
		"it ended":                          func(rig *taskNoticeRig) { rig.declares(func(w *report.TaskWait) { w.EndedAt = &ended }) },
		"of another attempt":                func(rig *taskNoticeRig) { rig.declares(func(w *report.TaskWait) { w.Attempt = "attempt-0" }) },
		"of another launch":                 func(rig *taskNoticeRig) { rig.declares(func(w *report.TaskWait) { w.Launch = 2 }) },
		"of another session":                func(rig *taskNoticeRig) { rig.declares(func(w *report.TaskWait) { w.Session = "ses-7" }) },
		"of the architect for a person":     (*taskNoticeRig).waitsForAPerson,
		"nobody declared one (the control)": func(*taskNoticeRig) {},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newAskedRig(t)
			waits(rig)
			rig.endsTurn("turn-1", nil)
			rig.passes(time.Minute)
			rig.wantHeard(t, "a minute after its turn", 1, 0)
		})
	}
}

func TestAnArchitectThatWaitsForAPersonIsNotAsked(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.token = mustClaimToken(t, startTaskIssue, claim.RoleArchitect)
	rig.newDaemon(rig.notices.launches, givesWork)
	rig.waitsForAPerson()
	rig.endsTurn("turn-1", nil)
	rig.passes(time.Hour)
	rig.wantHeard(t, "while the person has not answered", 0, 0)
	rig.board.People.Waits[0].Answered = &dispatch.WorkflowPeopleSource{EventID: 7}
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "after the answer", 1, 0)
}

func TestDispatchIsAskedSeldomAboutAnAgentThatWaits(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.declares(func(*report.TaskWait) {})
	rig.endsTurn("turn-1", nil)
	rig.passes(time.Hour)
	asked := func() int { return rig.snapshots + rig.authority.asked }
	if rig.snapshots == 0 || asked() > 35 {
		t.Errorf("Dispatch was asked %d times in an hour about an agent that waits, %d of them for its issue, want at most 35 and at least one", asked(), rig.snapshots)
	}
	reportWith(report.Applied)(rig)
	rig.passes(10 * time.Minute)
	before := asked()
	rig.passes(time.Hour)
	if again := asked() - before; again != 0 {
		t.Errorf("the agent reported, and Dispatch was asked %d times more", again)
	}
}

func TestNobodyHearsAQuestionWhoseMarkTheStoreDidNotKeep(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.ends.unkept = errors.New("the commit failed")
	rig.endsTurn("turn-1", nil)
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "while the store keeps no mark", 0, 0)
	rig.ends.unkept = nil
	rig.passes(time.Minute)
	rig.wantHeard(t, "when the store keeps the mark", 1, 0)
	rig.endsTurn("turn-2", nil)
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "after its next turn", 1, 1)
}

func TestAnAgentThatIsNoLongerIdleWhenItsQuestionIsSavedHearsNothing(t *testing.T) {
	t.Parallel()
	for name, tc := range map[string]struct{ goes, back func(*taskNoticeRig) }{
		"its next turn began":    {func(rig *taskNoticeRig) { rig.beginsTurn("turn-3") }, func(rig *taskNoticeRig) { rig.endsTurn("turn-3", nil) }},
		"its launcher went away": {func(rig *taskNoticeRig) { rig.away = true }, func(rig *taskNoticeRig) { rig.away = false }},
		"its launcher has a new connection": {
			func(rig *taskNoticeRig) {
				rig.notices.idle.connection = func(claim.Token) (uint64, bool) { return 2, true }
			},
			func(rig *taskNoticeRig) {
				rig.notices.idle.connection = func(claim.Token) (uint64, bool) { return 1, true }
			},
		},
	} {
		for who, was := range map[string]int{"the agent": 0, "its architect": 1} {
			t.Run(name+", and the word was for "+who, func(t *testing.T) {
				t.Parallel()
				rig := newAskedRig(t)
				if was == 1 {
					rig.endsTurn("turn-1", nil)
					rig.passes(time.Hour)
				}
				rig.ends.asking = func() {
					rig.ends.asking = nil
					tc.goes(rig)
				}
				rig.endsTurn("turn-2", nil)
				rig.passes(10 * time.Minute)
				if rig.ends.asking != nil {
					t.Fatal("nobody asked in ten minutes, so this shows nothing")
				}
				rig.wantHeard(t, "while it is not idle", was, 0)
				tc.back(rig)
				rig.passes(10 * time.Minute)
				rig.wantHeard(t, "when it is idle again", 1, was)
			})
		}
	}
}

func TestTheQuestionIsNotLostWithTheDaemonThatAskedIt(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	again := func() {
		rig.newDaemon(rig.notices.launches, givesWork)
		rig.says("", "turn-1")
	}
	rig.sendFails = errors.New("the target session is not live")
	rig.endsTurn("turn-1", nil)
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "while Envoy does not take the question", 0, 0)
	again()
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "in the next daemon, and Envoy still takes nothing", 0, 0)
	rig.sendFails = nil
	rig.passes(10 * time.Minute)
	rig.wantHeard(t, "when Envoy takes the question", 1, 0)
	again()
	rig.passes(time.Hour)
	if len(rig.architect) != 0 {
		t.Fatalf("no turn has ended since the question, and the architect heard %q", rig.architect)
	}
	for _, sent := range rig.sent {
		if sent.IdempotencyKey == "" || sent.IdempotencyKey != rig.sent[0].IdempotencyKey {
			t.Fatalf("the questions carry the keys %q and %q, want one key, so that Envoy keeps one of them",
				rig.sent[0].IdempotencyKey, sent.IdempotencyKey)
		}
	}
}

func TestAnAgentIsAskedForEachTaskThatItHas(t *testing.T) {
	t.Parallel()
	first := startTaskLaunchRow(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), startTaskSession, startTaskGeneration)
	second := first
	second.Task, second.Attempt, second.BindingID = "test", "attempt-2", "binding-2"
	rig := newTaskNoticeRig(t, givesWork, []store.SavedTaskLaunch{first, second})
	rig.authority.current, rig.authority.textRead = []store.SavedTaskLaunch{first, second}, true
	rig.endsTurn("turn-1", nil)
	rig.passes(time.Hour)
	rig.wantHeard(t, "with two tasks", 2, 0)
	if rig.sent[0].IdempotencyKey == rig.sent[1].IdempotencyKey {
		t.Errorf("both questions carry the key %q, so Envoy drops the second", rig.sent[0].IdempotencyKey)
	}
}

func TestAnAgentThatMightStartAndDidNotReadItsTaskIsAsked(t *testing.T) {
	t.Parallel()
	rig := newNoticeRigOf(t)
	row := startTaskLaunchRow(rig.token, startTaskSession, startTaskGeneration)
	started := func(end *shimwire.LauncherTurnEnd) {
		end.Launch = &shimwire.LauncherTaskLaunch{TaskLaunch: row.TaskLaunch, BindingID: row.BindingID}
	}
	rig.pass()
	rig.beginsTurn("turn-1")
	rig.pass()
	rig.endsTurn("turn-1", started)
	rig.passes(time.Hour)
	if got := strings.Join(rig.kinds(t), " "); got != "task-waiting report-missing" {
		t.Fatalf("the agent got the messages %q, want that its task waits, and one question after its turn", got)
	}
	rig.beginsTurn("turn-2")
	rig.passes(time.Hour)
	rig.wantHeard(t, "in its next turn", 2, 0)
	rig.endsTurn("turn-2", started)
	rig.passes(time.Hour)
	rig.wantHeard(t, "after its next turn", 2, 1)
	rig.endsTurn("turn-3", nil)
	rig.passes(time.Minute)
	if kinds := rig.kinds(t); len(kinds) == 2 || kinds[2] != "task-waiting" {
		t.Errorf("its launcher began anew, so the agent has no task, and it got the messages %q", kinds)
	}
}

func TestALauncherThatNamesNoEndedTurnLosesNoQuestion(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	ends := func(turn string) {
		rig.says("", "")
		rig.savesEnd(turn, nil)
	}
	ends("turn-1")
	rig.passes(time.Hour)
	rig.wantHeard(t, "after its first turn", 1, 0)
	rig.says("turn-2", "")
	rig.pass()
	ends("turn-2")
	rig.passes(time.Hour)
	rig.wantHeard(t, "after its second turn", 1, 1)
}

func TestAShortTurnBetweenTwoLooksEndsTheWaitForAQuestion(t *testing.T) {
	t.Parallel()
	rig := newAskedRig(t)
	rig.endsTurn("turn-1", nil)
	rig.passes(20 * time.Second)
	rig.beginsTurn("turn-2")
	rig.endsTurn("turn-2", nil)
	rig.passes(20 * time.Second)
	rig.wantHeard(t, "20 seconds after its last turn", 0, 0)
	rig.passes(20 * time.Second)
	rig.wantHeard(t, "40 seconds after its last turn", 1, 0)
}
