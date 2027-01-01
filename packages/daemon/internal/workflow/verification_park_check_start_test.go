package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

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
	takeMergeAndOpenCheck(t, rig, waitChild, waitChildNumber, waitChildMerge, headTwo)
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

func TestAnAncestorStopHoldsAnOpenProductionCheck(t *testing.T) {
	t.Parallel()
	t.Run("an actorless park keeps the checker", func(t *testing.T) {
		rig := parkedCheckRig(t)
		before := rig.rows(waitChild, "issue_suspend")
		rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: waitRoot, Rank: "U"})
		if got := rig.rows(waitChild, "issue_suspend"); got != before {
			t.Fatalf("child suspends after an actorless park = %d, want %d while the child has an open checker", got, before)
		}
	})
	for _, bound := range []bool{false, true} {
		name := "ordinary wake"
		if bound {
			name = "final bound"
		}
		t.Run(name, func(t *testing.T) {
			rig := parkedCheckRig(t)
			wake := rig.now.Add(time.Hour)
			rig.report(waitChild, 1, "pending", parkedPending, &wake)
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog",
				Title: waitRoot, Rank: "U", PersonActor: "smoke", StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != waitRoot || got.Phase != phase.Done {
				t.Fatalf("ancestor stop left %s at %s, stopped by %q; want done, stopped by %s", got.Key, got.Phase, got.StoppedBy, waitRoot)
			}
			check := rig.check(waitChild)
			if !check.Open() || check.LookOpen || check.WakeAt == nil {
				t.Fatalf("check after the stop = %+v, want an open check waiting for another look", check)
			}
			starts := len(rig.lookStarts(waitChild))
			if bound {
				rig.now = check.BoundAt.Add(time.Second)
				rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
			} else {
				rig.now = *check.WakeAt
				rig.fact(intake.CheckWakeDue{Issue: waitChild, Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt})
			}
			if got := len(rig.lookStarts(waitChild)); got != starts {
				t.Fatalf("checker starts after stopped child's %s = %d, want %d", name, got, starts)
			}
		})
	}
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

	for _, tc := range []struct {
		name string
		ends func(rig *waitRig, check record.ProductionCheck)
		told func(rig *waitRig) string
	}{
		{name: "its checker's claim fails", ends: checkerClaimFails, told: (*waitRig).workerDied},
		{name: "its checker's start is held", ends: checkerStartHeld},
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
			if tc.told != nil {
				if told := tc.told(rig); !strings.Contains(told, "resume") {
					t.Fatalf("the notice of %s's look 1 that ended while parked = %q, want it to say the next look waits for the issue's resume", waitChild, told)
				}
			}
			if held := rig.controllerNotices(waitChild, string(record.ProductionCheckHeldNotice)); held != 0 {
				t.Fatalf("the end of %s's look 1 queued %d %s controller notices, want none", waitChild, held, record.ProductionCheckHeldNotice)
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

func takeMergeAndOpenCheck(t *testing.T, rig *waitRig, key string, number int, merge, head string) {
	t.Helper()
	takeMergeIssue(t, rig.pool, rig.engine, key, waitRepo, number, merge, head)
	rig.stands(key, phase.Verifying, "in_progress") // R47: only the architect uses testing/needs_review
	issue := rig.issue(key)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.openCheck(ctx, tx, issue, record.Merge{Repo: waitRepo, Number: number, SHA: merge}, false)
	})
}

const parkGrandchild = "LEGION-210"

func controllersOwnMove(t *testing.T, seq int64, key, status, role string, rights bool, ancestors ...string) intake.DispatchIssue {
	t.Helper()
	payload := map[string]any{"key": key, "title": key, "status": status, "rank": "V", "labels": []string{}, "resolved_repo": waitRepo,
		"changed": []string{"status"}, "ancestors": append([]string{}, ancestors...), "thread_logins": []string{}}
	if len(ancestors) > 0 {
		payload["parent"] = ancestors[0]
	}
	if rights {
		payload["status_rights"] = true
	}
	if role != "" {
		payload["status_role"] = role
	}
	raw, err := json.Marshal(map[string]any{"id": 900 + seq, "seq": seq, "issue_key": key, "type": "issue.updated", "notify": true,
		"actor": map[string]any{"kind": "session", "id": "ses-controller"}, "created_at": waitMergedAt.Add(time.Duration(seq) * time.Minute), "payload": payload})
	if err != nil {
		t.Fatal(err)
	}
	fact, unread, err := intake.DecodeDispatchEvent("LEGION", key, raw)
	if err != nil || len(unread) != 0 {
		t.Fatalf("decode the controller's %s of %s: %v (unread %v)", status, key, err, unread)
	}
	return fact.(intake.DispatchIssue)
}

type heldParkRig struct {
	*waitRig
	checker, worker claim.Token
}

