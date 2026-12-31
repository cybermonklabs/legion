package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestALastLookThatEndsWhileItsIssueIsParkedStartsAgainAtTheResume(t *testing.T) {
	t.Parallel()
	lookBound := func(rig *waitRig, check record.ProductionCheck) {
		rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	}
	for _, tc := range []struct {
		name string
		ends func(rig *waitRig, check record.ProductionCheck)
		told func(rig *waitRig) string
	}{
		{name: "its look bound ends it", ends: lookBound},
		{name: "its checker reports pending", ends: func(rig *waitRig, check record.ProductionCheck) {
			rig.report(waitChild, check.Looks, "pending", "the requirement is still unobserved", nil)
		}},
		{name: "its checker's claim fails", ends: checkerClaimFails, told: (*waitRig).workerDied},
		{name: "its checker's start is held", ends: checkerStartHeld},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			mustTake(t, "the first look is pending", rig.report(waitChild, 1, "pending", parkedPending, nil))
			rig.lastLook(waitChild)
			rig.controllerMoves("backlog", 2)
			rig.stands(waitChild, phase.Verifying, "backlog")
			check := rig.check(waitChild)
			tc.ends(rig, check)
			if got := rig.check(waitChild); !got.Open() || got.LookOpen || got.Looks != check.Looks {
				t.Fatalf("the check of %s after its last look %d ended while parked = %+v, want it open with no look: the resume starts what is left", waitChild, check.Looks, got)
			}
			bound := check.BoundAt.UTC().Format(time.RFC3339)
			if tc.told != nil {
				if told := tc.told(rig); !strings.Contains(told, "resume") || strings.Contains(told, "not run") || strings.Contains(told, "not_run") || strings.Contains(told, bound) {
					t.Fatalf("the notice of %s's last look that ended while parked = %q, want it to say the look starts again at the resume, not that the check closes as not run or retries at its past bound %s",
						waitChild, told, bound)
				}
			}
			if held := rig.controllerNotices(waitChild, string(record.ProductionCheckHeldNotice)); held != 0 {
				t.Fatalf("the end of %s's last look queued %d %s controller notices, want none", waitChild, held, record.ProductionCheckHeldNotice)
			}
			looks := len(rig.lookStarts(waitChild))
			rig.controllerMoves("todo", 3)
			rig.stands(waitChild, phase.Verifying, "in_progress")
			wake, says := check.LastWakeKind, "woken by the bound: "
			if got := rig.check(waitChild); !got.LookOpen || got.Looks != check.Looks+1 || !got.Last || got.LastWakeKind != wake {
				t.Fatalf("the check of %s at its resume = %+v, want its last look %d open, woken by %s", waitChild, got, check.Looks+1, wake)
			}
			starts := rig.lookStarts(waitChild)
			if len(starts) != looks+1 {
				t.Fatalf("look starts of %s at its resume = %d, want %d", waitChild, len(starts), looks+1)
			}
			if task := starts[len(starts)-1].Task; !strings.Contains(task, says) || strings.Contains(task, "closed as not run") {
				t.Fatalf("the task of the look %s's resume started = %q, want it %s, and no word of a close as not run", waitChild, task, says)
			}
		})
	}
}

// The old controller path left verifying parks with no stop. Seed that stored
// state because a controller's park now always records one.
func (r *waitRig) legacyPark(key, status string, seq int64) {
	r.t.Helper()
	onStored(r.t, r.pool, r.engine, key, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
		if err := r.engine.store.DropStatusWrites(ctx, tx, key); err != nil {
			return err
		}
		if err := r.engine.store.EndFlowRun(ctx, tx, issue, r.now, status); err != nil {
			return err
		}
		issue.Status, issue.DispatchStatus, issue.LastDispatchSeq = status, status, seq
		return r.engine.WriteIssue(ctx, tx, issue)
	})
	if got := r.issue(key); !record.VerificationParked(got) || got.Status != status || got.StoppedBy != "" {
		r.t.Fatalf("%s: want legacy verifying/%s with no stop, got %s/%s stopped by %q", key, status, got.Phase, got.Status, got.StoppedBy)
	}
}

