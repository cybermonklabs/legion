package workflow

import (
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const parkedPending = "the deploy has not carried the merge"

func parkedCheckRig(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Implementing, "in_progress")
	rig.seedChild(waitChild, phase.Merging, "retro")
	rig.mergeChild()
	rig.read(waitChild, answerOf(waitChild, nil, noResult("c-after", waitChildMerge)))
	if check := rig.check(waitChild); !check.Open() || !check.LookOpen || check.Looks != 1 {
		t.Fatalf("the check of %s after its first read = %+v, want look 1 open", waitChild, check)
	}
	return rig
}

func (r *waitRig) controllerMoves(status string, seq int64) {
	r.t.Helper()
	r.fact(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: status, Title: waitChild,
		Parent: waitRoot, Rank: "V", DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: seq})
}

func (r *waitRig) parkedWithAWake() record.ProductionCheck {
	r.t.Helper()
	wake := r.now.Add(3 * time.Hour)
	r.report(waitChild, 1, "pending", parkedPending, &wake)
	r.controllerMoves("backlog", 2)
	r.stands(waitChild, phase.Verifying, "backlog")
	check := r.check(waitChild)
	if !check.Open() || check.LookOpen || check.Looks != 1 || check.WakeAt == nil || !check.WakeAt.Equal(wake) {
		r.t.Fatalf("the parked check of %s = %+v, want look 1 closed with its wake at %s", waitChild, check, wake)
	}
	return check
}

func (r *waitRig) startsNoLookWhileParked(what, rearm string, happen func()) {
	r.t.Helper()
	before := r.check(waitChild)
	starts, rows := len(superviseRowsOf(r.t, r.pool, waitChild, "start")), r.rows(waitChild, rearm)
	happen()
	if got := len(superviseRowsOf(r.t, r.pool, waitChild, "start")); got != starts {
		r.t.Fatalf("start rows of %s after %s while the controller parked it = %d, want %d: a parked issue starts no checker",
			waitChild, what, got, starts)
	}
	after := r.check(waitChild)
	if after.Looks != before.Looks || after.LookOpen != before.LookOpen || after.Open() != before.Open() {
		r.t.Fatalf("the check of %s after %s while parked = %+v, want it as it was: %+v", waitChild, what, after, before)
	}
	if got := r.rows(waitChild, rearm); got != rows {
		r.t.Fatalf("%s rows of %s after %s while parked = %d, want %d: the start it dropped arms nothing", rearm, waitChild, what, got, rows)
	}
}

func TestAControllersParkOfAVerifyingIssueStartsNoChecker(t *testing.T) {
	t.Parallel()
	t.Run("a queued check wake that comes due", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		check := rig.parkedWithAWake()
		rig.now = *check.WakeAt
		rig.startsNoLookWhileParked("its check wake", "check_wake", func() {
			rig.fact(intake.CheckWakeDue{Issue: waitChild, Look: 1, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt, Reason: parkedPending})
		})
	})

	t.Run("the check's bound that comes due", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		check := rig.parkedWithAWake()
		rig.now = check.BoundAt.Add(time.Second)
		rig.startsNoLookWhileParked("its check's bound", "check_bound", func() {
			rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
		})
	})

	t.Run("the check's bound that comes due while its look is open", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		rig.stands(waitChild, phase.Verifying, "backlog")
		check := rig.check(waitChild)
		rig.now = check.BoundAt.Add(time.Second)
		rig.startsNoLookWhileParked("its check's bound while look 1 is open", "check_bound", func() {
			rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
		})
	})

	t.Run("a result after the check closed as not run", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.lastLook(waitChild)
		rig.report(waitChild, 2, "pending", "the check is due after the bound", nil)
		if check := rig.check(waitChild); check.Open() || check.Outcome != record.CheckNotRun {
			t.Fatalf("the check of %s after its last look's pending = %+v, want it closed as not run", waitChild, check)
		}
		rig.controllerMoves("backlog", 2)
		rig.stands(waitChild, phase.Verifying, "backlog")
		starts, looks := len(superviseRowsOf(t, rig.pool, waitChild, "start")), rig.rows(waitChild, "check_look")
		rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "pass"})
		if got := len(superviseRowsOf(t, rig.pool, waitChild, "start")); got != starts {
			t.Fatalf("start rows of %s after a result of c-after while the controller parked it = %d, want %d: a parked issue starts no checker",
				waitChild, got, starts)
		}
		if got := rig.rows(waitChild, "check_look"); got != looks {
			t.Fatalf("check_look rows of %s after a result while parked = %d, want %d: no look starts while parked", waitChild, got, looks)
		}
		if check := rig.check(waitChild); !check.Open() || check.LookOpen || check.Looks != 2 || check.RelookSeq != 50 {
			t.Fatalf("the check of %s after a result while parked = %+v, want it open at look 2 with no look, owed by seq 50", waitChild, check)
		}
	})

	for _, tc := range []struct {
		name string
		ends func(rig *waitRig, check record.ProductionCheck)
		told func(rig *waitRig) string
	}{
		{name: "its checker's claim fails", ends: checkerClaimFails, told: (*waitRig).workerDied},
		{name: "its checker's start is held", ends: checkerStartHeld, told: (*waitRig).heldNotices},
	} {
		t.Run("look 1 ends while parked: "+tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.controllerMoves("backlog", 2)
			rig.stands(waitChild, phase.Verifying, "backlog")
			check := rig.check(waitChild)
			tc.ends(rig, check)
			if got := rig.check(waitChild); !got.Open() || got.LookOpen || got.Last || got.Looks != 1 {
				t.Fatalf("the check of %s after look 1 ended while parked = %+v, want it open at look 1 with no look", waitChild, got)
			}
			if told := tc.told(rig); !strings.Contains(told, "resume") {
				t.Fatalf("the notice of %s's look 1 that ended while parked = %q, want it to say the next look waits for the issue's resume", waitChild, told)
			}
		})
	}
}

