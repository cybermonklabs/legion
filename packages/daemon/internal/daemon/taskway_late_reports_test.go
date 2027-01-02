package daemon

import (
	"context"
	"errors"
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
	keep := lateNoticeKeeper(st)
	type save struct {
		key string
		err error
	}
	start := func(loseFirstReply bool) (*taskwayRuns, <-chan save) {
		saved := make(chan save, 4)
		runs := newTaskwayRuns()
		runs.log = quietLogger()
		runs.refusals.tellLate = func(ctx context.Context, issue, key, reason string, worker claim.Token) error {
			err := keep(ctx, issue, key, reason, worker)
			saved <- save{key, err}
			if loseFirstReply {
				loseFirstReply = false
				return errors.New("the reply to the committed notice was lost")
			}
			return err
		}
		return runs, saved
	}
	wantSaved := func(saved <-chan save) string {
		t.Helper()
		got := testwait.Receive(t, "the notice write to finish", saved)
		if got.err != nil {
			t.Fatalf("save %s: %v", got.key, got.err)
		}
		return got.key
	}
	runs, first := start(true)
	runs.ReportsLate(token, lateReport("r1"))
	if key := wantSaved(first); key != "unanswered/r1" {
		t.Fatalf("the first save used %q, want unanswered/r1", key)
	}
	runs.ReportsLate(token, lateReport("r1"))
	restarted, again := start(false)
	restarted.ReportsLate(token, lateReport("r1"))
	restarted.ReportsLate(token, lateReport("r2"))
	keys := map[string]bool{wantSaved(again): true, wantSaved(again): true}
	if !keys["unanswered/r1"] || !keys["unanswered/r2"] || wantSaved(first) != "unanswered/r1" {
		t.Fatalf("the restarted daemon saved %v, want one retry and one new warning", keys)
	}
	got := notices()
	if len(got) != 2 {
		t.Fatalf("the outbox contains %d notices for two distinct reports, want two: %+v", len(got), got)
	}
	for _, notice := range got {
		if notice.Role != claim.RoleArchitect {
			t.Errorf("the notice is for %q, want the architect", notice.Role)
		}
		for _, words := range []string{"attempt a1 of LEGION-208, launch 2", "2026-12-31T20:00:00Z", "Dispatch answered 502"} {
			if !strings.Contains(notice.Reason, words) {
				t.Errorf("the notice says %q, want it to say %q", notice.Reason, words)
			}
		}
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
		runs.refusals.tellLate = func(_ context.Context, _, key, _ string, _ claim.Token) error { told <- key; return nil }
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
