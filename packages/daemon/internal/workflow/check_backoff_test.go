package workflow

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

func lastWake(t *testing.T, rig checkRig, issue string) (time.Time, record.CheckWakeDue) {
	t.Helper()
	rows := checkWakeRows(t, rig.pool, issue)
	if len(rows) == 0 {
		t.Fatalf("%s has no check_wake row", issue)
	}
	row := rows[len(rows)-1]
	return row.nextAt, decodeWake(t, row)
}

func startLookAt(t *testing.T, rig checkRig, issue string, at time.Time, wake record.CheckWakeDue) {
	t.Helper()
	rig.clock.now = at
	rig.apply(fmt.Sprintf("wake-%d", wake.Look), intake.CheckWakeOf(issue, wake))
	if check := productionCheck(t, rig.pool, issue); check.Looks != wake.Look+1 || !check.LookOpen {
		t.Fatalf("the check at the wake of look %d = %+v, want look %d open", wake.Look, check, wake.Look+1)
	}
}

func failLook(t *testing.T, rig checkRig, issue string, at time.Time) (time.Time, record.CheckWakeDue) {
	t.Helper()
	rig.clock.now = at
	look := productionCheck(t, rig.pool, issue).Looks
	rig.apply(fmt.Sprintf("tester-failed-%d", look), failedClaim(issue, claim.RoleTester))
	check := productionCheck(t, rig.pool, issue)
	if check.LookOpen || check.Looks != look {
		t.Fatalf("the check after its look %d lost its tester = %+v, want that look ended", look, check)
	}
	due, wake := lastWake(t, rig, issue)
	if wake.Look != look || check.WakeAt == nil || !check.WakeAt.Equal(due) {
		t.Fatalf("the check after its look %d lost its tester = %+v, its newest wake %+v due %s; want the wake of that look, the one the check records", look, check, wake, due)
	}
	return due, wake
}

func TestACheckRoleFailureDoublesTheNextLookInterval(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	at := checkOpened
	for i, want := range []time.Duration{2 * time.Hour, 4 * time.Hour, 8 * time.Hour, 16 * time.Hour} {
		due, wake := failLook(t, rig, "LEGION-209", at)
		if got := due.Sub(at); got != want {
			t.Fatalf("failure %d at %s named the next look %s out, want %s", i+1, at, got, want)
		}
		startLookAt(t, rig, "LEGION-209", due, wake)
		starts := superviseRowsOf(t, rig.pool, "LEGION-209", "start")
		if last := starts[len(starts)-1]; last.CheckLook != wake.Look+1 || last.Role != claim.RoleTester || last.FreshSession {
			t.Fatalf("the newest start after failure %d = %+v, want look %d handed to the tester, asking no new session", i+1, last, wake.Look+1)
		}
		at = due
	}
	wakes := len(checkWakeRows(t, rig.pool, "LEGION-209"))
	rig.clock.now = at
	rig.apply("tester-failed-5", failedClaim("LEGION-209", claim.RoleTester))
	check := productionCheck(t, rig.pool, "LEGION-209")
	if !check.Open() || check.LookOpen || check.WakeAt != nil {
		t.Fatalf("the check after its fifth failed look, %s into a %s check = %+v, want it open, the look ended and no wake: 32 h out is past its bound", at.Sub(checkOpened), checkBound, check)
	}
	if got := len(checkWakeRows(t, rig.pool, "LEGION-209")); got != wakes {
		t.Fatalf("check_wake rows = %d after the fifth failed look, want the %d before it: no wake past the bound", got, wakes)
	}
}

func TestReschedulePreservesThreeFailedLookBackoffs(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	rig := childCheckRig(t)
	at := checkOpened
	for i, delay := range []time.Duration{2 * time.Hour, 4 * time.Hour, 8 * time.Hour} {
		look := i + 1
		due, wake := failLook(t, rig, issue, at)
		if want := at.Add(delay); !due.Equal(want) {
			t.Fatalf("look %d failed at %s, retry = %s, want %s", look, at, due, want)
		}
		early := at.Add(time.Minute)
		result := rig.apply(fmt.Sprintf("reschedule-failed-look-%d", look), intake.CheckWakeRescheduled{
			Issue: issue, OpenedAt: checkOpened, Looks: look, WakeAt: early,
		})
		if result.Refusal == nil {
			moved, payload := lastWake(t, rig, issue)
			startLookAt(t, rig, issue, moved, payload)
			if moved.Before(due) {
				t.Errorf("reschedule after failure %d opened look %d at %s, before backoff allowed it at %s", look, look+1, moved, due)
			}
			at = moved
			continue
		}
		if result.Refusal.Code != "CHECK_WAKE_BACKOFF" {
			t.Fatalf("reschedule after failure %d: %+v, want failed-look backoff refusal", look, result.Refusal)
		}
		if check := productionCheck(t, rig.pool, issue); check.LookOpen || check.Looks != look ||
			check.WakeAt == nil || !check.WakeAt.Equal(due) {
			t.Fatalf("reschedule after failure %d left %+v, want look %d closed with retry still at %s", look, check, look, due)
		}
		startLookAt(t, rig, issue, due, wake)
		at = due
	}
}