func TestAResumedVerificationKeepsTheCheckRetry(t *testing.T) {
	t.Parallel()
	t.Run("failed look whose retry falls past the bound", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		initial := rig.check(waitChild)
		rig.now = initial.BoundAt.Add(-90 * time.Minute)
		checkerClaimFails(rig, initial)
		failed := rig.check(waitChild)
		if failed.LookOpen || failed.FailedLooks != 1 || failed.WakeAt != nil ||
			failed.RetryNotBefore == nil || !failed.RetryNotBefore.After(failed.BoundAt) {
			t.Fatalf("failed look with its retry past the bound = %+v", failed)
		}
		wakes, looks := rig.rows(waitChild, "check_wake"), len(rig.lookStarts(waitChild))
		rig.now = rig.now.Add(10 * time.Minute)
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		if got := rig.check(waitChild); got.WakeAt != nil || got.LookOpen || got.Looks != failed.Looks ||
			rig.rows(waitChild, "check_wake") != wakes || len(rig.lookStarts(waitChild)) != looks {
			t.Fatalf("resuming before the failed retry floor and bound queued or started an ordinary wake: %+v", got)
		}
		rig.now = failed.BoundAt
		rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: failed.OpenedAt})
		if got := rig.check(waitChild); !got.LookOpen || !got.Last || got.Looks != failed.Looks+1 ||
			got.LastWakeKind != wakeBound || len(rig.lookStarts(waitChild)) != looks+1 {
			t.Fatalf("the final bound should open one last look: %+v", got)
		}
	})

	t.Run("queued start-hold retry", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		initial := rig.check(waitChild)
		checkerStartHeld(rig, initial)
		rows := checkWakeRows(t, rig.pool, waitChild)
		if len(rows) != 1 {
			t.Fatalf("the held look queued %d wake rows, want exactly one", len(rows))
		}
		held := decodeWake(t, rows[0])
		if !held.RecheckHold || held.Look != initial.Looks || !held.OpenedAt.Equal(initial.OpenedAt) {
			t.Fatalf("queued retry = %+v, want a hold recheck for the same look", held)
		}
		looks := len(rig.lookStarts(waitChild))
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		got := rig.check(waitChild)
		if got.WakeAt != nil || got.LookOpen || got.Looks != initial.Looks ||
			rig.rows(waitChild, "check_wake") != 1 || len(rig.lookStarts(waitChild)) != looks {
			t.Fatalf("resuming replaced the queued hold retry: %+v", got)
		}
		rig.now = rows[0].nextAt
		rig.fact(intake.CheckWakeOf(waitChild, held))
		if got := rig.check(waitChild); !got.LookOpen || got.Last || got.Looks != initial.Looks+1 ||
			len(rig.lookStarts(waitChild)) != looks+1 {
			t.Fatalf("the queued recheck should open one ordinary look: %+v", got)
		}
	})
}

