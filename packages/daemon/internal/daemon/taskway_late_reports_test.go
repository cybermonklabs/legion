package daemon

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func lateReport(key string) []shimwire.LauncherLateReport {
	return []shimwire.LauncherLateReport{{Key: key, Issue: "LEGION-208", Attempt: "a1", Launch: 2,
		SavedAt: time.Date(2026, 12, 31, 20, 0, 0, 0, time.UTC), Why: "Dispatch answered 502"}}
}

func TestADaemonThatWasAwayTellsTheArchitectOnceOfAReportThatWaitsLong(t *testing.T) {
	t.Parallel()
	st := taskCustodyTestStore(t)
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	notices := func() []record.Notice { return noticesOfKind(t, st.Pool(), startTaskIssue, "message-refused") }
	daemon := func() *taskwayRuns {
		runs := newTaskwayRuns()
		runs.refusals.tell = noticeKeeper(st)
		return runs
	}
	runs := daemon()
	runs.ReportsLate(token, lateReport("r1"))
	testwait.Eventually(t, "the notice about the report", func() bool { return len(notices()) == 1 })
	for _, words := range []string{"attempt a1 of LEGION-208, launch 2", "2026-12-31T20:00:00Z", "Dispatch answered 502"} {
		if reason := notices()[0].Reason; !strings.Contains(reason, words) {
			t.Errorf("the architect hears %q, want it to say %q", reason, words)
		}
	}
	runs.ReportsLate(token, lateReport("r1"))
	restarted := daemon()
	restarted.ReportsLate(token, lateReport("r1"))
	restarted.ReportsLate(token, lateReport("r2"))
	testwait.Eventually(t, "the notice about the other report", func() bool { return len(notices()) > 1 })
	if got := notices(); len(got) != 2 {
		t.Errorf("the architect hears %d notices about two reports, want one for each: %+v", len(got), got)
	}
}

func TestALateReportWarningReachesTheReplacementExecutingArchitect(t *testing.T) {
	t.Parallel()
	const source, executing = "LEGION-1", "LEGION-2"
	const oldSession, newSession = "ses-old-architect", "ses-replacement-architect"
	pool := isolatedOutboxPool(t)
	st := openOutboxStore(t, pool)
	records := record.NewStore()
	noticeTree(t, pool, records, false)

	old, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, old, source, supervise.StateReady, "ses-source-architect")
	architectClaimOn(t, old, executing, supervise.StateReady, oldSession)
	token := mustClaimToken(t, executing, claim.RoleArchitect)
	publisher := &holderPublisher{}
	clock := time.Now()
	runner := &outbox{pool: pool, records: records, dispatchProject: "LEGION", project: "legion",
		supervisor: old, notices: publisher, log: quietLogger(), now: func() time.Time { return clock },
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return clock }}
	publisher.holdBy(func() string { return runner.supervisedClaim(token).Claim.Session })

	save := noticeKeeper(st)
	saved := make(chan error, 2)
	runs := newTaskwayRuns()
	runs.log = quietLogger()
	runs.refusals.tell = func(ctx context.Context, issue, key, reason string) error {
		err := save(ctx, issue, key, reason)
		saved <- err
		return err
	}
	report := lateReport("same-report")
	report[0].Issue = source
	worker := mustClaimToken(t, executing, claim.RoleImplementer)
	runs.ReportsLate(worker, report)
	if err := testwait.Receive(t, "the warning to be committed", saved); err != nil {
		t.Fatal(err)
	}
	if oldHolder := runner.supervisedClaim(token).Claim.Session; oldHolder != oldSession || outboxRows(t, pool) != 1 {
		t.Fatalf("before replacement: holder %q and %d warnings, want %s and one", oldHolder, outboxRows(t, pool), oldSession)
	}

	restarted, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaimOn(t, restarted, source, supervise.StateReady, "ses-source-architect")
	architectClaimOn(t, restarted, executing, supervise.StateReady, newSession)
	runner.supervisor = restarted
	clock = time.Now()
	for range 2 {
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		clock = clock.Add(time.Minute)
	}
	attempts, delivered := publisher.snapshot()
	if attempts != 1 || len(delivered) != 1 || delivered[0].topic != architectTopic(t, executing) ||
		delivered[0].holder != newSession || delivered[0].key == "" || outboxRows(t, pool) != 0 {
		t.Fatalf("published %d times, delivered %+v, %d rows left. Want one keyed warning to %s on %s",
			attempts, delivered, outboxRows(t, pool), newSession, architectTopic(t, executing))
	}
}

func TestTheNoticeOfALateReportWaitsUntilTheDaemonHasStarted(t *testing.T) {
	t.Parallel()
	synctest.Test(t, func(t *testing.T) {
		runs := newTaskwayRuns()
		runs.log = quietLogger()
		runs.ReportsLate(mustClaimToken(t, startTaskIssue, claim.RoleImplementer), lateReport("r1"))
		synctest.Wait()
		told := make(chan string, 2)
		runs.refusals.mu.Lock()
		runs.refusals.tell = func(_ context.Context, _, key, _ string) error { told <- key; return nil }
		runs.refusals.mu.Unlock()
		if key := <-told; key != "unanswered/r1" {
			t.Errorf("the architect hears of %q, want the report r1", key)
		}
		synctest.Wait()
		if len(told) != 0 {
			t.Error("the architect hears twice of one report")
		}
	})
}