func TestRescheduleAllowsATimeAtOrAfterTheFailedClaimRetryFloor(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	for _, tc := range []struct {
		name      string
		elapsed   time.Duration
		requested time.Duration
		refused   bool
		legacy    bool
	}{
		{"before floor", 30 * time.Minute, 2 * time.Hour, true, false},
		{"at floor", time.Hour, 2*time.Hour + 10*time.Minute, false, false},
		{"after floor", 3 * time.Hour, 4 * time.Hour, false, false},
		{"failure without recorded floor", 3 * time.Hour, 4 * time.Hour, true, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := childCheckRig(t)
			ordinary := checkOpened.Add(8 * time.Hour)
			rig.apply("pending", intake.CheckReport{
				Issue: issue, OpenedAt: checkOpened, Look: 1, Verdict: "pending",
				Summary: "waiting for deployment", WakeAt: &ordinary,
			})
			rig.clock.now = checkOpened.Add(10 * time.Minute)
			rig.apply("tester-failed-between-looks", failedClaim(issue, claim.RoleTester))
			if check := productionCheck(t, rig.pool, issue); check.FailedLooks != 1 || check.WakeAt == nil || !check.WakeAt.Equal(ordinary) {
				t.Fatalf("after the failure: %+v, want one failed claim and the original eight-hour wake", check)
			}
			floor := checkOpened.Add(2*time.Hour + 10*time.Minute)
			if check := productionCheck(t, rig.pool, issue); check.RetryNotBefore == nil || !check.RetryNotBefore.Equal(floor) {
				t.Fatalf("recorded retry floor = %v, want %s independently of the eight-hour wake", check.RetryNotBefore, floor)
			}
			if tc.legacy {
				if _, err := rig.pool.Exec(t.Context(), "update production_checks set retry_not_before = null where issue = $1", issue); err != nil {
					t.Fatal(err)
				}
			}
			rig.clock.now = checkOpened.Add(tc.elapsed)
			want := checkOpened.Add(tc.requested)
			result := rig.apply("reschedule", intake.CheckWakeRescheduled{
				Issue: issue, OpenedAt: checkOpened, Looks: 1, WakeAt: want,
			})
			if tc.refused {
				if result.Refusal == nil || result.Refusal.Code != "CHECK_WAKE_BACKOFF" {
					t.Fatalf("wake before the retry floor: %+v, want backoff refusal", result.Refusal)
				}
				want = ordinary
			} else if result.Refusal != nil {
				t.Fatalf("wake at %s after failure at %s: %+v, want it accepted", want, checkOpened.Add(10*time.Minute), result.Refusal)
			}
			if check := productionCheck(t, rig.pool, issue); check.WakeAt == nil || !check.WakeAt.Equal(want) || check.LookOpen || check.Looks != 1 {
				t.Fatalf("after reschedule: %+v, want look 1 ended with wake %s", check, want)
			}
		})
	}
}

