package workflow

import (
	"context"
	"encoding/json"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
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

// waitAsAnEarlierRelease leaves the issue's check as a release before SAMI-1 left it after a pending
// report: look 1 ended, and its next look named at wake. The daemon names no such wake now.
func (r *waitRig) waitAsAnEarlierRelease(issue string, wake time.Time) record.ProductionCheck {
	r.t.Helper()
	check := r.check(issue)
	check.LookOpen, check.WakeAt = false, &wake
	seedRecord(r.t, r.pool, func(tx pgx.Tx) error {
		return record.NewStore().PutProductionCheck(r.t.Context(), tx, check)
	})
	return r.check(issue)
}

func (r *waitRig) parkedWithAWake() record.ProductionCheck {
	r.t.Helper()
	wake := r.now.Add(3 * time.Hour)
	r.waitAsAnEarlierRelease(waitChild, wake)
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
	t.Run("ordinary wake", func(t *testing.T) {
		rig := parkedCheckRig(t)
		rig.waitAsAnEarlierRelease(waitChild, rig.now.Add(time.Hour))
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
		rig.now = *check.WakeAt
		rig.fact(intake.CheckWakeDue{Issue: waitChild, Look: check.Looks, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt})
		if got := len(rig.lookStarts(waitChild)); got != starts {
			t.Fatalf("checker starts after stopped child's ordinary wake = %d, want %d", got, starts)
		}
	})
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
	if after.Looks != before.Looks || after.LookOpen || (after.Open() != before.Open() && after.Outcome != record.CheckNotRun) {
		r.t.Fatalf("the check of %s after %s while parked = %+v, want no look started and the check as it was or closed as not run: %+v", waitChild, what, after, before)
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
			if got := rig.check(waitChild); got.Open() || got.Outcome != record.CheckNotRun || got.LookOpen || got.Looks != 1 {
				t.Fatalf("the check of %s after look 1 ended while parked = %+v, want it closed as not run at look 1", waitChild, got)
			}
			if tc.told != nil {
				if told := tc.told(rig); !strings.Contains(told, "closed as not run") || strings.Contains(told, "resume") {
					t.Fatalf("the notice of %s's look 1 that ended while parked = %q, want it to say the check closed, and promise no later look", waitChild, told)
				}
			}
			if held := rig.controllerNotices(waitChild, string(record.ProductionCheckHeldNotice)); held != 0 {
				t.Fatalf("the end of %s's look 1 queued %d %s controller notices, want none", waitChild, held, record.ProductionCheckHeldNotice)
			}
		})
	}
}

func takeMergeAndOpenCheck(t *testing.T, rig *waitRig, key string, number int, merge, head string) {
	t.Helper()
	takeMergeIssue(t, rig.pool, rig.engine, key, waitRepo, number, merge, head)
	rig.stands(key, phase.Verifying, "in_progress") // R47: only the architect uses testing/needs_review
	issue := rig.issue(key)
	factTx(t, rig.pool, rig.engine, func(ctx context.Context, tx pgx.Tx) error {
		return rig.engine.openLook(ctx, tx, issue, record.Merge{Repo: waitRepo, Number: number, SHA: merge})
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
