package workflow

import (
	"cmp"
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestALateResultThatCameWhileParkedOpensItsLookOnceTheIssueResumes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		verdict string
		reads   []dispatch.CheckBlock
	}{
		{name: "a failing result", verdict: "fail", reads: []dispatch.CheckBlock{failing("c-after", waitChildMerge)}},
		{name: "a passing result", verdict: "pass", reads: []dispatch.CheckBlock{passing("c-after", waitChildMerge)}},
		{name: "a passing result beside a check with no result", verdict: "pass",
			reads: []dispatch.CheckBlock{passing("c-after", waitChildMerge), noResult("c-live", waitChildMerge)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.lastLook(waitChild)
			rig.report(waitChild, 2, "pending", "the check is due after the bound", nil)
			if check := rig.check(waitChild); check.Open() || check.Outcome != record.CheckNotRun {
				t.Fatalf("the check of %s after its last look's pending = %+v, want it closed as not run", waitChild, check)
			}
			rig.controllerMoves("backlog", 2)
			rig.stands(waitChild, phase.Verifying, "backlog")
			rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: tc.verdict})
			looks := len(rig.lookStarts(waitChild))

			rig.controllerMoves("todo", 3)
			rig.stands(waitChild, phase.Verifying, "testing")
			if check := rig.check(waitChild); !check.Open() || !check.LookOpen || check.Looks != 3 || !check.Last || check.RelookSeq != 50 || check.LastWakeKind != wakeResult {
				t.Fatalf("the check of %s at its resume = %+v, want its last look 3 open, woken by the result at seq 50", waitChild, check)
			}
			rig.runQueuedRead(waitChild, answerOf(waitChild, nil, tc.reads...))
			if got := len(rig.lookStarts(waitChild)); got != looks+1 {
				t.Fatalf("look starts of %s after its resume and the resume's read = %d, want %d: the result that came while it was parked is owed one look, and the read opens no second",
					waitChild, got, looks+1)
			}
		})
	}
}

func TestALateResultWhileParkedBeforeTheChecksBoundOpensItsLookAtTheResume(t *testing.T) {
	t.Parallel()
	rig := parkedCheckRig(t)
	rig.controllerMoves("backlog", 2)
	rig.stands(waitChild, phase.Verifying, "backlog")
	closed, wake := rig.now, rig.now.Add(3*time.Hour)
	check := rig.check(waitChild)
	check.LookOpen, check.Last, check.ClosedAt, check.Outcome, check.WakeAt = false, true, &closed, record.CheckNotRun, &wake
	seedRecord(t, rig.pool, func(tx pgx.Tx) error { return record.NewStore().PutProductionCheck(t.Context(), tx, check) })
	rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"})
	if got := rig.check(waitChild); !got.Open() || got.LookOpen || got.RelookSeq != 50 || !rig.now.Before(got.BoundAt) || got.WakeAt == nil || !got.WakeAt.After(rig.now) {
		t.Fatalf("the check of %s after a result while parked = %+v, want it open with no look before its bound, its wake ahead, owed by seq 50", waitChild, got)
	}
	looks := len(rig.lookStarts(waitChild))
	rig.controllerMoves("todo", 3)
	rig.stands(waitChild, phase.Verifying, "testing")
	if got := rig.check(waitChild); !got.LookOpen || got.Looks != check.Looks+1 || !got.Last || got.LastWakeKind != wakeResult {
		t.Fatalf("the check of %s at its resume before its bound = %+v, want its last look %d open, woken by the result", waitChild, got, check.Looks+1)
	}
	if got := len(rig.lookStarts(waitChild)); got != looks+1 {
		t.Fatalf("look starts of %s at its resume before its bound = %d, want %d", waitChild, got, looks+1)
	}
}