func TestRescheduleCooldownPersistsAcrossLooks(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	rig := childCheckRig(t)
	report := func(look int, at time.Time) {
		rig.clock.now = at
		wake := at.Add(8 * time.Hour)
		result := rig.apply(fmt.Sprintf("pending-%d", look), intake.CheckReport{
			Issue: issue, OpenedAt: checkOpened, Look: look, Verdict: "pending", Summary: "waiting for deployment", WakeAt: &wake,
		})
		if result.Refusal != nil {
			t.Fatalf("report of look %d: %+v", look, result.Refusal)
		}
	}
	reschedule := func(id string, look int, at time.Time) intake.Result {
		return rig.apply(id, intake.CheckWakeRescheduled{Issue: issue, OpenedAt: checkOpened, Looks: look, WakeAt: at})
	}
	report(1, checkOpened)
	firstWake := checkOpened.Add(time.Minute)
	if result := reschedule("initial-reschedule", 1, firstWake); result.Refusal != nil {
		t.Fatalf("first reschedule: %+v", result.Refusal)
	}
	if result := reschedule("repeat-reschedule", 1, firstWake); result.Refusal != nil {
		t.Fatalf("identical reschedule: %+v", result.Refusal)
	}
	due, wake := lastWake(t, rig, issue)
	startLookAt(t, rig, issue, due, wake)
	report(2, due)
	if result := reschedule("during-cooldown", 2, due.Add(time.Minute)); result.Refusal == nil || result.Refusal.Code != "CHECK_WAKE_COOLDOWN" {
		t.Errorf("reschedule again after look 2: %+v, want cooldown refusal", result.Refusal)
	}
	rig.clock.now = checkOpened.Add(2 * time.Hour)
	afterCooldown := rig.clock.now.Add(time.Minute)
	if result := reschedule("after-cooldown", 2, afterCooldown); result.Refusal != nil {
		t.Fatalf("reschedule once cooldown elapsed: %+v", result.Refusal)
	}
	if got, _ := lastWake(t, rig, issue); !got.Equal(afterCooldown) {
		t.Fatalf("after cooldown, newest wake = %s, want %s", got, afterCooldown)
	}
}

func TestAReportedLookResetsTheCheckRoleBackoffToTwoHours(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	due, wake := failLook(t, rig, "LEGION-209", checkOpened)
	startLookAt(t, rig, "LEGION-209", due, wake)
	due, wake = failLook(t, rig, "LEGION-209", due)
	if got := due.Sub(checkOpened.Add(CheckLookBound)); got != 4*time.Hour {
		t.Fatalf("the second failed look named its next %s out, want 4h: the backoff this test resets did not build", got)
	}
	startLookAt(t, rig, "LEGION-209", due, wake)

	reported := due.Add(20 * time.Minute)
	rig.clock.now = reported
	rig.apply("pending-3", intake.CheckReport{Issue: "LEGION-209", Look: 3, Verdict: "pending", Summary: "the deploy has not carried the merge"})
	due, wake = lastWake(t, rig, "LEGION-209")
	if wake.Look != 3 || !due.Equal(reported.Add(CheckLookBound)) {
		t.Fatalf("the newest wake after look 3's pending = %+v due %s, want look 3's a look bound out, at %s", wake, due, reported.Add(CheckLookBound))
	}
	startLookAt(t, rig, "LEGION-209", due, wake)

	failed, _ := failLook(t, rig, "LEGION-209", due)
	if got := failed.Sub(due); got != CheckLookBound {
		t.Fatalf("the failed look after a reported one named its next %s out, want %s: a report ends the run of failed looks", got, CheckLookBound)
	}
}

func TestACheckRoleFailureBetweenLooksIsRetriedAtTheNextLook(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		end    intake.Fact
		streak int
		wait   time.Duration
	}{
		{name: "the first failed look in a row", streak: 0, wait: CheckLookBound,
			end: intake.CheckReport{Issue: "LEGION-209", Look: 1, OpenedAt: checkOpened, Verdict: "pending", Summary: "the deploy has not carried the merge"}},
		{name: "after a failed look", streak: 1, wait: 2 * CheckLookBound, end: failedClaim("LEGION-209", claim.RoleTester)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := childCheckRig(t)
			const look = 1
			ended := checkOpened.Add(30 * time.Minute)
			rig.clock.now = ended
			rig.apply("look-ended", tc.end)
			stood, old := lastWake(t, rig, "LEGION-209")
			if old.Look != look || !stood.Equal(ended.Add(CheckLookBound)) {
				t.Fatalf("the wake look %d's end named = %+v due %s, want a look bound out, at %s", look, old, stood, ended.Add(CheckLookBound))
			}
			before := len(noticesOfKind(t, rig.pool, "LEGION-209", "worker-died"))

			failedAt := ended.Add(10 * time.Minute)
			rig.clock.now = failedAt
			rig.apply("tester-failed-between", failedClaim("LEGION-209", claim.RoleTester))
			due := failedAt.Add(tc.wait)
			check := productionCheck(t, rig.pool, "LEGION-209")
			if !check.Open() || check.LookOpen || check.Looks != look || check.FailedLooks != tc.streak+1 || check.WakeAt == nil || !check.WakeAt.Equal(due) {
				t.Fatalf("the check after its tester failed between looks = %+v, want it open after look %d, %d failed looks in a row and its next look at %s, %s after the failure", check, look, tc.streak+1, due, tc.wait)
			}
			named, wake := lastWake(t, rig, "LEGION-209")
			if wake.Look != look || !named.Equal(due) {
				t.Fatalf("the newest wake after the failure between looks = %+v due %s, want look %d's at %s", wake, named, look, due)
			}
			died := noticesOfKind(t, rig.pool, "LEGION-209", "worker-died")
			if len(died) != before+1 {
				t.Fatalf("worker-died notices = %d after the failure between looks, want %d: the architect is told", len(died), before+1)
			}
			reason := died[len(died)-1].Reason
			for _, want := range []string{
				fmt.Sprintf("production check of LEGION-209 lost its tester after look %d ended: ", look),
				"its cause is never_registered",
				fmt.Sprintf("look %d retries the claim at %s with one attempt left of the budget its failure spent", look+1, due.Format(time.RFC3339)),
			} {
				if !strings.Contains(reason, want) {
					t.Errorf("the worker-died of the failure between looks reads %q, want it to say %q", reason, want)
				}
			}

			rig.clock.now = stood
			rig.apply(fmt.Sprintf("wake-%d-of-the-look-end", look), intake.CheckWakeOf("LEGION-209", old))
			if check := productionCheck(t, rig.pool, "LEGION-209"); check.LookOpen || check.Looks != look {
				t.Fatalf("the check at the wake look %d's end named = %+v, want no look started: the failure between looks named the next look later", look, check)
			}
			startLookAt(t, rig, "LEGION-209", due, wake)
			starts := superviseRowsOf(t, rig.pool, "LEGION-209", "start")
			if last := starts[len(starts)-1]; last.CheckLook != look+1 || last.Role != claim.RoleTester || last.FreshSession {
				t.Fatalf("the newest start at the new wake = %+v, want look %d handed to the tester, asking no new session", last, look+1)
			}
			failed, _ := failLook(t, rig, "LEGION-209", due)
			if got := failed.Sub(due); got != 2*tc.wait {
				t.Fatalf("look %d's failure after the failure between looks named its next look %s out, want %s: one more failed look in a row", look+1, got, 2*tc.wait)
			}
		})
	}
}

