package daemon

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/taskway"
)

func silentEnd(silent *claim.TaskLaunch) shimwire.LauncherTurnEnded {
	return shimwire.LauncherTurnEnded{ID: "end-1", Generation: startTaskGeneration, Session: startTaskSession, End: shimwire.LauncherTurnEnd{
		Turn: "turn-2", Number: 2, Reason: "completed", At: time.Date(2027, 1, 1, 0, 0, 0, 0, time.UTC), Silent: silent}}
}

func silentRuns(token claim.Token, rows ...store.SavedTaskLaunch) *taskwayRuns {
	registry := taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, &endRecorder{}, time.Now, quietLogger())
	runs.decide(startTaskLaunches{rows: rows})
	return runs
}

func TestTheArchitectHearsOnceOfAnAgentThatSaysNothingOfItsOpenTask(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	open := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	open.Issue = "OTHER-1"
	over, foreign, ended := open, open, time.Now()
	over.Attempt, over.BindingID, over.EndedAt = "attempt-over", "binding-over", &ended
	foreign.Attempt, foreign.BindingID, foreign.Session = "attempt-foreign", "binding-foreign", "ses-7"
	before := open
	before.Attempt, before.BindingID, before.ProcessGeneration = "attempt-before", "binding-before", startTaskGeneration-1
	for name, tc := range map[string]struct {
		silent *claim.TaskLaunch
		tells  bool
	}{
		"its started task":                   {&claim.TaskLaunch{Issue: startTaskIssue, Attempt: startTaskAttempt, Launch: 1}, true},
		"a task that it did not start":       {&claim.TaskLaunch{}, true},
		"another launch of its started task": {&claim.TaskLaunch{Issue: startTaskIssue, Attempt: startTaskAttempt, Launch: 2}, false},
		"a task that an earlier run left":    {&claim.TaskLaunch{Issue: startTaskIssue, Attempt: before.Attempt, Launch: 1}, true},
		"a launch that is over":              {&claim.TaskLaunch{Issue: startTaskIssue, Attempt: over.Attempt, Launch: 1}, false},
		"a launch of another session":        {&claim.TaskLaunch{Issue: startTaskIssue, Attempt: foreign.Attempt, Launch: 1}, false},
		"no task":                            {nil, false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := taskCustodyTestStore(t)
			for range 2 {
				runs := silentRuns(token, open, over, foreign, before)
				runs.refusals.tell = noticeKeeper(st)
				if err := runs.TurnEnded(t.Context(), token, "pod-8", silentEnd(tc.silent)); err != nil {
					t.Fatal(err)
				}
			}
			notices := noticesOfKind(t, st.Pool(), startTaskIssue, "message-refused")
			if !tc.tells {
				if len(notices) != 0 {
					t.Fatalf("the architect hears %+v, want nothing", notices)
				}
				return
			}
			if len(notices) != 1 || notices[0].Role != claim.RoleArchitect {
				t.Fatalf("the notices are %+v, want one for the architect", notices)
			}
			for _, words := range []string{"implementer of " + startTaskIssue, open.Issue + ", attempt " + cmp.Or(tc.silent.Attempt, startTaskAttempt), "Legion asked it", "still open"} {
				if !strings.Contains(notices[0].Reason, words) {
					t.Errorf("the architect hears %q, want it to say %q", notices[0].Reason, words)
				}
			}
		})
	}
}

func TestTheArchitectHearsOnceForEachLaunchOfASilentAgent(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	second := first
	second.Launch, second.BindingID = first.Launch+1, "binding-second"
	st := taskCustodyTestStore(t)
	for _, step := range []struct {
		launch uint64
		turn   string
		hears  int
	}{{first.Launch, "turn-1", 1}, {first.Launch, "turn-2", 1}, {second.Launch, "turn-3", 2}, {second.Launch, "turn-4", 2}} {
		runs := silentRuns(token, first, second)
		runs.refusals.tell = noticeKeeper(st)
		ended := silentEnd(&claim.TaskLaunch{Issue: startTaskIssue, Attempt: first.Attempt, Launch: step.launch})
		ended.End.Turn = step.turn
		if err := runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
			t.Fatal(err)
		}
		if got := len(noticesOfKind(t, st.Pool(), startTaskIssue, "message-refused")); got != step.hears {
			t.Errorf("after %s about launch %d the architect has %d notices, want %d", step.turn, step.launch, got, step.hears)
		}
	}
}

func TestTheLauncherKeepsTheEndOfASilentTurnUntilTheArchitectHasHeard(t *testing.T) {
	t.Parallel()
	away := errors.New("the store did not answer")
	for name, tc := range map[string]struct {
		breaks func(*taskwayRuns)
		want   error
	}{
		"the notice is not saved": {func(runs *taskwayRuns) {
			runs.refusals.tell = func(context.Context, string, string, string) error { return away }
		}, away},
		"its launches cannot be read":    {func(runs *taskwayRuns) { runs.launches = startTaskLaunches{err: away} }, away},
		"the daemon is not complete yet": {func(runs *taskwayRuns) { runs.launches = nil }, errTurnEndsUnwired},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			token, told := mustClaimToken(t, startTaskIssue, claim.RoleImplementer), 0
			runs := silentRuns(token, startTaskLaunchRow(token, startTaskSession, startTaskGeneration))
			launches := runs.launches
			tell := func(context.Context, string, string, string) error { told++; return nil }
			runs.refusals.tell = tell
			tc.breaks(runs)
			if err := runs.TurnEnded(t.Context(), token, "pod-8", silentEnd(&claim.TaskLaunch{})); !errors.Is(err, tc.want) {
				t.Fatalf("the daemon answered %v, want the error, so that the launcher sends the end again", err)
			}
			runs.launches, runs.refusals.tell = launches, tell
			if err := runs.TurnEnded(t.Context(), token, "pod-8", silentEnd(&claim.TaskLaunch{})); err != nil || told != 1 {
				t.Fatalf("the end that came again was answered %v with %d notices, want one and no error", err, told)
			}
		})
	}
}
