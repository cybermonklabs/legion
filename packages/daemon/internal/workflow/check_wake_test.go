package workflow

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func checkWakeRows(t *testing.T, pool *pgxpool.Pool, issue string) []outboxRow {
	t.Helper()
	return issueOutboxOf(t, pool, issue, "check_wake")
}

func decodeWake(t *testing.T, row outboxRow) record.CheckWakeDue {
	t.Helper()
	var due record.CheckWakeDue
	if err := json.Unmarshal(row.payload, &due); err != nil {
		t.Fatalf("decode check_wake row %d: %v", row.id, err)
	}
	return due
}

func onlyWake(t *testing.T, pool *pgxpool.Pool, issue string) outboxRow {
	t.Helper()
	rows := checkWakeRows(t, pool, issue)
	if len(rows) != 1 {
		t.Fatalf("check_wake rows of %s = %d, want one", issue, len(rows))
	}
	return rows[0]
}

// A pending report closes its check as not run and names no wake, whatever time the fact carries: no
// look follows a report, so nothing schedules a look hours or days out.
func TestAPendingReportNamesNoWakeWhateverTimeItCarries(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		ahead *time.Duration
	}{
		{name: "no time"},
		{name: "an hour out", ahead: new(time.Hour)},
		{name: "two days out", ahead: new(48 * time.Hour)},
		{name: "fifteen days out", ahead: new(15 * 24 * time.Hour)},
		{name: "ten seconds out", ahead: new(10 * time.Second)},
		{name: "already past", ahead: new(-time.Hour)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := childCheckRig(t)
			report := intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pending", Summary: "the deploy has not carried the merge"}
			if tc.ahead != nil {
				wake := checkOpened.Add(*tc.ahead)
				report.WakeAt = &wake
			}
			if result := rig.apply("pending", report); result.Refusal != nil {
				t.Fatalf("the pending report = %+v, want it applied", result.Refusal)
			}
			check := productionCheck(t, rig.pool, "LEGION-209")
			if check == nil || check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen || check.Looks != 1 || check.WakeAt != nil {
				t.Fatalf("the check after the pending = %+v, want it closed as not run at look 1 with no wake", check)
			}
			if wakes := checkWakeRows(t, rig.pool, "LEGION-209"); len(wakes) != 0 {
				t.Fatalf("check_wake rows = %+v, want none", wakes)
			}
			if bounds := outboxKindCount(t, rig.pool, "LEGION-209", record.OutboxKindCheckBound); bounds != 0 {
				t.Fatalf("check_bound rows = %d, want none", bounds)
			}
			if starts := lookStarts(t, rig.pool, "LEGION-209"); len(starts) != 1 {
				t.Fatalf("look starts = %+v, want only look 1's", starts)
			}
		})
	}
}

// waitingLegacyCheck makes the child's check stand as a release before SAMI-1 left it after a
// pending report: look 1 ended and its wake queued eight hours out.
func waitingLegacyCheck(t *testing.T, rig checkRig) record.ProductionCheck {
	t.Helper()
	check := *productionCheck(t, rig.pool, "LEGION-209")
	wake := checkOpened.Add(8 * time.Hour)
	check.LookOpen, check.WakeAt = false, &wake
	putProductionCheck(t, rig.pool, check)
	queueEarlierReleaseRows(t, rig, check)
	if rows := checkWakeRows(t, rig.pool, "LEGION-209"); len(rows) != 1 {
		t.Fatalf("premise: check_wake rows = %+v, want the earlier release's one", rows)
	}
	return check
}

// A reschedule names no wake: each is refused, and the check and its queued rows stay as they were.
func TestARescheduleOfAWaitingCheckIsRefusedAndNamesNoWake(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	before := waitingLegacyCheck(t, rig)
	rig.clock.now = checkOpened.Add(time.Hour)
	for _, at := range []time.Time{checkOpened.Add(2 * time.Hour), checkOpened.Add(10 * 24 * time.Hour)} {
		result := rig.apply("reschedule-"+at.Format(time.RFC3339), intake.CheckWakeRescheduled{Issue: "LEGION-209", OpenedAt: checkOpened, Looks: 1, WakeAt: at})
		if result.Refusal == nil || result.Refusal.Code != "CHECK_NOT_WAITING" || result.Refusal.Status != 409 || !result.Unspent ||
			!strings.Contains(result.Refusal.Message, "Legion starts no production look") {
			t.Fatalf("the reschedule to %s = %+v, want 409 CHECK_NOT_WAITING, unspent: no check waits for a wake", at, result)
		}
	}
	after := productionCheck(t, rig.pool, "LEGION-209")
	if after == nil || !after.Open() || after.WakeAt == nil || !after.WakeAt.Equal(*before.WakeAt) {
		t.Fatalf("the check after the refused reschedules = %+v, want it as it was: %+v", after, before)
	}
	if rows := checkWakeRows(t, rig.pool, "LEGION-209"); len(rows) != 1 {
		t.Fatalf("check_wake rows = %+v, want the earlier release's one alone", rows)
	}
}