func newHeldParkRig(t *testing.T) *heldParkRig {
	t.Helper()
	rig := parkedCheckRig(t)
	parent := waitChild
	seedAt(t, rig.pool, record.Issue{Key: parkGrandchild, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo, Tree: waitRoot, Project: "LEGION",
		Title: parkGrandchild, Parent: &parent, Phase: phase.Implementing, Generation: waitGeneration, Status: "in_progress", DispatchStatus: "in_progress",
		Rank: "W", LastDispatchSeq: 1}, phase.Implementing)
	return &heldParkRig{waitRig: rig, checker: seedPhaseWorker(t, rig.pool, waitChild, claim.RoleTester, ""),
		worker: seedPhaseWorker(t, rig.pool, parkGrandchild, claim.RoleImplementer, "")}
}

func (r *heldParkRig) releases(issue string, token claim.Token) (ends []int64, fence int64, starts []int64) {
	r.t.Helper()
	var role claim.Role
	if err := r.pool.QueryRow(r.t.Context(), `select role, stopped_start_row from claims where token = $1`, string(token)).Scan(&role, &fence); err != nil {
		r.t.Fatalf("read the claim %s: %v", token, err)
	}
	for _, row := range issueOutboxOf(r.t, r.pool, issue, "supervise") {
		request := decodeSupervise(r.t, row)
		switch {
		case request.Role != role:
		case request.Op == "end_session" && request.Release:
			ends = append(ends, row.id)
		case request.Op == "start":
			starts = append(starts, row.id)
		}
	}
	return ends, fence, starts
}

func (r *heldParkRig) wantHeld(how string) {
	r.t.Helper()
	got := r.issue(waitChild)
	ends, fence, starts := r.releases(waitChild, r.checker)
	if got.StoppedBy != waitChild || got.Phase != phase.Verifying || got.Status != "backlog" || len(ends) != 1 {
		r.t.Fatalf("%s left %s at %s/%s, stopped by %q, its checker's release ends %v; want it parked in verifying, stopped by itself, its checker released once",
			how, waitChild, got.Phase, got.Status, got.StoppedBy, ends)
	}
	if fence != ends[0] || len(starts) == 0 || slices.Max(starts) > fence {
		r.t.Fatalf("%s left %s's checker with the stop fence %d and starts %v; want the fence at its release end %d and each older start at or below it",
			how, waitChild, fence, starts, ends[0])
	}
	if got := r.issue(parkGrandchild); got.StoppedBy != waitChild || record.InWorkflow(got) {
		r.t.Fatalf("%s left %s at %s/%s, stopped by %q; want it out of the workflow, marked by %s's stop", how, parkGrandchild, got.Phase, got.Status, got.StoppedBy, waitChild)
	}
	if ends, fence, _ := r.releases(parkGrandchild, r.worker); len(ends) != 1 || fence != ends[0] {
		r.t.Fatalf("%s left %s's implementer with release ends %v and stop fence %d; want one release end and the fence at it", how, parkGrandchild, ends, fence)
	}
}

func (r *heldParkRig) wantLeftStopped(how string) {
	r.t.Helper()
	if got := r.issue(waitChild); got.StoppedBy != waitChild || got.Phase == phase.Verifying || record.InWorkflow(got) {
		r.t.Fatalf("%s left %s at %s/%s, stopped by %q; want it out of the workflow, not parked in verifying, stopped by itself",
			how, waitChild, got.Phase, got.Status, got.StoppedBy)
	}
	if got := r.issue(parkGrandchild); got.StoppedBy != waitChild || record.InWorkflow(got) {
		r.t.Fatalf("%s left %s at %s/%s, stopped by %q; want it out of the workflow, marked by %s's stop", how, parkGrandchild, got.Phase, got.Status, got.StoppedBy, waitChild)
	}
	if ends, fence, _ := r.releases(parkGrandchild, r.worker); len(ends) != 1 || fence != ends[0] {
		r.t.Fatalf("%s left %s's implementer with release ends %v and stop fence %d; want one release end and the fence at it", how, parkGrandchild, ends, fence)
	}
}

