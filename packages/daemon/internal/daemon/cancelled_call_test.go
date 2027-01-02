package daemon

import (
	"bytes"
	"context"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func cancelledEnd(turn string, call shimwire.LauncherOverdueCall) shimwire.LauncherTurnEnded {
	ended := turnEnd(8, "ses-8", turn, 1)
	ended.End.Reason, ended.End.Overdue = "interrupted", &call
	return ended
}

func cancelledRuns(t *testing.T, st *store.Store, tokens ...claim.Token) *taskwayRuns {
	t.Helper()
	runs, registry := newTaskwayRuns(), taskway.NewRegistry()
	for _, token := range tokens {
		registry.Ordered(token, taskway.Run{Generation: 8, PodUID: "pod-8"})
	}
	runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, &endRecorder{}, time.Now, quietLogger())
	if st != nil {
		runs.tellsCancelledCalls((&workflowRuntime{life: t.Context(), log: quietLogger()}).cancelledCalls(st))
	}
	return runs
}

func TestTheArchitectHearsOnceOfEachCancelledCallOfAWorkerAndNobodyElseDoes(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	issue := noticeTree(t, st.Pool(), record.NewStore(), false).Key
	worker, architect := mustClaimToken(t, issue, claim.RoleImplementer), mustClaimToken(t, issue, claim.RoleArchitect)
	controller := claim.ControllerToken("legion")
	since := time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC)
	tool := shimwire.LauncherOverdueCall{Name: "Bash", Since: since, LimitSeconds: 3600}
	model := shimwire.LauncherOverdueCall{Name: shimwire.LauncherModelCall, Since: since, LimitSeconds: 7200}
	for range 2 {
		runs := cancelledRuns(t, st, worker, architect, controller)
		for _, told := range []struct {
			token claim.Token
			ended shimwire.LauncherTurnEnded
		}{
			{worker, cancelledEnd("turn-1", tool)}, {worker, cancelledEnd("turn-1", tool)}, {worker, cancelledEnd("turn-2", model)},
			{worker, turnEnd(8, "ses-8", "turn-3", 3)}, {architect, cancelledEnd("turn-4", tool)}, {controller, cancelledEnd("turn-5", tool)},
		} {
			if err := runs.TurnEnded(t.Context(), told.token, "pod-8", told.ended); err != nil {
				t.Fatalf("the end of %s of %s = %v, want it answered", told.ended.End.Turn, told.token, err)
			}
		}
	}
	notices := noticesOfKind(t, st.Pool(), issue, record.MessageRefusedNotice)
	if len(notices) != 2 {
		t.Fatalf("the architect has %d notices, want one for each of the two calls: %+v", len(notices), notices)
	}
	said := notices[0].Reason + "\n" + notices[1].Reason
	for _, part := range []string{"implementer", string(worker), "a call of its tool Bash", "a call of its model", "2027-01-01T02:00:00Z", "within 1h0m0s", "within 2h0m0s"} {
		if !strings.Contains(said, part) {
			t.Errorf("the architect hears %q, want it to say %q", said, part)
		}
	}
	for _, notice := range notices {
		if notice.Role != claim.RoleArchitect {
			t.Errorf("the notice is for %q, want the architect", notice.Role)
		}
	}
	var rows int
	if err := st.Pool().QueryRow(t.Context(), `select count(*) from outbox`).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != len(notices) {
		t.Errorf("%d rows wait in the outbox, want the %d notices alone", rows, len(notices))
	}

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, issue, supervise.StateWorking)
	architectClaim(t, sup, "LEGION-2", supervise.StateWorking)
	publisher := &everyTopicPublisher{holderPublisher: &holderPublisher{}}
	const current = "ses-replacement-architect"
	publisher.holdBy(func() string { return current })
	runner := &outbox{log: quietLogger(), pool: st.Pool(), dispatchProject: "LEGION", records: record.NewStore(),
		notices: publisher, supervisor: sup, project: "legion", now: time.Now,
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatalf("deliver the retained worker notices: %v", err)
	}
	_, delivered := publisher.snapshot()
	if len(delivered) != 2 {
		t.Fatalf("the replacement architect received %d notices, want exactly two", len(delivered))
	}
	for _, notice := range delivered {
		if notice.holder != current || notice.topic != architectTopic(t, issue) {
			t.Errorf("notice delivered to %q on %q, want %s on the team's architect role", notice.holder, notice.topic, current)
		}
	}
	if other := publisher.triedOutside(t, issue); len(other) != 0 {
		t.Errorf("the daemon also tried to send the notices to %v", other)
	}
}

