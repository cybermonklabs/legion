package workflow

import (
	"cmp"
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

func TestAParkedChecksLookIsNotStrandedWhenItsIssueLeavesWithoutAResume(t *testing.T) {
	t.Parallel()
	lastLookEndedIn := func(parkedIn string) func(rig *waitRig) {
		return func(rig *waitRig) {
			rig.lastLook(waitChild)
			rig.controllerMoves(parkedIn, 2)
			rig.stands(waitChild, phase.Verifying, parkedIn)
			check := rig.check(waitChild)
			rig.fact(intake.CheckLookEnded{Issue: waitChild, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
		}
	}
	lastLookEnded := lastLookEndedIn("backlog")
	reopenedByAResult := func(rig *waitRig) {
		rig.lastLook(waitChild)
		rig.report(waitChild, 2, "pending", "the check is due after the bound", nil)
		rig.controllerMoves("backlog", 2)
		rig.stands(waitChild, phase.Verifying, "backlog")
		rig.fact(intake.DispatchResultChanged{Key: waitChild, Seq: 50, ResultID: "result-late", Check: "c-after", Verdict: "fail"})
	}
	wakeAndBoundCameDue := func(rig *waitRig) {
		check := rig.parkedWithAWake()
		rig.now = *check.WakeAt
		rig.fact(intake.CheckWakeDue{Issue: waitChild, Look: 1, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt, Reason: parkedPending})
		rig.now = check.BoundAt.Add(time.Second)
		rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
	}
	for _, tc := range []struct {
		name, kind, status   string
		session, standsAfter string
		claimed              bool
		parks                func(rig *waitRig)
	}{
		{name: "its last look ended, then a person's done", kind: "issue.closed", status: "done", parks: lastLookEnded},
		{name: "its last look ended, then a person's triage", kind: "issue.updated", status: "triage", parks: lastLookEnded},
		{name: "its last look ended, then a person's icebox", kind: "issue.updated", status: "icebox", parks: lastLookEnded},
		{name: "its last look ended parked in icebox, then a person's backlog", kind: "issue.updated", status: "backlog", parks: lastLookEndedIn("icebox")},
		{name: "a result opened it after a not-run close, then a person's done", kind: "issue.closed", status: "done", parks: reopenedByAResult},
		{name: "look 1's wake and its bound came due, then a person's done", kind: "issue.closed", status: "done", parks: wakeAndBoundCameDue},
		{name: "its last look ended, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: lastLookEnded},
		{name: "its last look ended, then a person's testing", kind: "issue.updated", status: "testing", parks: lastLookEnded},
		{name: "its last look ended, then a person's needs_review", kind: "issue.updated", status: "needs_review", parks: lastLookEnded},
		{name: "its last look ended, then a person's retro", kind: "issue.updated", status: "retro", parks: lastLookEnded},
		{name: "its last look ended, then a person's todo", kind: "issue.updated", status: "todo", standsAfter: PhaseStatus(phase.Verifying),
			parks: lastLookEnded},
		{name: "a result opened it after a not-run close, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: reopenedByAResult},
		{name: "look 1's wake and its bound came due, then a person's in_progress", kind: "issue.updated", status: "in_progress", parks: wakeAndBoundCameDue},
		{name: "its last look ended, then an in_progress of a session that claims no tree", kind: "issue.updated", status: "in_progress", session: "ses-outside",
			parks: lastLookEnded},
		{name: "its last look ended, then a retro of a session that claims no tree", kind: "issue.updated", status: "retro", session: "ses-outside",
			parks: lastLookEnded},
		{name: "its last look ended, then a todo of a session that claims no tree", kind: "issue.updated", status: "todo", session: "ses-outside",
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
			looks := len(rig.lookStarts(waitChild))
			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session})
			left := rig.issue(waitChild)
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("status writes for %s after %s = %d, want no reassertion", waitChild, tc.name, got)
			}
			if tc.claimed {
				if !record.VerificationParked(left) || left.Status != parked.Status || len(rig.lookStarts(waitChild)) != looks {
					t.Fatalf("%s after %s stands at %s with status %s and %d look starts, want it still parked in %s with %d",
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
		})
	}
}

func TestAParkedRootsCheckStartsAgainWhenASessionThatClaimsNoTreeMovesItIntoTheWorkflow(t *testing.T) {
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
		{name: "person todo after an unobserved backlog", status: "todo", requester: claim.RoleController, changed: true, skipBacklog: true},
		{name: "person todo", status: "todo", person: "a-person", changed: true, resumes: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newWaitRig(t, claim.RoleTester)
			mergedRoot(t, rig)
			rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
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
				assertObserved(3, "testing", "todo", 1)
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
				assertObserved(5, "testing", "todo", 1)
			}
		})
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
			rig.controllerMoves("backlog", 2)
			rig.stands(waitChild, phase.Verifying, "backlog")
			seq := int64(3)
			if tc.todoFirst {
				rig.observe(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: "todo", Title: waitChild, Parent: waitRoot, Rank: "V"})
				rig.stands(waitChild, phase.Verifying, PhaseStatus(phase.Verifying))
				seq++
			}
			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: seq, Type: "issue.updated", Status: "needs_review", Title: waitChild, Parent: waitRoot, Rank: "V"})
			rig.stands(waitChild, phase.Verifying, "needs_review")
			if got := rig.statusWrites(waitChild, PhaseStatus(phase.Verifying)); got != 0 {
				t.Fatalf("status writes for %s after %s = %d, want no reassertion", waitChild, tc.name, got)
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