func TestALastLookThatEndsWhileItsIssueIsParkedStartsAgainAtTheResume(t *testing.T) {
	t.Parallel()
	lookBound := func(rig *waitRig, check record.ProductionCheck) {
		rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	}
	lateResult := func(rig *waitRig) {
		rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"})
	}
	for _, tc := range []struct {
		name        string
		result      bool
		ends        func(rig *waitRig, check record.ProductionCheck)
		resultAfter bool
		told        func(rig *waitRig) string
	}{
		{name: "its look bound ends it", ends: lookBound},
		{name: "a result comes while it is open, then its look bound ends it", result: true, ends: lookBound},
		{name: "its look bound ends it, then a result comes", ends: lookBound, resultAfter: true},
		{name: "its checker reports pending", ends: func(rig *waitRig, check record.ProductionCheck) {
			rig.report(waitChild, check.Looks, "pending", "the requirement is still unobserved", nil)
		}},
		{name: "its checker's claim fails", ends: checkerClaimFails, told: (*waitRig).workerDied},
		{name: "its checker's start is held", ends: checkerStartHeld, told: (*waitRig).heldNotices},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			rig.lastLook(waitChild)
			rig.controllerMoves("backlog", 2)
			rig.stands(waitChild, phase.Verifying, "backlog")
			if tc.result {
				lateResult(rig)
			}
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
			looks := len(rig.lookStarts(waitChild))
			if tc.resultAfter {
				lateResult(rig)
			}
			rig.controllerMoves("todo", 3)
			rig.stands(waitChild, phase.Verifying, "testing")
			wake, says := check.LastWakeKind, "woken by the bound: "
			if tc.resultAfter {
				wake, says = wakeResult, "woken by a result of check c-after"
			}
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
		rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"})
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
		name, kind, status   string
		session, standsAfter string
		claimed, reasserts   bool
		parks                func(rig *waitRig)
	}{
		{name: "its last look ended, then an unattributed done", kind: "issue.closed", status: "done", parks: lastLookEnded},
		{name: "its last look ended, then an unattributed triage", kind: "issue.updated", status: "triage", parks: lastLookEnded},
		{name: "its last look ended, then an unattributed icebox", kind: "issue.updated", status: "icebox", parks: lastLookEnded},
		{name: "its last look ended parked in icebox, then an unattributed backlog", kind: "issue.updated", status: "backlog", parks: lastLookEndedIn("icebox")},
		{name: "a result opened it after a not-run close, then an unattributed done", kind: "issue.closed", status: "done", parks: reopenedByAResult},
		{name: "look 1's wake and its bound came due, then an unattributed done", kind: "issue.closed", status: "done", parks: wakeAndBoundCameDue},
		{name: "its last look ended, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: lastLookEnded},
		{name: "its last look ended, then a person's testing", kind: "issue.updated", status: "testing", parks: lastLookEnded},
		{name: "its last look ended, then a person's needs_review", kind: "issue.updated", status: "needs_review", parks: lastLookEnded},
		{name: "its last look ended, then a person's retro", kind: "issue.updated", status: "retro", parks: lastLookEnded},
		{name: "its last look ended, then a person's todo", kind: "issue.updated", status: "todo", standsAfter: PhaseStatus(phase.Verifying), reasserts: true,
			parks: lastLookEnded},
		{name: "a result opened it after a not-run close, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: reopenedByAResult},
		{name: "look 1's wake and its bound came due, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: wakeAndBoundCameDue},
		{name: "its last look ended, then an in_progress of a session that claims no tree", kind: "issue.updated", status: "in_progress", session: "ses-outside",
			parks: lastLookEnded},
		{name: "its last look ended, then a retro of a session that claims no tree", kind: "issue.updated", status: "retro", session: "ses-outside",
			parks: lastLookEnded},
		{name: "its last look ended, then a todo of a session that claims no tree", kind: "issue.updated", status: "todo", session: "ses-outside",
			standsAfter: PhaseStatus(phase.Verifying), reasserts: true, parks: lastLookEnded},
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
			looks, reasserted := len(rig.lookStarts(waitChild)), rig.statusWrites(waitChild, PhaseStatus(phase.Verifying))
			move := intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session, StatusChanged: true}
			if tc.session == "" && !record.OutOfWorkflow(tc.status) {
				move.PersonActor = "a-person"
			}
			rig.observe(move)
			left := rig.issue(waitChild)
			if tc.claimed {
				if !record.VerificationParked(left) || left.Status != parked.Status || len(rig.lookStarts(waitChild)) != looks {
					t.Fatalf("%s after %s stands at %s with status %s and %d look starts, want it still parked in %s with %d: the daemon sets that write back",
						waitChild, tc.name, left.Phase, left.Status, len(rig.lookStarts(waitChild)), parked.Status, looks)
				}
				return
			}
			stands := cmp.Or(tc.standsAfter, tc.status)
			if left.Status != stands || record.VerificationParked(left) {
				t.Fatalf("%s after %s stands at %s with status %s, want status %s, out of its park", waitChild, tc.name, left.Phase, left.Status, stands)
			}
			if got := len(rig.lookStarts(waitChild)); got != looks+1 {
				t.Fatalf("look starts of %s once it left its park without a resume = %d, want %d: the checker starts again; the check is %+v",
					waitChild, got, looks+1, rig.check(waitChild))
			}
			if tc.reasserts {
				reasserted++
			}
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != reasserted {
				t.Fatalf("%s writes of %s after %s = %d, want %d", PhaseStatus(phase.Verifying), waitChild, tc.name, got, reasserted)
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
			rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"})
			before := rig.check(waitChild)
			if !before.Open() || before.LookOpen || before.RelookSeq != 50 || before.LastWakeKind != wakeResult {
				t.Fatalf("the result after the controller's stop left check %+v, want the result at seq 50 with no running look", before)
			}
			rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot,
				Rank: "V", ActorSession: tc.session, PersonActor: tc.person, StatusChanged: true})
			if got := rig.issue(waitChild); got.StoppedBy != waitChild {
				t.Fatalf("%s after %s is stopped by %q, want the child's stop retained", waitChild, tc.name, got.StoppedBy)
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
			todo := todoBy("person", 4)
			todo.StatusChanged = true
			rig.fact(todo)
			if got := rig.issue(waitChild); got.StoppedBy != "" || got.Phase != phase.Verifying || got.Status != PhaseStatus(phase.Verifying) {
				t.Fatalf("person todo left %s at %s/%s stopped by %q, want verifying and no stop", waitChild, got.Phase, got.Status, got.StoppedBy)
			}
			if got := rig.check(waitChild); !got.LookOpen || got.Looks != before.Looks+1 || got.RelookSeq != before.RelookSeq ||
				len(superviseRowsOf(t, rig.pool, waitChild, "start")) != starts+1 {
				t.Fatalf("check after authorized todo = %+v, want exactly one look for its retained result", got)
			}
		})
	}
}

