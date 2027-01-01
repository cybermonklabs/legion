package daemon

import (
	"context"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/shimwire"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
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
