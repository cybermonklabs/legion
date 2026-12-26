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
		claimed, reasserts   bool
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
			rig.observe(intake.DispatchIssue{Key: waitChild, Seq: 3, Type: tc.kind, Status: tc.status, Title: waitChild, Parent: waitRoot, Rank: "V",
				ActorSession: tc.session})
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

func TestOnlyAPersonsTodoRestartsAParkedRootsCheck(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, status, session, person string
		requester                     claim.Role
		wantStarts                    int
	}{
		{name: "non-owning-session-in-progress", status: "in_progress", session: "ses-outside"},
		{name: "person-testing", status: "testing", person: "a-person"},
		{name: "controller-todo", status: "todo", requester: claim.RoleController},
		{name: "person-todo", status: "todo", person: "a-person", wantStarts: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, timing := range []string{"before-restart", "after-restart"} {
				t.Run(timing, func(t *testing.T) {
					rig := newWaitRig(t, claim.RoleTester)
					mergedRoot(t, rig)
					rig.read(waitRoot, answerOf(waitRoot, nil, noResult("c-after", waitRootMerge)))
					rig.lastLook(waitRoot)
					rig.stands(waitRoot, phase.Verifying, "testing")
					var original int64
					if err := rig.pool.QueryRow(t.Context(), `insert into flow_runs (project, issue, began_at, began_by)
						values ('LEGION', $1, $2, 'admission') returning id`, waitRoot, rig.now.Add(-time.Hour)).Scan(&original); err != nil {
						t.Fatalf("seed the root's admission run: %v", err)
					}
					rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U",
						DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2, StatusChanged: true})
					check := rig.check(waitRoot)
					rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
					looks := len(rig.lookStarts(waitRoot))
					restart := func() {
						restarted := newWaitRigOn(t, rig.pool, claim.RoleTester)
						restarted.now, restarted.facts = rig.now, rig.facts
						rig = restarted
						rig.fact(intake.DaemonBooted{Boot: 2})
					}
					assertWork := func(at string, wantStarts int) {
						t.Helper()
						var open, resumed int
						if err := rig.pool.QueryRow(t.Context(), `select count(*), count(*) filter (where id <> $2 and began_by = 'resume')
							from flow_runs where project = 'LEGION' and issue = $1 and ended_at is null`, waitRoot, original).Scan(&open, &resumed); err != nil {
							t.Fatalf("%s: read open runs: %v", at, err)
						}
						starts := len(rig.lookStarts(waitRoot)) - looks
						if open != wantStarts || resumed != wantStarts || starts != wantStarts {
							t.Errorf("%s: open runs = %d (%d new resume runs), new checker starts = %d, want %d of each", at, open, resumed, starts, wantStarts)
						}
						wantStatus := "backlog"
						if wantStarts != 0 {
							wantStatus = "testing"
						}
						if got := rig.issue(waitRoot); got.Phase != phase.Verifying || got.Status != wantStatus {
							t.Errorf("%s: root stands at %s with status %s, want verifying with %s", at, got.Phase, got.Status, wantStatus)
						}
					}
					if looks == 0 {
						t.Fatal("the running root had no checker starts")
					}
					if timing == "after-restart" {
						restart()
					}
					if got := rig.check(waitRoot); !got.Open() || got.LookOpen {
						t.Fatalf("before the move: parked check = %+v, want an open check without a running look", got)
					}
					assertWork("before the move", 0)
					rig.observe(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: tc.status, Title: "root", Rank: "U",
						ActorSession: tc.session, PersonActor: tc.person, Requester: tc.requester, DaemonActor: tc.requester == claim.RoleController,
						StatusMoveSeq: 3, StatusChanged: true})
					if got := rig.issue(waitRoot); got.DispatchStatus != tc.status || got.LastDispatchSeq != 3 {
						t.Errorf("the root's Dispatch observation = %s at %d, want %s at 3", got.DispatchStatus, got.LastDispatchSeq, tc.status)
					}
					assertWork("after the move", tc.wantStarts)
					if timing == "before-restart" {
						restart()
						assertWork("after restarting", tc.wantStarts)
					}
				})
			}
		})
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