func lateResult(t *testing.T, key string, seq int64) intake.Fact {
	t.Helper()
	event, err := json.Marshal(map[string]any{"id": seq, "issue_key": key, "seq": seq, "notify": true, "type": "result.recorded",
		"created_at": time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC), "actor": map[string]string{"kind": "user", "id": "a-checker"},
		"payload": map[string]string{"result_id": "result-late", "check_block_id": "c-after", "verdict": "fail", "check_issue": key, "issue": key}})
	if err != nil {
		t.Fatal(err)
	}
	fact, unread, err := intake.DecodeDispatchEvent("LEGION", key, event)
	result, ok := fact.(intake.DispatchResultChanged)
	if err != nil || len(unread) != 0 || !ok || result.Seq != seq || result.Verdict != "fail" || !result.RecordsOwnCheck() {
		t.Fatalf("Dispatch's result.recorded of %s at seq %d decodes to %+v (unread %v, error %v), want the fail of check c-after recorded on its own check",
			key, seq, fact, unread, err)
	}
	return result
}

func TestAParkedChecksLookIsNotStrandedWhenItsIssueLeavesWithoutAResume(t *testing.T) {
	t.Parallel()
	lastLookEndedIn := func(parkedIn string) func(rig *waitRig) {
		return func(rig *waitRig) {
			rig.lastLook(waitChild)
			rig.legacyPark(waitChild, parkedIn, 2)
			check := rig.check(waitChild)
			rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
		}
	}
	lastLookEnded := lastLookEndedIn("backlog")
	reopenedByAResult := func(rig *waitRig) {
		rig.lastLook(waitChild)
		rig.report(waitChild, 2, "pending", "the check is due after the bound", nil)
		rig.legacyPark(waitChild, "backlog", 2)
		if closed := rig.check(waitChild); closed.Open() || closed.Outcome != record.CheckNotRun {
			rig.t.Fatalf("the check of %s after its last look's pending report = %+v, want it closed as not run: the premise of a result that opens it", waitChild, closed)
		}
		looks := len(rig.lookStarts(waitChild))
		rig.fact(lateResult(rig.t, waitChild, 50))
		if got := rig.check(waitChild); !got.Open() || got.LookOpen || got.RelookSeq != 50 || got.LastWakeKind != wakeResult || len(rig.lookStarts(waitChild)) != looks {
			rig.t.Fatalf("Dispatch's result at seq 50 while %s is parked left check %+v and %d look starts, want it open for the result and no look started (%d)",
				waitChild, got, len(rig.lookStarts(waitChild)), looks)
		}
	}
	wakeAndBoundCameDue := func(rig *waitRig) {
		wake := rig.now.Add(3 * time.Hour)
		rig.report(waitChild, 1, "pending", parkedPending, &wake)
		rig.legacyPark(waitChild, "backlog", 2)
		check := rig.check(waitChild)
		if check.WakeAt == nil {
			rig.t.Fatalf("the legacy park lost %s's pending check wake", waitChild)
		}
		rig.now = *check.WakeAt
		rig.fact(intake.CheckWakeDue{Issue: waitChild, Look: 1, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt, Reason: parkedPending})
		rig.now = check.BoundAt.Add(time.Second)
		rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
	}
	for _, tc := range []struct {
		name, kind, status                             string
		session, standsAfter                           string
		claimed, daemon, unattributed, stops, byResult bool
		parks                                          func(rig *waitRig)
	}{
		{name: "its last look ended, then a person's done", kind: "issue.closed", status: "done", parks: lastLookEnded},
		{name: "its last look ended, then Dispatch confirmed the daemon's close", kind: "issue.closed", status: "done", daemon: true,
			parks: lastLookEnded},
		{name: "its last look ended, then a person's triage", kind: "issue.updated", status: "triage", parks: lastLookEnded, stops: true},
		{name: "its last look ended, then a person's icebox", kind: "issue.updated", status: "icebox", parks: lastLookEnded, stops: true},
		{name: "its last look ended parked in icebox, then a person's backlog", kind: "issue.updated", status: "backlog", parks: lastLookEndedIn("icebox"), stops: true},
		{name: "look 1's wake and its bound came due, then a person's done", kind: "issue.closed", status: "done", parks: wakeAndBoundCameDue},
		{name: "its last look ended, then an unattributed done", kind: "issue.closed", status: "done", parks: lastLookEnded, unattributed: true},
		{name: "its last look ended, then an unattributed triage", kind: "issue.updated", status: "triage", parks: lastLookEnded, unattributed: true},
		{name: "its last look ended, then an unattributed icebox", kind: "issue.updated", status: "icebox", parks: lastLookEnded, unattributed: true},
		{name: "its last look ended parked in icebox, then an unattributed backlog", kind: "issue.updated", status: "backlog", parks: lastLookEndedIn("icebox"), unattributed: true},
		{name: "a result opened it after a not-run close, then an unattributed done", kind: "issue.closed", status: "done", parks: reopenedByAResult, unattributed: true,
			byResult: true},
		{name: "look 1's wake and its bound came due, then an unattributed done", kind: "issue.closed", status: "done", parks: wakeAndBoundCameDue, unattributed: true},
		{name: "its last look ended, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: lastLookEnded},
		{name: "its last look ended, then a person's testing", kind: "issue.updated", status: "testing", parks: lastLookEnded},
		{name: "its last look ended, then a person's needs_review", kind: "issue.updated", status: "needs_review", parks: lastLookEnded},
		{name: "its last look ended, then a person's retro", kind: "issue.updated", status: "retro", parks: lastLookEnded},
		{name: "its last look ended, then a person's todo, which stands in Dispatch", kind: "issue.updated", status: "todo", standsAfter: PhaseStatus(phase.Verifying),
			parks: lastLookEnded},
		{name: "a result opened it after a not-run close, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: reopenedByAResult,
			byResult: true},
		{name: "look 1's wake and its bound came due, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: wakeAndBoundCameDue},
		{name: "its last look ended, then an in_progress of a session that claims no tree", kind: "issue.updated", status: "in_progress", session: "ses-outside",
			parks: lastLookEnded},
		{name: "its last look ended, then a retro of a session that claims no tree", kind: "issue.updated", status: "retro", session: "ses-outside",
			parks: lastLookEnded},
		{name: "its last look ended, then a todo of a session that claims no tree, which stands in Dispatch", kind: "issue.updated", status: "todo", session: "ses-outside",
			standsAfter: PhaseStatus(phase.Verifying), parks: lastLookEnded},
		{name: "control: its last look ended, then an in_progress of a session that claims the tree", kind: "issue.updated", status: "in_progress",
			session: "ses-claimed", claimed: true, parks: lastLookEnded},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			tc.parks(rig)
			if tc.claimed {
				token, err := claim.NewToken("legion", waitRoot, claim.RoleArchitect)
				if err != nil {
					t.Fatal(err)
				}
				seedClaimSessionAs(t, rig.pool, token, claim.RoleArchitect, tc.session)
			}
			parked := rig.issue(waitChild)
			if got := rig.check(waitChild); !got.Open() || got.LookOpen {
				t.Fatalf("the parked check of %s = %+v, want it open with no look", waitChild, got)
			}
			looks, statusRows := len(rig.lookStarts(waitChild)), rig.rows(waitChild, "dispatch_status")
			change := intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session, DaemonActor: tc.daemon, StatusChanged: true}
			if !tc.daemon && !tc.unattributed && tc.session == "" {
				change.PersonActor = "a-person"
			}
			if tc.daemon {
				rig.fact(change)
			} else {
				rig.observe(change)
			}
			left := rig.issue(waitChild)
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("status writes for %s after %s = %d, want no reassertion", waitChild, tc.name, got)
			}
			if tc.claimed {
				if !record.VerificationParked(left) || left.Status != parked.Status || len(rig.lookStarts(waitChild)) != looks {
					t.Fatalf("%s after %s stands at %s with status %s and %d look starts, want it still parked in %s with %d",
						waitChild, tc.name, left.Phase, left.Status, len(rig.lookStarts(waitChild)), parked.Status, looks)
				}
				if got := rig.rows(waitChild, "dispatch_status"); got != statusRows {
					t.Fatalf("%s status rows after %s = %d, want %d", waitChild, tc.name, got, statusRows)
				}
				return
			}
			stands := cmp.Or(tc.standsAfter, tc.status)
			if left.Status != stands || record.VerificationParked(left) {
				t.Fatalf("%s after %s stands at %s with status %s, want status %s, out of its park", waitChild, tc.name, left.Phase, left.Status, stands)
			}
			if tc.stops {
				if got := len(rig.lookStarts(waitChild)); got != looks || left.StoppedBy != waitChild {
					t.Fatalf("after %s, %s has %d looks and is stopped by %q; want %d looks and its own stop", tc.name, waitChild, got, left.StoppedBy, looks)
				}
				return
			}
			if got := len(rig.lookStarts(waitChild)); got != looks+1 {
				t.Fatalf("look starts of %s once it left its park without a resume = %d, want %d: the checker starts again; the check is %+v",
					waitChild, got, looks+1, rig.check(waitChild))
			}
			if got := rig.check(waitChild); tc.byResult && (got.RelookSeq != 50 || got.LastWakeKind != wakeResult) {
				t.Fatalf("the look of %s after %s = %+v, want the look that Dispatch's result at seq 50 named", waitChild, tc.name, got)
			}
			if got := rig.rows(waitChild, "dispatch_status"); got != statusRows {
				t.Fatalf("%s status rows after %s = %d, want %d: the daemon writes no status over the person's or session's write",
					waitChild, tc.name, got, statusRows)
			}
		})
	}
}