func TestOnlyTheNoticeOfACancelledCallHasItsArgumentsAndTheProcesses(t *testing.T) {
	t.Parallel()
	began := time.Date(2027, 1, 1, 2, 0, 0, 0, time.UTC)
	tree := []shimwire.LauncherProcess{
		{PID: 40, Parent: 1, Command: "claude --verbose", Since: began, State: "S", CPUMillis: 61500},
		{PID: 41, Parent: 40, Command: "psql postgres://user:hunter2@db/legion", Since: began.Add(time.Minute), State: "D", CPUMillis: 30, Call: "toolu_1"},
	}
	for name, tc := range map[string]struct {
		evidence *shimwire.LauncherOverdueEvidence
		want     []string
		without  []string
	}{
		"the arguments and the processes": {
			evidence: &shimwire.LauncherOverdueEvidence{Arguments: `command="make deploy"`, Processes: tree, More: 2},
			want: []string{
				"The arguments of the call: command=\"make deploy\"",
				"- process 40 (parent 1): claude --verbose; started 2027-01-01T02:00:00Z, state S, processor time 1m1.5s\n",
				"- process 41 (parent 40): psql postgres://", "started 2027-01-01T02:01:00Z, state D, processor time 30ms, tool call toolu_1\n",
				"- and 2 more",
			},
			without: []string{"hunter2"},
		},
		"processes that the launcher could not read": {
			evidence: &shimwire.LauncherOverdueEvidence{Unread: "no process has the number 40"},
			want:     []string{"The launcher did not read the processes of the agent: no process has the number 40"},
			without:  []string{"The arguments", "- process"},
		},
		"a launcher of an earlier release": {without: []string{"The arguments", "processes"}},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			st := taskCustodyTestStore(t)
			issue := noticeTree(t, st.Pool(), record.NewStore(), false).Key
			worker := mustClaimToken(t, issue, claim.RoleImplementer)
			logged := &bytes.Buffer{}
			log := slog.New(slog.NewTextHandler(logged, &slog.HandlerOptions{Level: slog.LevelDebug}))
			runs, registry := newTaskwayRuns(), taskway.NewRegistry()
			registry.Ordered(worker, taskway.Run{Generation: 8, PodUID: "pod-8"})
			runs.serve(taskway.NewAgents(), registry, func(claim.Token, supervise.Event) bool { return true }, &endRecorder{}, time.Now, log)
			runs.tellsCancelledCalls((&workflowRuntime{life: t.Context(), log: log}).cancelledCalls(st))
			ended := cancelledEnd("turn-1", shimwire.LauncherOverdueCall{Name: "Bash", Since: began, LimitSeconds: 3600})
			ended.Evidence = tc.evidence
			if err := runs.TurnEnded(t.Context(), worker, "pod-8", ended); err != nil {
				t.Fatal(err)
			}
			notices := noticesOfKind(t, st.Pool(), issue, record.MessageRefusedNotice)
			if len(notices) != 1 {
				t.Fatalf("the architect has the notices %+v, want one", notices)
			}
			said := notices[0].Reason + "\n"
			for _, want := range append(tc.want, "a call of its tool Bash", "you need not do anything.") {
				if !strings.Contains(said, want) {
					t.Errorf("the architect hears %q, want it to say %q", said, want)
				}
			}
			for _, without := range tc.without {
				if strings.Contains(said, without) {
					t.Errorf("the architect hears %q, want it not to say %q", said, without)
				}
			}
			for _, secret := range []string{"make deploy", "psql", "--verbose"} {
				if strings.Contains(logged.String(), secret) {
					t.Errorf("the log says %q of the processes: %s", secret, logged)
				}
			}
			if !strings.Contains(logged.String(), "turn-1") {
				t.Errorf("the log is %q, want the end of the turn in it: otherwise it proves nothing", logged)
			}
		})
	}
}