func TestAFailureBetweenLooksRetiresTheWakeAnEarlierReleaseQueued(t *testing.T) {
	t.Parallel()
	rig := childCheckRig(t)
	reported := checkOpened.Add(30 * time.Minute)
	rig.clock.now = reported
	rig.apply("pending-1", intake.CheckReport{Issue: "LEGION-209", Look: 1, OpenedAt: checkOpened, Verdict: "pending", Summary: "the deploy has not carried the merge"})
	if _, err := rig.pool.Exec(t.Context(), `update outbox set payload = payload - 'wakeAt' where kind = 'check_wake' and issue = 'LEGION-209'`); err != nil {
		t.Fatalf("make the pending's wake row one an earlier release queued: %v", err)
	}
	stood, legacy := lastWake(t, rig, "LEGION-209")
	if !legacy.WakeAt.IsZero() || !stood.Equal(reported.Add(CheckLookBound)) {
		t.Fatalf("the earlier release's wake row = %+v due %s, want no wakeAt, due a look bound after the report", legacy, stood)
	}

	failedAt := reported.Add(10 * time.Minute)
	rig.clock.now = failedAt
	rig.apply("tester-failed-between", failedClaim("LEGION-209", claim.RoleTester))
	due := failedAt.Add(CheckLookBound)
	if check := productionCheck(t, rig.pool, "LEGION-209"); check.WakeAt == nil || !check.WakeAt.Equal(due) {
		t.Fatalf("the check after its tester failed between looks = %+v, want its next look at %s", check, due)
	}

	rows := checkWakeRows(t, rig.pool, "LEGION-209")
	slices.SortStableFunc(rows, func(a, b outboxRow) int { return a.nextAt.Compare(b.nextAt) })
	for _, row := range rows {
		wake := decodeWake(t, row)
		rig.clock.now = row.nextAt
		rig.apply(fmt.Sprintf("wake-row-%d", row.id), intake.CheckWakeOf("LEGION-209", wake))
		check := productionCheck(t, rig.pool, "LEGION-209")
		if row.nextAt.Before(due) && (check.LookOpen || check.Looks != 1) {
			t.Fatalf("the check_wake row %d due %s (%+v) started look %d, want no look before the moved wake at %s", row.id, row.nextAt, wake, check.Looks, due)
		}
	}
	if check := productionCheck(t, rig.pool, "LEGION-209"); !check.LookOpen || check.Looks != 2 || check.LookWakeAt == nil || !check.LookWakeAt.Equal(due) {
		t.Fatalf("the check after every queued wake fired = %+v, want look 2 open, woken at the moved wake %s", check, due)
	}
}
