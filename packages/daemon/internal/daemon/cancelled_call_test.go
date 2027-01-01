package daemon

import (
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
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