func TestARecordedVerificationStopRetainsAResultUntilAuthorizedTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, status, person, session string
	}{
		{name: "a person's display move", kind: "issue.updated", status: "in_progress", person: "a-person"},
		{name: "a session that claims no tree writes todo", kind: "issue.updated", status: "todo", session: "ses-outside"},
		{name: "a person's close", kind: "issue.closed", status: "done", person: "a-person"},
		{name: "a person's icebox", kind: "issue.updated", status: "icebox", person: "a-person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			check := rig.check(waitChild)
			rig.controllerMoves("backlog", 2)
			if got := rig.issue(waitChild); !record.VerificationParked(got) || got.StoppedBy != waitChild {
				t.Fatalf("controller's park left %s at %s/%s stopped by %q; want a marked verification stop",
					waitChild, got.Phase, got.Status, got.StoppedBy)
			}
			starts := len(superviseRowsOf(t, rig.pool, waitChild, "start"))
			wake := rig.now.Add(time.Hour)
			mustTake(t, "the pending check report", rig.fact(intake.CheckReport{Issue: waitChild, Look: check.Looks, OpenedAt: check.OpenedAt,
				Verdict: "pending", Summary: parkedPending, ResultFloor: 50, WakeAt: &wake}))
			before := rig.check(waitChild)
			if !before.Open() || before.LookOpen || before.ResultFloor != 50 || before.WakeAt == nil {
				t.Fatalf("the held look left check %+v, want the report receipt and wake retained with no running look", before)
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot,
				Rank: "V", ActorSession: tc.session, PersonActor: tc.person, StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != waitChild {
				t.Fatalf("%s after %s is stopped by %q, want the child's stop retained", waitChild, tc.name, got.StoppedBy)
			}
			rig.now = *before.WakeAt
			rig.fact(intake.CheckWakeDue{Issue: waitChild, OpenedAt: before.OpenedAt, Look: before.Looks, WakeAt: *before.WakeAt, Reason: parkedPending})
			if tc.kind == "issue.closed" {
				rig.stands(waitChild, phase.Done, "done")
				if got := rig.check(waitChild); !got.Open() || !got.LookOpen || got.Looks != before.Looks+1 ||
					got.ResultFloor != before.ResultFloor || got.LastWakeKind != wakeNamed || got.LastWakeDetail != parkedPending ||
					len(superviseRowsOf(t, rig.pool, waitChild, "start")) != starts+1 {
					t.Fatalf("check after a person's close = %+v, want exactly one look for its retained result", got)
				}
				return
			}
			if got := len(superviseRowsOf(t, rig.pool, waitChild, "start")); got != starts {
				t.Fatalf("starts after %s = %d, want %d while the stop holds", tc.name, got, starts)
			}
			if got := rig.check(waitChild); got.LookOpen || got.Looks != before.Looks ||
				got.ResultFloor != before.ResultFloor || got.LastWakeKind != before.LastWakeKind || got.LastWakeDetail != before.LastWakeDetail {
				t.Fatalf("the check after %s = %+v, want the received result %+v retained without another look", tc.name, got, before)
			}
			if record.OutOfWorkflow(tc.status) {
				return
			}
			rig.now = before.BoundAt.Add(time.Second)
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 4, Type: "issue.updated", Status: "todo", Title: waitChild, Parent: waitRoot,
				Rank: "V", PersonActor: "a-person", StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != "" || got.Phase != phase.Verifying || got.Status != PhaseStatus(phase.Verifying) {
				t.Fatalf("person todo left %s at %s/%s stopped by %q, want verifying and no stop", waitChild, got.Phase, got.Status, got.StoppedBy)
			}
			if got := rig.check(waitChild); !got.LookOpen || got.Looks != before.Looks+1 || got.ResultFloor != before.ResultFloor ||
				len(superviseRowsOf(t, rig.pool, waitChild, "start")) != starts+1 {
				t.Fatalf("check after authorized todo = %+v, want exactly one look for its retained result", got)
			}
		})
	}
}