func TestAParkedRootsCheckStartsAgainWhenASessionThatClaimsNoTreeMovesItIntoTheWorkflow(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, claim.RoleTester)
	mergedRoot(t, rig)
	rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
	rig.lastLook(waitRoot)
	rig.legacyPark(waitRoot, "backlog", 2)
	check := rig.check(waitRoot)
	rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	looks := len(rig.lookStarts(waitRoot))
	rig.observe(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "in_progress", Title: "root", Rank: "U", ActorSession: "ses-outside"})
	if left := rig.issue(waitRoot); left.Status != "in_progress" || record.VerificationParked(left) {
		t.Fatalf("%s after an in_progress of a session that claims no tree stands at %s with status %s, want in_progress, out of its park",
			waitRoot, left.Phase, left.Status)
	}
	if got := len(rig.lookStarts(waitRoot)); got != looks+1 {
		t.Fatalf("look starts of %s once a session that claims no tree moved it out of its park = %d, want %d; the check is %+v",
			waitRoot, got, looks+1, rig.check(waitRoot))
	}
}

func TestAStatusAPersonGaveAVerifyingIssueOutOfItsParkStandsThroughTheStatusRepair(t *testing.T) {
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
			if tc.todoFirst {
				move := todoBy("person", seq)
				move.StatusChanged = true
				rig.observe(move)
				rig.stands(waitChild, phase.Verifying, PhaseStatus(phase.Verifying))
				seq++
			}
			move := todoBy("person", seq)
			move.Status, move.StatusChanged = "needs_review", true
			rig.observe(move)
			rig.stands(waitChild, phase.Verifying, "needs_review")
			rig.ranOut(waitChild, "dispatch_status")
			rig.fact(intake.ControllerTick{})
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 || rig.issue(waitChild).Status != "needs_review" {
				t.Fatalf("after the status repair %s stands with status %s and %d writes of %s, want the person's needs_review standing and none",
					waitChild, rig.issue(waitChild).Status, got, PhaseStatus(phase.Verifying))
			}
		})
	}
}

func checkerClaimFails(rig *waitRig, _ record.ProductionCheck) {
	rig.fact(intake.ClaimFailed{Issue: waitChild, Role: claim.RoleTester, Reason: "the pod was evicted"})
}

func checkerStartHeld(rig *waitRig, check record.ProductionCheck) {
	rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "the pod cannot start.", OpenedAt: check.OpenedAt, StartHeld: true})
}

func (r *waitRig) workerDied() string {
	r.t.Helper()
	notices := noticesOfKind(r.t, r.pool, waitChild, "worker-died")
	if len(notices) == 0 {
		return ""
	}
	return notices[len(notices)-1].Reason
}

func (r *waitRig) heldNotices() string {
	r.t.Helper()
	return strings.Join(outboxStrings(r.t, r.pool, `select payload->>'reason' from outbox where kind = 'controller_notice' and issue = $1
		and payload->>'kind' = '`+string(record.ProductionCheckHeldNotice)+`' order by id`, waitChild), "\n")
}