func TestAResumedVerifyingIssuesCheckStartsTheLookItsParkDropped(t *testing.T) {
	t.Parallel()
	t.Run("a wake that came due while parked", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		check := rig.parkedWithAWake()
		rig.now = *check.WakeAt
		rig.fact(intake.CheckWakeDue{Issue: waitChild, Look: 1, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt, Reason: parkedPending})
		wakes, looks := rig.rows(waitChild, "check_wake"), len(rig.lookStarts(waitChild))
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		rows := checkWakeRows(t, rig.pool, waitChild)
		if len(rows) != wakes+1 {
			t.Fatalf("check_wake rows of %s after its resume = %d, want %d: the resume names the wake its park dropped", waitChild, len(rows), wakes+1)
		}
		due := decodeWake(t, rows[len(rows)-1])
		if due.Look != 1 || !due.OpenedAt.Equal(check.OpenedAt) || rows[len(rows)-1].nextAt.After(rig.now.Add(CheckWakeFloor)) {
			t.Fatalf("the resume's check_wake row = %+v due %s, want look 1 of the check due by %s", due, rows[len(rows)-1].nextAt, rig.now.Add(CheckWakeFloor))
		}
		rig.now = rows[len(rows)-1].nextAt
		rig.fact(intake.CheckWakeOf(waitChild, due))
		if got := rig.check(waitChild); got.Looks != 2 || !got.LookOpen || got.LastWakeKind != wakeNamed {
			t.Fatalf("the resumed check of %s after its wake = %+v, want look 2 open, woken by its wake", waitChild, got)
		}
		if got := len(rig.lookStarts(waitChild)); got != looks+1 {
			t.Fatalf("look starts of %s after its resume and its wake = %d, want %d", waitChild, got, looks+1)
		}
	})

	t.Run("a bound that came due while parked", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		check := rig.parkedWithAWake()
		rig.now = check.BoundAt.Add(time.Second)
		rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
		looks := len(rig.lookStarts(waitChild))
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		if got := rig.check(waitChild); got.Looks != 2 || !got.LookOpen || !got.Last || got.LastWakeKind != wakeBound {
			t.Fatalf("the resumed check of %s past its bound = %+v, want its last look 2 open, woken by the bound", waitChild, got)
		}
		if got := len(rig.lookStarts(waitChild)); got != looks+1 {
			t.Fatalf("look starts of %s after its resume past the bound = %d, want %d", waitChild, got, looks+1)
		}
	})

	t.Run("a bound that came due while parked with its look open", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		check := rig.check(waitChild)
		rig.now = check.BoundAt.Add(time.Second)
		rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
		bounds, looks := len(issueOutboxOf(t, rig.pool, waitChild, "check_bound")), len(rig.lookStarts(waitChild))
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		rows := issueOutboxOf(t, rig.pool, waitChild, "check_bound")
		if len(rows) != bounds+1 || rows[len(rows)-1].nextAt.After(rig.now) {
			t.Fatalf("check_bound rows of %s after its resume with look 1 open = %d, want %d due now: the resume names the bound its park dropped", waitChild, len(rows), bounds+1)
		}
		if _, after := lookStartsAfterTheEnd(t, rig, check); after != 1 {
			t.Fatalf("look 1 starts of %s queued after the park's end of its %s, at its resume = %d, want 1", waitChild, check.Role, after)
		}
		rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: 1, Cause: "look bound", OpenedAt: check.OpenedAt})
		rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
		if got := rig.check(waitChild); got.Looks != 2 || !got.LookOpen || !got.Last || got.LastWakeKind != wakeBound {
			t.Fatalf("the resumed check of %s after look 1 ended past its bound = %+v, want its last look 2 open, woken by the bound", waitChild, got)
		}
		if got := len(rig.lookStarts(waitChild)); got != looks+2 {
			t.Fatalf("look starts of %s after its resume and its bound = %d, want %d: the resume's start of look 1 and the bound's look 2", waitChild, got, looks+2)
		}
	})

	t.Run("a look whose start and the park's end are both queued at the resume", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		check := rig.check(waitChild)
		if ended, after := lookStartsAfterTheEnd(t, rig, check); !ended || after != 0 || len(rig.lookStarts(waitChild)) != 1 {
			t.Fatalf("%s after the park: its %s's end queued %t, look starts after that end %d, look starts %d; want the end queued after look 1's one start",
				waitChild, check.Role, ended, after, len(rig.lookStarts(waitChild)))
		}
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		if _, after := lookStartsAfterTheEnd(t, rig, check); after != 1 {
			t.Fatalf("look %d starts of %s queued after the park's end of its %s, at its resume = %d, want 1: the start queued before that end runs first, and the end then stops its checker",
				check.Looks, waitChild, check.Role, after)
		}
	})

	t.Run("a look whose start the park dropped", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		rig.ranOut(waitChild, "supervise")
		check := rig.check(waitChild)
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		starts := rig.lookStarts(waitChild)
		if len(starts) != 1 || starts[0].CheckLook != check.Looks || starts[0].LookID != check.LookID || !starts[0].CheckOpenedAt.Equal(check.OpenedAt) {
			t.Fatalf("look starts of %s after its resume with look %d open and no checker = %+v, want that look's start queued again", waitChild, check.Looks, starts)
		}
		var due int
		if err := rig.pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = 'supervise'
			and payload->>'op' = 'start' and payload ? 'checkLook' and next_at <= $2`, waitChild, rig.now).Scan(&due); err != nil || due != 1 {
			t.Fatalf("look starts of %s due at its resume = %d (%v), want 1: the checker starts at the resume, not at the look's bound", waitChild, due, err)
		}
		if got := rig.check(waitChild); got.Looks != check.Looks || !got.LookOpen || got.LookID != check.LookID {
			t.Fatalf("the check of %s after its resume = %+v, want look %d still open under its own id", waitChild, got, check.Looks)
		}
	})

	t.Run("control: a look whose checker still runs", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		rig.ranOut(waitChild, "supervise")
		check := rig.check(waitChild)
		seedLiveChecker(t, rig, check)
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		if starts := rig.lookStarts(waitChild); len(starts) != 0 {
			t.Fatalf("look starts of %s after its resume while its checker runs look %d = %+v, want none: no second checker", waitChild, check.Looks, starts)
		}
	})

	t.Run("a look whose checker the park's end has not stopped yet", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		if _, err := rig.pool.Exec(t.Context(), `delete from outbox where issue = $1 and kind = 'supervise' and payload->>'op' = 'start'`, waitChild); err != nil {
			t.Fatalf("drop %s's queued starts as the park gate does: %v", waitChild, err)
		}
		check := rig.check(waitChild)
		if stops := superviseRowsOf(t, rig.pool, waitChild, "end_session"); !slices.ContainsFunc(stops, func(stop record.SuperviseRequest) bool { return stop.Role == check.Role }) {
			t.Fatalf("end_session rows of %s after the park = %+v, want one for its %s", waitChild, stops, check.Role)
		}
		seedLiveChecker(t, rig, check)
		rig.controllerMoves("todo", 3)
		rig.stands(waitChild, phase.Verifying, "in_progress")
		starts := rig.lookStarts(waitChild)
		if len(starts) != 1 || starts[0].CheckLook != check.Looks || starts[0].LookID != check.LookID {
			t.Fatalf("look starts of %s after its resume while the park's end of its %s is still queued = %+v, want look %d's start queued again: that end stops the checker",
				waitChild, check.Role, starts, check.Looks)
		}
	})
}

func seedLiveChecker(t *testing.T, rig *waitRig, check record.ProductionCheck) {
	t.Helper()
	token := seedPhaseWorker(t, rig.pool, waitChild, check.Role, "")
	if _, err := rig.pool.Exec(t.Context(), `insert into pending_task_deliveries (claim_token, delivery_id, task, phase, generation,
		check_look, check_opened_at, look_id, queued_at) values ($1, 'outbox:1', 'Production check of LEGION-209.', '', $2, $3, $4, $5, now())`,
		string(token), int64(waitGeneration), check.Looks, check.OpenedAt, check.LookID); err != nil {
		t.Fatalf("seed the %s's look task: %v", check.Role, err)
	}
}

func lookStartsAfterTheEnd(t *testing.T, rig *waitRig, check record.ProductionCheck) (ended bool, after int) {
	t.Helper()
	var end int64
	var starts []int64
	for _, row := range issueOutboxOf(t, rig.pool, waitChild, "supervise") {
		var request record.SuperviseRequest
		if err := json.Unmarshal(row.payload, &request); err != nil {
			t.Fatalf("decode %s's supervise row %d: %v", waitChild, row.id, err)
		}
		switch {
		case request.Op == "end_session" && request.Role == check.Role:
			end = max(end, row.id)
		case request.Op == "start" && request.CheckLook == check.Looks && request.LookID == check.LookID:
			starts = append(starts, row.id)
		}
	}
	for _, id := range starts {
		if id > end {
			after++
		}
	}
	return end != 0, after
}