func TestLauncherWorkerWarningsWaitForTheExecutingTeamsArchitect(t *testing.T) {
	t.Parallel()
	const team, withoutArchitect = "LEGION-2", "LEGION-3"
	ctx := t.Context()
	st := taskCustodyTestStore(t)
	pool, records := st.Pool(), record.NewStore()
	root := noticeTree(t, pool, records, false)
	clock := time.Now().UTC()
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: team, Role: claim.RoleArchitect,
			Claim: mustClaimToken(t, team, claim.RoleArchitect), Entry: 1, EntryTask: "Lead the team's work.", EntryRaisedAt: clock})
	}); err != nil {
		t.Fatal(err)
	}
	worker := mustClaimToken(t, team, claim.RoleImplementer)
	other := mustClaimToken(t, withoutArchitect, claim.RoleTester)
	runtime := &workflowRuntime{life: ctx, log: quietLogger()}
	ended := cancelledEnd("turn-1", shimwire.LauncherOverdueCall{Name: "Bash", Since: clock.Add(-time.Hour), LimitSeconds: 3600})
	for range 2 {
		runs := cancelledRuns(t, st, worker, other)
		for _, token := range []claim.Token{worker, other} {
			if err := runs.TurnEnded(ctx, token, "pod-8", ended); err != nil {
				t.Fatal(err)
			}
		}
	}
	unsaved := shimwire.LauncherUnsaved{Since: clock.Add(-time.Minute), Error: "PostgreSQL did not answer"}
	if _, err := runtime.unsavedConversations(st).keep(ctx, team, worker, unsavedRun, unsaved); err != nil {
		t.Fatal(err)
	}
	runs := newTaskwayRuns()
	runs.refusals.tellLate = lateNoticeKeeper(st)
	runs.ReportsLate(worker, lateReport("cross-issue-report"))
	testwait.Eventually(t, "the three launcher warnings for the executing team to be queued", func() bool {
		return len(noticesOfKind(t, pool, team, record.MessageRefusedNotice)) == 3
	})
	enqueueOutbox(t, pool, records, mustOutboxRow(t, team, record.Notice{
		Kind: record.MessageRefusedNotice, Role: claim.RoleArchitect, Reason: "Dispatch refused an ordinary write.",
	}, clock))

	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, root.Key, supervise.StateWorking)
	publisher := &holderPublisher{}
	publisher.setAbsent(architectTopic(t, team))
	runner := &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
		supervisor: sup, project: "legion", now: func() time.Time { return clock }, owedDelivered: tellCoreNothing,
		corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	drain := func() {
		t.Helper()
		for range 4 {
			clock = clock.Add(2 * time.Minute)
			if err := runner.RunOnce(ctx); err != nil {
				t.Fatal(err)
			}
		}
	}
	drain()
	_, delivered := publisher.snapshot()
	var ancestorReasons []string
	for _, notice := range delivered {
		ancestorReasons = append(ancestorReasons, notice.payload.(record.Notice).Reason)
		if notice.topic != architectTopic(t, root.Key) {
			t.Errorf("notice reached %s, want only the ancestor while the team's architect is away", notice.topic)
		}
	}
	if len(ancestorReasons) != 2 || outboxRows(t, pool) != 3 {
		t.Fatalf("the ancestor received %q and %d rows wait, want the ordinary refusal and the warning from the team without an architect, with all three other warnings held",
			ancestorReasons, outboxRows(t, pool))
	}
	for _, want := range []string{"Dispatch refused an ordinary write.", "tester of " + withoutArchitect} {
		if !slices.ContainsFunc(ancestorReasons, func(reason string) bool { return strings.Contains(reason, want) }) {
			t.Errorf("the ancestor received %q, want a notice naming %q", ancestorReasons, want)
		}
	}

	const replacement = "ses-replacement"
	architectClaim(t, sup, team, supervise.StateWorking)
	publisher.setAbsent()
	publisher.holdBy(func() string { return replacement })
	drain()
	_, delivered = publisher.snapshot()
	if len(delivered) != 5 || outboxRows(t, pool) != 0 {
		t.Fatalf("after the replacement, %d notices delivered and %d still queued, want three more delivered and none queued", len(delivered), outboxRows(t, pool))
	}
	var teamReasons []string
	for _, notice := range delivered[2:] {
		if notice.topic != architectTopic(t, team) || notice.holder != replacement {
			t.Errorf("warning reached %s held by %s, want the executing team's replacement", notice.topic, notice.holder)
		}
		teamReasons = append(teamReasons, notice.payload.(record.Notice).Reason)
	}
	for _, want := range []string{"a call of its tool Bash", "PostgreSQL did not answer", "attempt a1 of LEGION-208"} {
		if !slices.ContainsFunc(teamReasons, func(reason string) bool {
			return strings.Contains(reason, want) && strings.Contains(reason, "implementer of "+team)
		}) {
			t.Errorf("the replacement received %q, want one warning naming %q and the executing team's worker", teamReasons, want)
		}
	}
}

func TestTheLauncherSendsACancelledCallAgainUntilTheNoticeIsKept(t *testing.T) {
	t.Parallel()
	worker := mustClaimToken(t, custodyTestIssue, claim.RoleImplementer)
	ended := cancelledEnd("turn-1", shimwire.LauncherOverdueCall{Name: "Bash", Since: time.Now(), LimitSeconds: 3600})
	if err := cancelledRuns(t, nil, worker).TurnEnded(t.Context(), worker, "pod-8", ended); err == nil {
		t.Error("a daemon that cannot keep the notice yet took the end, want an error, so that the launcher sends it again")
	}
}

func TestTheLimitsOfTheCallsComeFromTheConfiguration(t *testing.T) {
	t.Parallel()
	got := callLimits(config.Config{ToolCallLimit: 2 * time.Minute, WaitCallLimit: 4 * time.Minute, ModelCallLimit: 8 * time.Minute})
	if want := (shimwire.LauncherCallLimits{ToolSeconds: 120, WaitSeconds: 240, ModelSeconds: 480}); got != want {
		t.Errorf("the limits are %+v, want %+v", got, want)
	}
}