func TestAControllersOwnDispatchParkOfAVerifyingIssueHoldsItsStop(t *testing.T) {
	t.Parallel()
	t.Run("the controller's own backlog", func(t *testing.T) {
		t.Parallel()
		rig := newHeldParkRig(t)
		rig.fact(controllersOwnMove(t, 2, waitChild, "backlog", "controller", true, waitRoot))
		rig.wantHeld("the controller's own backlog")
	})
	t.Run("control: the controller's backlog through the daemon", func(t *testing.T) {
		t.Parallel()
		rig := newHeldParkRig(t)
		rig.controllerMoves("backlog", 2)
		rig.wantHeld("the controller's backlog through the daemon")
	})
	t.Run("control: the same backlog without the role Dispatch checked", func(t *testing.T) {
		t.Parallel()
		rig := newHeldParkRig(t)
		rig.fact(controllersOwnMove(t, 2, waitChild, "backlog", "", true, waitRoot))
		rig.wantLeftStopped("a session's backlog without status_role")
		for _, key := range []string{waitChild, parkGrandchild} {
			if got := statusWrites(t, rig.pool, key); len(got) != 0 {
				t.Fatalf("a session's backlog without status_role queued the status writes %+v for %s, want none: Dispatch's backlog stands", got, key)
			}
		}
	})
	t.Run("the controller's own backlog of a running root", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Testing, "testing")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		rig.fact(controllersOwnMove(t, 2, waitRoot, "backlog", "controller", true))
		for _, key := range []string{waitRoot, waitChild} {
			if got := rig.issue(key); got.StoppedBy != waitRoot || record.InWorkflow(got) {
				t.Fatalf("the controller's own backlog of %s left %s at %s/%s, stopped by %q; want it out of the workflow, stopped by %s",
					waitRoot, key, got.Phase, got.Status, got.StoppedBy, waitRoot)
			}
		}
		if told := noticesOf(t, rig.pool, waitRoot, "status-reasserted"); len(told) != 0 {
			t.Fatalf("the controller's own backlog of %s told %d status-reasserted notices, want none", waitRoot, len(told))
		}
	})
	t.Run("control: the controller's own in_progress of a running root", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Testing, "testing")
		rig.fact(controllersOwnMove(t, 2, waitRoot, "in_progress", "controller", false))
		if got := rig.issue(waitRoot); got.StoppedBy != "" || got.Phase != phase.Testing {
			t.Fatalf("the controller's own in_progress left %s at %s/%s, stopped by %q; want it kept testing, with no stop", waitRoot, got.Phase, got.Status, got.StoppedBy)
		}
		if got := rig.issue(waitRoot); got.Status != "testing" || got.DispatchStatus != "in_progress" || got.LastDispatchSeq != 2 {
			t.Fatalf("the controller's own in_progress left %s with status %q and Dispatch status %q at sequence %d; want testing kept, Dispatch's in_progress recorded at 2",
				waitRoot, got.Status, got.DispatchStatus, got.LastDispatchSeq)
		}
		if got := statusWrites(t, rig.pool, waitRoot); len(got) != 0 {
			t.Fatalf("the controller's own in_progress of %s queued the status writes %+v, want none: Dispatch's in_progress stands", waitRoot, got)
		}
	})
	t.Run("the controller's own todo of the stopped child", func(t *testing.T) {
		t.Parallel()
		rig := newHeldParkRig(t)
		rig.fact(controllersOwnMove(t, 2, waitChild, "backlog", "controller", true, waitRoot))
		rig.fact(controllersOwnMove(t, 3, waitChild, "todo", "controller", true, waitRoot))
		if got := rig.issue(waitChild); got.StoppedBy != "" || got.Phase != phase.Verifying || got.Status != "in_progress" { // R47: only the architect uses testing/needs_review
			t.Fatalf("the controller's own todo of %s left it at %s/%s, stopped by %q; want it verifying again, its stop cleared", waitChild, got.Phase, got.Status, got.StoppedBy)
		}
		if got := rig.issue(parkGrandchild); got.StoppedBy != waitChild {
			t.Fatalf("the controller's own todo of %s left %s stopped by %q, want %s's stop kept until its own todo", waitChild, parkGrandchild, got.StoppedBy, waitChild)
		}
		if told := noticesOf(t, rig.pool, waitChild, "status-reasserted"); len(told) != 0 {
			t.Fatalf("the controller's own todo of %s told %d status-reasserted notices, want none", waitChild, len(told))
		}
	})
	t.Run("control: the controller's own todo of the stopped root", func(t *testing.T) {
		t.Parallel()
		rig := newHeldParkRig(t)
		rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: waitRoot, Rank: "U",
			PersonActor: "smoke", StatusChanged: true})
		if got := rig.issue(waitRoot); got.StoppedBy != waitRoot {
			t.Fatalf("premise: the person's backlog of %s left it stopped by %q", waitRoot, got.StoppedBy)
		}
		rig.fact(controllersOwnMove(t, 3, waitRoot, "todo", "controller", false))
		if got := rig.issue(waitRoot); got.StoppedBy != waitRoot {
			t.Fatalf("the controller's own todo of the stopped root %s left it stopped by %q, want its stop kept: a root resumes on a person's todo", waitRoot, got.StoppedBy)
		}
		rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 4, Type: "issue.updated", Status: "todo", Title: waitRoot, Rank: "U",
			PersonActor: "smoke", StatusChanged: true})
		if got := rig.issue(waitRoot); got.StoppedBy != "" {
			t.Fatalf("a person's todo of %s after the controller's left it stopped by %q, want its stop cleared", waitRoot, got.StoppedBy)
		}
	})
}
