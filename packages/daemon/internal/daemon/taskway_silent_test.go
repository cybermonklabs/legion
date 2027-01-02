package daemon

import (
	"cmp"
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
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

func TestAReplayedSilentTurnTellsOnlyTheExecutingTeamsArchitect(t *testing.T) {
	t.Parallel()
	const executing, source = "LEGION-1", "LEGION-2"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	records := record.NewStore()
	putOutboxIssue(t, st.Pool(), records, record.Issue{
		Key: executing, Tree: executing, Project: "LEGION", Phase: phase.Implementing, Status: "in_progress", Generation: 1,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "Executing team",
	})
	putOutboxIssue(t, st.Pool(), records, record.Issue{
		Key: source, Tree: source, Project: "LEGION", Phase: phase.Implementing, Status: "backlog", Generation: 1,
		Repo: "acme/widgets", GitHubRepo: "acme/widgets", DefaultBranch: "main", Title: "Stopped source team",
	})
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, sup, executing, supervise.StateIdle, "ses-current-architect")
	architectClaimOn(t, sup, source, supervise.StateQueued, "")
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, source))
	at := silentEnd(nil).End.At
	now := func() time.Time { return at }
	lane := &outbox{pool: st.Pool(), records: records, project: "legion", dispatchProject: "LEGION", supervisor: sup,
		notices: publisher, log: quietLogger(), now: now, coreNow: now, owedDelivered: tellCoreNothing, corePoint: refuseCorePoint}
	token := mustClaimToken(t, executing, claim.RoleImplementer)
	if _, err := st.PutClaim(ctx, supervise.Claim{
		Token: token, Project: "legion", Issue: executing, Tree: executing, Role: claim.RoleImplementer,
		Generation: startTaskGeneration, Session: startTaskSession, State: supervise.StateIdle,
	}); err != nil {
		t.Fatal(err)
	}
	launch := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	launch.Issue = source
	send := func(ended shimwire.LauncherTurnEnded) {
		t.Helper()
		runs := newTaskwayRuns()
		registry := taskway.NewRegistry()
		registry.Ordered(token, taskway.Run{Generation: startTaskGeneration, PodUID: "pod-8"})
		runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, st, now, quietLogger())
		runs.decide(startTaskLaunches{rows: []store.SavedTaskLaunch{launch}})
		runs.refusals.tell = func(ctx context.Context, issue, key, reason string) error {
			return api.KeepReportNotice(ctx, st.Pool(), records, issue, key, reason, "", now())
		}
		if err := runs.TurnEnded(ctx, token, "pod-8", ended); err != nil {
			t.Fatal(err)
		}
	}
	first := turnEnd(startTaskGeneration, startTaskSession, "turn-1", 1)
	send(first)
	if got := noticesOfKind(t, st.Pool(), executing, "message-refused"); len(got) != 0 {
		t.Fatalf("the first turn gave the architect %+v, want no notice before the worker is asked", got)
	}
	prompted := silentEnd(&launch.TaskLaunch)
	send(prompted)
	send(prompted)
	third := turnEnd(startTaskGeneration, startTaskSession, "turn-3", 3)
	third.End.Silent = &launch.TaskLaunch
	send(third)
	if got := noticesOfKind(t, st.Pool(), source, "message-refused"); len(got) != 0 {
		t.Fatalf("the stopped source team received %+v, want no notice", got)
	}
	if got := noticesOfKind(t, st.Pool(), executing, "message-refused"); len(got) != 1 {
		t.Fatalf("after the prompted turn, its replay and a third turn, the executing team received %+v, want one notice", got)
	}
	var ends int
	if err := st.Pool().QueryRow(ctx, `select count(*) from taskway_turn_ends where session = $1`, startTaskSession).Scan(&ends); err != nil || ends != 3 {
		t.Fatalf("saved %d turn ends, %v, want three with the replay counted once", ends, err)
	}
	row := claimedRow(t, lane, noticeRowID(t, st.Pool()))
	if err := lane.execute(ctx, row); err != nil {
		t.Fatal(err)
	}
	tries, heard := publisher.snapshot()
	topic := architectTopic(t, executing)
	if tries != 1 || len(heard) != 1 || heard[0].topic != topic || heard[0].key == "" {
		t.Fatalf("published %d times, delivered %+v, want one keyed notice only at %s", tries, heard, topic)
	}
	notice, ok := heard[0].payload.(record.Notice)
	if !ok || notice.Kind != "message-refused" || !strings.Contains(notice.Reason, source) {
		t.Fatalf("the architect received %+v, want a silence notice about the task from %s", heard[0].payload, source)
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

func controllerWordsTo(t *testing.T, st *store.Store, issue string) []record.ControllerNotice {
	t.Helper()
	rows, err := st.Pool().Query(t.Context(), `select payload from outbox where issue = $1 and kind = $2 order by id`, issue, string(record.OutboxKindControllerNotice))
	if err != nil {
		t.Fatal(err)
	}
	notices, err := pgx.CollectRows(rows, pgx.RowTo[record.ControllerNotice])
	if err != nil {
		t.Fatal(err)
	}
	return notices
}

func TestTheControllerHearsOnceForEachLaunchThatAnArchitectLeavesOpenWithoutAWord(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleArchitect)
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	second := first
	second.Launch, second.BindingID = first.Launch+1, "binding-second"
	st := taskCustodyTestStore(t)
	for _, step := range []struct {
		silent *claim.TaskLaunch
		turn   string
		hears  int
	}{{nil, "turn-1", 0}, {&first.TaskLaunch, "turn-2", 1}, {&first.TaskLaunch, "turn-2", 1}, {&first.TaskLaunch, "turn-3", 1}, {&second.TaskLaunch, "turn-4", 2}, {&first.TaskLaunch, "turn-5", 2}} {
		runs := silentRuns(token, first, second)
		runs.refusals.tell, runs.refusals.tellController = noticeKeeper(st), controllerNoticeKeeper(st)
		ended := silentEnd(step.silent)
		ended.End.Turn = step.turn
		if err := runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
			t.Fatal(err)
		}
		if got := len(controllerWordsTo(t, st, startTaskIssue)); got != step.hears {
			t.Fatalf("after %s about %+v the controller has %d notices, want %d", step.turn, step.silent, got, step.hears)
		}
	}
	if notices := noticesOfKind(t, st.Pool(), startTaskIssue, "message-refused"); len(notices) != 0 {
		t.Errorf("the silent architect hears %+v of itself, want nothing", notices)
	}
	notice := controllerWordsTo(t, st, startTaskIssue)[0]
	for _, words := range []string{"The architect of " + startTaskIssue, "its own task " + first.Task, "attempt " + first.Attempt + ", launch 1", "Legion asked it once",
		"`dispatch api --path /api/v2/issues/" + startTaskIssue + "/workflow`", "do nothing. Else start the architect",
		record.ControllerOrder("new-conversation", token)} {
		if notice.Role != claim.RoleArchitect || !strings.Contains(notice.Reason, words) {
			t.Errorf("the controller hears %+v, want it about the architect with %q", notice, words)
		}
	}
}

func TestTheLauncherKeepsTheEndOfASilentTurnUntilTheControllerCanHear(t *testing.T) {
	t.Parallel()
	token, told := mustClaimToken(t, startTaskIssue, claim.RoleArchitect), 0
	row := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	runs := silentRuns(token, row)
	away := errors.New("the store did not answer")
	for name, tell := range map[string]func(context.Context, string, string, string) error{
		"the daemon is not complete yet": nil,
		"the notice is not saved":        func(context.Context, string, string, string) error { return away },
	} {
		runs.refusals.tellController = tell
		if err := runs.TurnEnded(t.Context(), token, "pod-8", silentEnd(&row.TaskLaunch)); err == nil || tell != nil && !errors.Is(err, away) {
			t.Errorf("%s: the daemon answered %v, want the error, so that the launcher sends the end again", name, err)
		}
	}
	runs.refusals.tellController = func(context.Context, string, string, string) error { told++; return nil }
	if err := runs.TurnEnded(t.Context(), token, "pod-8", silentEnd(&row.TaskLaunch)); err != nil || told != 1 {
		t.Errorf("the end that came again was answered %v with %d notices, want one and no error", err, told)
	}
}