func TestARecordedVerificationStopHoldsALateResultUntilAuthorizedTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, kind, status, person, session string
	}{
		{name: "a person's display move", kind: "issue.updated", status: "in_progress", person: "a-person"},
		{name: "a session that claims no tree writes todo", kind: "issue.updated", status: "todo", session: "ses-outside"},
		{name: "a person's close", kind: "issue.closed", status: "done", person: "a-person"},
		{name: "a person's icebox", kind: "issue.updated", status: "icebox", person: "a-person"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.lastLook(waitChild)
			rig.report(waitChild, 2, "pending", "the check is due after the bound", nil)
			rig.controllerMoves("backlog", 2)
			if got := rig.issue(waitChild); !record.VerificationParked(got) || got.StoppedBy != waitChild {
				t.Fatalf("controller's park left %s at %s/%s stopped by %q; want a marked verification stop",
					waitChild, got.Phase, got.Status, got.StoppedBy)
			}
			starts := len(superviseRowsOf(t, rig.pool, waitChild, "start"))
			if closed := rig.check(waitChild); closed.Open() || closed.Outcome != record.CheckNotRun {
				t.Fatalf("the check of %s after its last look's pending report = %+v, want it closed as not run: the premise of a late result", waitChild, closed)
			}
			rig.fact(lateResult(t, waitChild, 50))
			before := rig.check(waitChild)
			if !before.Open() || before.LookOpen || before.RelookSeq != 50 || before.LastWakeKind != wakeResult {
				t.Fatalf("the result after the controller's stop left check %+v, want the result at seq 50 with no running look", before)
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot,
				Rank: "V", ActorSession: tc.session, PersonActor: tc.person, StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != waitChild {
				t.Fatalf("%s after %s is stopped by %q, want the child's stop retained", waitChild, tc.name, got.StoppedBy)
			}
			if tc.kind == "issue.closed" {
				rig.stands(waitChild, phase.Done, "done")
				if got := rig.check(waitChild); !got.Open() || !got.LookOpen || got.Looks != before.Looks+1 ||
					got.RelookSeq != before.RelookSeq || got.LastWakeKind != wakeResult || got.LastWakeDetail != before.LastWakeDetail ||
					len(superviseRowsOf(t, rig.pool, waitChild, "start")) != starts+1 {
					t.Fatalf("check after a person's close = %+v, want exactly one look for its retained late result", got)
				}
				return
			}
			if got := len(superviseRowsOf(t, rig.pool, waitChild, "start")); got != starts {
				t.Fatalf("starts after %s = %d, want %d while the stop holds", tc.name, got, starts)
			}
			if got := rig.check(waitChild); got.LookOpen || got.Looks != before.Looks ||
				got.RelookSeq != before.RelookSeq || got.LastWakeKind != before.LastWakeKind || got.LastWakeDetail != before.LastWakeDetail {
				t.Fatalf("the check after %s = %+v, want the received result %+v retained without another look", tc.name, got, before)
			}
			if record.OutOfWorkflow(tc.status) {
				return
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 4, Type: "issue.updated", Status: "todo", Title: waitChild, Parent: waitRoot,
				Rank: "V", ResolvedRepo: waitRepo, ClaimKnown: true, PersonActor: "a-person", StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != "" || got.Phase != phase.Verifying || got.Status != PhaseStatus(phase.Verifying) {
				t.Fatalf("person todo left %s at %s/%s stopped by %q, want verifying and no stop", waitChild, got.Phase, got.Status, got.StoppedBy)
			}
			if got := rig.check(waitChild); !got.LookOpen || got.Looks != before.Looks+1 || got.RelookSeq != before.RelookSeq || got.LastWakeKind != wakeResult ||
				len(superviseRowsOf(t, rig.pool, waitChild, "start")) != starts+1 {
				t.Fatalf("check after authorized todo = %+v, want exactly one look for its retained result", got)
			}
		})
	}
}