// The check role's claim failure between looks closes the check as not run and names no retry.
func TestAClaimFailureBetweenLooksClosesTheCheckAndNamesNoRetry(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	waitingLegacyCheck(t, rig)
	rig.clock.now = checkOpened.Add(10 * time.Minute)
	rig.apply("tester-failed-between-looks", failedClaim("LEGION-209", claim.RoleTester))
	check := productionCheck(t, rig.pool, "LEGION-209")
	if check == nil || check.Open() || check.Outcome != record.CheckNotRun || check.FailedLooks != 0 {
		t.Fatalf("the check after its tester failed between looks = %+v, want it closed as not run with no failed look counted", check)
	}
	if rows := checkWakeRows(t, rig.pool, "LEGION-209"); len(rows) != 1 {
		t.Fatalf("check_wake rows = %+v, want the earlier release's one alone: no retry is named", rows)
	}
	died := noticesOfKind(t, rig.pool, "LEGION-209", "worker-died")
	if len(died) != 1 {
		t.Fatalf("worker-died notices = %+v, want one", died)
	}
	for _, want := range []string{"production check of LEGION-209 lost its tester after look 1 ended: ", "its cause is never_registered",
		"the check closed as not run, since Legion starts no production look"} {
		if !strings.Contains(died[0].Reason, want) {
			t.Errorf("the worker-died notice reads %q, want it to say %q", died[0].Reason, want)
		}
	}
	rig.clock.now = *check.ClosedAt
	assertWakeStartsNothing(t, rig, "LEGION-209", intake.CheckWakeDue{Issue: "LEGION-209", Look: 1, OpenedAt: checkOpened, Reason: "the earlier release's wake"})
}

func TestAPendingOnAnIssueBackInTheWorkflowClosesItsCheckAndSuspendsNobody(t *testing.T) {
	t.Parallel()
	rig := rootCheckRig(t)
	if _, err := rig.pool.Exec(context.Background(), "update issues set generation = 8, phase = 'admitted', issue_state = 'admitted', status = 'todo', linger_until = null where key = 'LEGION-208'"); err != nil {
		t.Fatal(err)
	}
	suspends := len(superviseRowsOf(t, rig.pool, "LEGION-208", "end_session"))
	suspensions := len(issueSuspensions(t, rig.pool, "LEGION-208"))

	rig.apply("pending", intake.CheckReport{Issue: "LEGION-208", Look: 1, Verdict: "pending", Summary: "the deploy has not carried the merge"})
	check := productionCheck(t, rig.pool, "LEGION-208")
	if check == nil || check.Open() || check.Outcome != record.CheckNotRun || check.LookOpen || check.WakeAt != nil {
		t.Fatalf("the check after the pending = %+v, want it closed as not run with no wake", check)
	}
	if rows := checkWakeRows(t, rig.pool, "LEGION-208"); len(rows) != 0 {
		t.Fatalf("check_wake rows = %+v, want none", rows)
	}
	if got := len(superviseRowsOf(t, rig.pool, "LEGION-208", "end_session")); got != suspends {
		t.Fatalf("suspend rows = %d, want %d: the pending suspends nothing of a run", got, suspends)
	}
	if got := len(issueSuspensions(t, rig.pool, "LEGION-208")); got != suspensions {
		t.Fatalf("issue suspensions = %d, want %d: the pod is the run's", got, suspensions)
	}
}

func TestAWakeRowWithNoLookToStartStartsNoneAndIsNotQueuedAgain(t *testing.T) {
	t.Parallel()
	t.Run("a closed check", func(t *testing.T) {
		rig := childCheckRig(t)
		rig.apply("pass", intake.CheckReport{Issue: "LEGION-209", Look: 1, Verdict: "pass", Summary: "driven in production"})
		assertWakeStartsNothing(t, rig, "LEGION-209", intake.CheckWakeDue{Issue: "LEGION-209", Look: 1, OpenedAt: checkOpened, Reason: "the agent's own wake"})
	})
}

func assertWakeStartsNothing(t *testing.T, rig checkRig, issue string, due intake.CheckWakeDue) {
	t.Helper()
	before := productionCheck(t, rig.pool, issue)
	starts := len(superviseRowsOf(t, rig.pool, issue, "start"))
	rows := len(checkWakeRows(t, rig.pool, issue))

	rig.apply("wake-"+issue+"-"+due.Reason+"-"+time.Now().Format(time.RFC3339Nano), due)
	after := productionCheck(t, rig.pool, issue)
	if after.Looks != before.Looks || after.LookOpen != before.LookOpen || after.Open() != before.Open() {
		t.Fatalf("the check after a wake with no look to start = %+v, want it as it was: %+v", after, before)
	}
	if got := len(superviseRowsOf(t, rig.pool, issue, "start")); got != starts {
		t.Fatalf("start rows = %d, want %d: the row starts no look", got, starts)
	}
	if got := len(checkWakeRows(t, rig.pool, issue)); got != rows {
		t.Fatalf("check_wake rows = %d, want %d: a spent row is not queued again", got, rows)
	}
}