func TestARecordedParkedRootRestartsItsCheckOnlyOnItsOwnPersonTodo(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, session, person string
		requester                     claim.Role
		changed, resumes, skipBacklog bool
	}{
		{name: "session in progress", status: "in_progress", session: "ses-outside", changed: true},
		{name: "session todo", status: "todo", session: "ses-outside", changed: true},
		{name: "controller todo", status: "todo", requester: claim.RoleController, changed: true},
		{name: "person testing", status: "testing", person: "a-person", changed: true},
		{name: "person edits the title while a session's unseen todo stands", status: "todo", person: "a-person"},
		{name: "controller todo after an unobserved backlog", status: "todo", requester: claim.RoleController, changed: true, skipBacklog: true},
		{name: "person todo", status: "todo", person: "a-person", changed: true, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, claim.RoleTester)
			rig.seedRoot(phase.Merging, "retro")
			takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
			rig.lastLook(waitRoot)
			if _, err := rig.pool.Exec(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
				values ('LEGION', $1, $2, 'admission')`, waitRoot, rig.now.Add(-time.Hour)); err != nil {
				t.Fatal(err)
			}
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U",
				DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2, StatusChanged: true})
			rig.stands(waitRoot, phase.Verifying, "backlog")
			check := rig.check(waitRoot)
			rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
			looks := len(rig.lookStarts(waitRoot))
			if looks == 0 || !rig.check(waitRoot).Open() {
				t.Fatal("the parked root did not retain an open production check")
			}
			assertObserved := func(seq int64, local, remote string, starts int) {
				t.Helper()
				got := rig.issue(waitRoot)
				if got.Phase != phase.Verifying || got.Status != local || got.DispatchStatus != remote || got.LastDispatchSeq != seq {
					t.Errorf("sequence %d has phase %s, local status %q, Dispatch status %q, saved sequence %d; want verifying, %q, %q, %d",
						seq, got.Phase, got.Status, got.DispatchStatus, got.LastDispatchSeq, local, remote, seq)
				}
				var open, resumed int
				if err := rig.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where began_by = 'resume')
					from flow_runs where project = 'LEGION' and issue = $1 and ended_at is null`, waitRoot).Scan(&open, &resumed); err != nil {
					t.Fatal(err)
				}
				if newLooks := len(rig.lookStarts(waitRoot)) - looks; newLooks != starts || open != starts || resumed != starts {
					t.Errorf("sequence %d started %d additional check looks and has %d open flow runs (%d resumed), want %d of each",
						seq, newLooks, open, resumed, starts)
				}
			}
			apply := func(seq int64, status, session, person string, requester claim.Role, changed bool) {
				t.Helper()
				mustTake(t, "the Dispatch status observation", rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: seq,
					Type: "issue.updated", Status: status, Title: "root", Rank: "U", ActorSession: session, PersonActor: person,
					Requester: requester, DaemonActor: requester == claim.RoleController, StatusChanged: changed}))
			}
			apply(3, tc.status, tc.session, tc.person, tc.requester, tc.changed)
			if tc.resumes {
				assertObserved(3, "in_progress", "todo", 1) // R47: only the architect uses testing/needs_review
			} else {
				assertObserved(3, "backlog", tc.status, 0)
				restarted := newWaitRigOn(t, rig.pool, claim.RoleTester)
				restarted.now, restarted.facts = rig.now, rig.facts
				rig = restarted
				rig.fact(intake.DaemonBooted{Boot: 2})
				assertObserved(3, "backlog", tc.status, 0)
				if !tc.skipBacklog {
					apply(4, "backlog", "", "a-person", "", true)
					assertObserved(4, "backlog", "backlog", 0)
				}
				apply(5, "todo", "", "a-person", "", true)
				assertObserved(5, "in_progress", "todo", 1) // R47: only the architect uses testing/needs_review
			}
		})
	}
}

func TestALegacyParkedRootRestartsItsCheckWhenAnOutsideSessionMovesIt(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
	rig.lastLook(waitRoot)
	rig.legacyPark(waitRoot, "backlog", 2)
	check := rig.check(waitRoot)
	rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	looks := len(rig.lookStarts(waitRoot))
	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "in_progress", Title: "root", Rank: "U",
		ActorSession: "ses-outside", StatusChanged: true})
	rig.stands(waitRoot, phase.Verifying, "in_progress")
	if got := len(rig.lookStarts(waitRoot)); got != looks+1 {
		t.Fatalf("look starts of %s after the move = %d, want %d; the check is %+v", waitRoot, got, looks+1, rig.check(waitRoot))
	}
}

func TestAStatusAPersonGaveAVerifyingIssueOutOfItsParkStands(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		todoFirst bool
	}{
		{name: "a person's needs_review out of the park"},
		{name: "a todo out of the park, then a person's needs_review", todoFirst: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.legacyPark(waitChild, "backlog", 2)
			seq := int64(3)
			move := func(status string) {
				rig.observe(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: status, Title: waitChild,
					Parent: waitRoot, Rank: "V", PersonActor: "a-person", StatusChanged: true})
			}
			if tc.todoFirst {
				move("todo")
				rig.stands(waitChild, phase.Verifying, PhaseStatus(phase.Verifying))
				seq++
			}
			move("needs_review")
			rig.stands(waitChild, phase.Verifying, "needs_review")
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("status writes for %s after %s = %d, want no reassertion", waitChild, tc.name, got)
			}
			rig.ranOut(waitChild, "dispatch_status")
			rig.fact(intake.ControllerTick{})
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 || rig.issue(waitChild).Status != "needs_review" {
				t.Fatalf("after the controller tick %s stands with status %s and %d writes of %s, want the person's needs_review standing and none",
					waitChild, rig.issue(waitChild).Status, got, PhaseStatus(phase.Verifying))
			}
			rig.fact(intake.DaemonBooted{Boot: 2})
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: seq + 1, Status: "needs_review", Title: waitChild, Parent: waitRoot, Rank: "V", Observed: true})
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 || rig.issue(waitChild).Status != "needs_review" {
				t.Fatalf("after a restart and the issue reconcile's read %s stands with status %s and %d writes of %s, want the person's needs_review standing and none",
					waitChild, rig.issue(waitChild).Status, got, PhaseStatus(phase.Verifying))
			}
		})
	}
}

func checkerClaimFails(rig *waitRig, _ record.ProductionCheck) {
	rig.fact(intake.ClaimFailed{Issue: waitChild, Role: claim.RoleTester, Reason: "the pod was evicted"})
}

func checkerStartHeld(rig *waitRig, check record.ProductionCheck) {
	rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "the pod cannot start.", OpenedAt: check.OpenedAt})
}

func (r *waitRig) workerDied() string {
	r.t.Helper()
	notices := noticesOfKind(r.t, r.pool, waitChild, "worker-died")
	if len(notices) == 0 {
		return ""
	}
	return notices[len(notices)-1].Reason
}
