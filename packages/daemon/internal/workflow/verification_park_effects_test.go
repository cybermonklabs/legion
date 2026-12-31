package workflow

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
)

// The controller's park of a verifying issue is the one stop that does not leave the issue's run:
// it keeps the phase and the park status, and everything else it does is the stop every other
// caller takes. These tests read the effects of that stop, each one against the record the next
// reader of it uses.

// endSessionsByRole counts the end_session rows the stop queued for each role of the issue, and
// states whether each of them cuts the turn and releases the process.
func endSessionsByRole(t *testing.T, rig *waitRig, issue string) (map[claim.Role]int, bool) {
	t.Helper()
	counts := map[claim.Role]int{}
	releasing := true
	for _, row := range superviseRowsOf(t, rig.pool, issue, "end_session") {
		counts[row.Role]++
		if !row.Release || !row.CutsTurn {
			releasing = false
		}
	}
	return counts, releasing
}

// admissionReadsStopped is the read the admission's releaseSlots makes before it frees the slot of
// a stopped issue (admit.go's readAdmissionStop). It is the whole record the park leaves for the
// admission: the park frees no slot itself.
func admissionReadsStopped(t *testing.T, rig *waitRig, issue string) bool {
	t.Helper()
	var stopped bool
	if err := rig.pool.QueryRow(t.Context(), `select stopped_by <> '' from issues where key = $1`, issue).Scan(&stopped); err != nil {
		t.Fatalf("read the stop the admission reads of %s: %v", issue, err)
	}
	return stopped
}

func slotRows(t *testing.T, rig *waitRig, issue string) int {
	t.Helper()
	var rows int
	if err := rig.pool.QueryRow(t.Context(), "select count(*) from slots where issue = $1", issue).Scan(&rows); err != nil {
		t.Fatalf("read the slots of %s: %v", issue, err)
	}
	return rows
}

func holdsSlot(t *testing.T, rig *waitRig, issue string, index int) {
	t.Helper()
	if _, err := rig.pool.Exec(t.Context(), "insert into slots (issue, index, admitted_at) values ($1, $2, now())", issue, index); err != nil {
		t.Fatalf("seed the slot of %s: %v", issue, err)
	}
}

func TestAControllersParkStopsTheLocalCheckerAndFreesItsSlotOnce(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		for _, slotted := range []bool{true, false} {
			name := status + ", holding a slot"
			if !slotted {
				name = status + ", holding none"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := parkedCheckRig(t)
				if slotted {
					holdsSlot(t, rig, waitChild, 0)
				}
				check := rig.check(waitChild)
				before := slotRows(t, rig, waitChild)
				if admissionReadsStopped(t, rig, waitChild) {
					t.Fatalf("%s reads stopped before its park, so this case decides nothing", waitChild)
				}

				rig.controllerMoves(status, 2)
				rig.stands(waitChild, phase.Verifying, status)

				counts, releasing := endSessionsByRole(t, rig, waitChild)
				if counts[check.Role] != 1 {
					t.Fatalf("end_session rows of %s's %s after the park = %d, want one: the park stops its local checker once",
						waitChild, check.Role, counts[check.Role])
				}
				for role, got := range counts {
					if got != 1 {
						t.Errorf("end_session rows of %s's %s after the park = %d, want one for each claim", waitChild, role, got)
					}
				}
				if !releasing {
					t.Errorf("the park of %s queued an end_session that does not cut the turn and release the process: %+v",
						waitChild, superviseRowsOf(t, rig.pool, waitChild, "end_session"))
				}
				if !admissionReadsStopped(t, rig, waitChild) {
					t.Errorf("%s does not read stopped after its park, so the admission frees no slot of it", waitChild)
				}
				if got := slotRows(t, rig, waitChild); got != before {
					t.Errorf("the slots of %s after the park = %d, want %d kept: the park frees none itself; the admission frees it once, from the one stop it reads",
						waitChild, got, before)
				}

				// The same park again, at the sequence the record has applied, writes nothing a
				// second time: the slot is freed once whatever the tree's slot record is.
				rig.controllerMoves(status, 2)
				again, _ := endSessionsByRole(t, rig, waitChild)
				if !slices.Equal(endSessionRolesOf(counts), endSessionRolesOf(again)) || len(again) != len(counts) {
					t.Fatalf("end_session rows of %s after the park ran again = %+v, want %+v", waitChild, again, counts)
				}
				for role, got := range again {
					if got != counts[role] {
						t.Errorf("end_session rows of %s's %s after the park ran again = %d, want %d: no second stop", waitChild, role, got, counts[role])
					}
				}
				if got := slotRows(t, rig, waitChild); got != before {
					t.Errorf("the slots of %s after the park ran again = %d, want %d", waitChild, got, before)
				}
			})
		}
	}
}

func endSessionRolesOf(counts map[claim.Role]int) []string {
	roles := make([]string, 0, len(counts))
	for role := range counts {
		roles = append(roles, string(role))
	}
	slices.Sort(roles)
	return roles
}

func TestTheParkedStatusStandsAndQueuesNoStatusWrite(t *testing.T) {
	t.Parallel()
	for _, status := range []string{"backlog", "icebox"} {
		t.Run(status, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			seedRecord(t, rig.pool, func(tx pgx.Tx) error {
				return rig.engine.enqueue(t.Context(), tx, waitChild, record.OrdinaryStatusWrite(PhaseStatus(phase.Verifying), "retro", "the check runs"))
			})
			if len(statusWrites(t, rig.pool, waitChild)) != 1 {
				t.Fatalf("the queued status writes of %s before its park = %d, want the one this case drops", waitChild, len(statusWrites(t, rig.pool, waitChild)))
			}

			rig.controllerMoves(status, 2)

			issue := rig.issue(waitChild)
			if issue.Phase != phase.Verifying || issue.Status != status || issue.DispatchStatus != status || !record.VerificationParked(issue) {
				t.Errorf("%s after its park stands at %s with status %q and Dispatch status %q (parked %t), want verifying with %q kept on both sides",
					waitChild, issue.Phase, issue.Status, issue.DispatchStatus, record.VerificationParked(issue), status)
			}
			if got := statusWrites(t, rig.pool, waitChild); len(got) != 0 {
				t.Errorf("the status writes of %s after its park = %+v, want none: the park drops what was queued and writes nothing back", waitChild, got)
			}
		})
	}
}

const otherTeamIssue = "LEGION-300"

// seedAnotherTeamsWork seeds a tree of another team, outside the parked issue's tree: its own
// root, a working claim of its own, its custody row with its own team run, and a launch of that
// run that has not ended.
func seedAnotherTeamsWork(t *testing.T, rig *waitRig) {
	t.Helper()
	seedAt(t, rig.pool, record.Issue{Key: otherTeamIssue, Repo: waitRepo, DefaultBranch: "main", GitHubRepo: waitRepo,
		Tree: otherTeamIssue, Project: "LEGION", Title: otherTeamIssue, Phase: phase.Implementing, Generation: 1,
		Status: "in_progress", DispatchStatus: "in_progress", Rank: "Z", LastDispatchSeq: 1}, phase.Implementing)
	seedTreeLifecycle(t, rig.pool, otherTeamIssue)
	seedWorkingClaim(t, rig.pool, otherTeamIssue, otherTeamIssue)
	token, err := claim.NewToken("legion", otherTeamIssue, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into task_issue_custody (issue) values ($1)`, otherTeamIssue); err != nil {
		t.Fatalf("seed the custody of %s: %v", otherTeamIssue, err)
	}
	if _, err := rig.pool.Exec(t.Context(), `insert into task_agent_launches (issue, task_key, attempt, launch, claim_token, session, team_run)
		select $1, 'a', gen_random_uuid(), 1, $2, 'ses-other', c.team_run from task_issue_custody c where c.issue = $1`,
		otherTeamIssue, string(token)); err != nil {
		t.Fatalf("seed the launch of %s's team run: %v", otherTeamIssue, err)
	}
}

func openLaunches(t *testing.T, rig *waitRig, issue string) int {
	t.Helper()
	var open int
	if err := rig.pool.QueryRow(t.Context(), `select count(*) from task_agent_launches where issue = $1 and ended_at is null`,
		issue).Scan(&open); err != nil {
		t.Fatalf("read the open launches of %s: %v", issue, err)
	}
	return open
}

func claimState(t *testing.T, rig *waitRig, issue string) string {
	t.Helper()
	var state string
	if err := rig.pool.QueryRow(t.Context(), "select state from claims where issue = $1", issue).Scan(&state); err != nil {
		t.Fatalf("read the claim state of %s: %v", issue, err)
	}
	return state
}

func TestTheParkPreservesTheWorkAnotherTeamHolds(t *testing.T) {
	t.Parallel()
	rig := parkedCheckRig(t)
	seedAnotherTeamsWork(t, rig)

	rig.controllerMoves("backlog", 2)
	rig.stands(waitChild, phase.Verifying, "backlog")

	if counts, _ := endSessionsByRole(t, rig, waitChild); len(counts) == 0 {
		t.Fatal("the park queued no end_session of the parked issue, so this case cannot see a stop that reaches too far")
	}
	if rows := issueOutboxOf(t, rig.pool, otherTeamIssue, "supervise"); len(rows) != 0 {
		t.Errorf("the park of %s queued %d supervise rows for %s, a tree of another team, want none", waitChild, len(rows), otherTeamIssue)
	}
	if got := openLaunches(t, rig, otherTeamIssue); got != 1 {
		t.Errorf("the open launches of %s's team run after the park of %s = %d, want 1: the park ends no launch of another team run",
			otherTeamIssue, waitChild, got)
	}
	if got := claimState(t, rig, otherTeamIssue); got != "working" {
		t.Errorf("the claim of %s after the park of %s stands at %q, want working: the park releases no claim of another tree",
			otherTeamIssue, waitChild, got)
	}
	if got := issueRecord(t, rig.pool, otherTeamIssue); got == nil || got.StoppedBy != "" {
		t.Errorf("%s after the park of %s is stopped by %q, want no stop of it", otherTeamIssue, waitChild, got.StoppedBy)
	}
}

func TestNeitherAParentsStopNorAStaleWakeReachesTheParkedCheckerAgain(t *testing.T) {
	t.Parallel()
	t.Run("a parent's stop", func(t *testing.T) {
		t.Parallel()
		rig := parkedCheckRig(t)
		rig.controllerMoves("backlog", 2)
		rig.stands(waitChild, phase.Verifying, "backlog")
		counts, _ := endSessionsByRole(t, rig, waitChild)
		starts := len(rig.lookStarts(waitChild))

		onStored(t, rig.pool, rig.engine, waitRoot, func(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
			_, err := rig.engine.ApplyStop(ctx, tx, issue, record.StopInput{Issue: issue.Key, By: "a person", Cause: record.StopBacklog})
			return err
		})

		if rows := superviseRowsOf(t, rig.pool, waitRoot, "end_session"); len(rows) == 0 {
			t.Fatal("the parent's stop queued no end_session of its own, so this case cannot see a stop that reaches the parked checker")
		}
		after, _ := endSessionsByRole(t, rig, waitChild)
		for role, got := range after {
			if got != counts[role] {
				t.Errorf("end_session rows of %s's %s after its parent's stop = %d, want %d: the park's mark holds the second stop off",
					waitChild, role, got, counts[role])
			}
		}
		if got := len(rig.lookStarts(waitChild)); got != starts {
			t.Errorf("look starts of %s after its parent's stop = %d, want %d: a stop starts no checker", waitChild, got, starts)
		}
	})

	for _, tc := range []struct {
		name, rearm string
		happen      func(rig *waitRig, check record.ProductionCheck)
	}{
		{name: "a check wake that comes due", rearm: "check_wake", happen: func(rig *waitRig, check record.ProductionCheck) {
			rig.now = *check.WakeAt
			rig.fact(intake.CheckWakeDue{Issue: waitChild, Look: 1, OpenedAt: check.OpenedAt, WakeAt: *check.WakeAt, Reason: parkedPending})
		}},
		{name: "the check's bound that comes due", rearm: "check_bound", happen: func(rig *waitRig, check record.ProductionCheck) {
			rig.now = check.BoundAt.Add(time.Second)
			rig.fact(intake.CheckBound{Issue: waitChild, OpenedAt: check.OpenedAt})
		}},
		{name: "the park fact again", rearm: "check_wake", happen: func(rig *waitRig, _ record.ProductionCheck) {
			rig.controllerMoves("backlog", 2)
		}},
	} {
		t.Run("a stale wake: "+tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedCheckRig(t)
			check := rig.parkedWithAWake()
			counts, _ := endSessionsByRole(t, rig, waitChild)
			rig.startsNoLookWhileParked(tc.name, tc.rearm, func() { tc.happen(rig, check) })
			after, _ := endSessionsByRole(t, rig, waitChild)
			if len(after) != len(counts) {
				t.Fatalf("the roles with an end_session of %s after %s = %+v, want %+v", waitChild, tc.name, after, counts)
			}
			for role, got := range after {
				if got != counts[role] {
					t.Errorf("end_session rows of %s's %s after %s = %d, want %d: a stale wake stops nothing a second time",
						waitChild, role, tc.name, got, counts[role])
				}
			}
		})
	}
}

// parkedRootOwingALook parks a verifying root whose last look has ended, so that the resume owes
// that look. The root is the issue the authority rule bites on: only a person's move back into the
// workflow resumes it.
func parkedRootOwingALook(t *testing.T) *waitRig {
	t.Helper()
	rig := newWaitRig(t, claim.RoleTester)
	rig.seedRoot(phase.Merging, "retro")
	takeMergeAndOpenCheck(t, rig, waitRoot, waitRootNumber, waitRootMerge, headOne)
	rig.lastLook(waitRoot)
	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 2, Type: "issue.updated", Status: "backlog", Title: "root", Rank: "U",
		DaemonActor: true, Requester: claim.RoleController, StatusMoveSeq: 2, StatusChanged: true})
	rig.stands(waitRoot, phase.Verifying, "backlog")
	check := rig.check(waitRoot)
	rig.fact(intake.CheckLookEnded{Issue: waitRoot, Look: check.Looks, Cause: "look bound", OpenedAt: check.OpenedAt})
	if got := rig.check(waitRoot); !got.Open() || got.LookOpen {
		t.Fatalf("the parked check of %s = %+v, want it open with no look: the resume owes that look", waitRoot, got)
	}
	return rig
}

func TestOnlyAnAuthorizedResumeRestoresTheOwedChecks(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		move func(rig *waitRig, seq int64)
	}{
		{name: "a session that claims no tree", move: func(rig *waitRig, seq int64) {
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: seq, Type: "issue.updated", Status: "in_progress", Title: "root",
				Rank: "U", ActorSession: "ses-outside", StatusChanged: true})
		}},
		{name: "the controller's todo", move: func(rig *waitRig, seq int64) {
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: seq, Type: "issue.updated", Status: "todo", Title: "root",
				Rank: "U", DaemonActor: true, Requester: claim.RoleController, StatusChanged: true})
		}},
		{name: "the daemon's own echo", move: func(rig *waitRig, seq int64) {
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: seq, Type: "issue.updated", Status: PhaseStatus(phase.Verifying),
				Title: "root", Rank: "U", DaemonActor: true})
		}},
	} {
		t.Run("no resume: "+tc.name, func(t *testing.T) {
			t.Parallel()
			rig := parkedRootOwingALook(t)
			starts := len(rig.lookStarts(waitRoot))

			tc.move(rig, 3)

			if got := rig.issue(waitRoot); !record.VerificationParked(got) {
				t.Errorf("%s after %s stands at %s with status %q, want it still parked: that move is no authorized resume",
					waitRoot, tc.name, got.Phase, got.Status)
			}
			if got := len(rig.lookStarts(waitRoot)); got != starts {
				t.Errorf("look starts of %s after %s = %d, want %d: only an authorized resume restores the owed look", waitRoot, tc.name, got, starts)
			}

			// The owed look is deferred, not lost: the person's move restores it.
			rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 4, Type: "issue.updated", Status: "todo", Title: "root",
				Rank: "U", PersonActor: "a-person", StatusChanged: true})
			if got := len(rig.lookStarts(waitRoot)); got != starts+1 {
				t.Errorf("look starts of %s after the person's todo = %d, want %d: the resume starts the look its park dropped",
					waitRoot, got, starts+1)
			}
		})
	}

	t.Run("a person's move back into the workflow", func(t *testing.T) {
		t.Parallel()
		rig := parkedRootOwingALook(t)
		starts := len(rig.lookStarts(waitRoot))

		rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo", Title: "root",
			Rank: "U", PersonActor: "a-person", StatusChanged: true})

		rig.stands(waitRoot, phase.Verifying, PhaseStatus(phase.Verifying))
		if got := len(rig.lookStarts(waitRoot)); got != starts+1 {
			t.Errorf("look starts of %s after the person's todo = %d, want %d", waitRoot, got, starts+1)
		}
	})
}

// A resumed status is the status Dispatch holds, and the daemon writes none of its own back over
// it: keepStatus records what the move showed, and no status-write row is queued.
func TestAResumedStatusIsRecordedAndNotWrittenBack(t *testing.T) {
	t.Parallel()
	rig := parkedRootOwingALook(t)

	rig.fact(intake.DispatchIssue{Key: waitRoot, Seq: 3, Type: "issue.updated", Status: "todo", Title: "root",
		Rank: "U", PersonActor: "a-person", StatusChanged: true})

	issue := rig.issue(waitRoot)
	if issue.Phase != phase.Verifying || issue.Status != PhaseStatus(phase.Verifying) || issue.DispatchStatus != "todo" ||
		issue.LastDispatchSeq != 3 {
		t.Errorf("%s after its resume stands at %s with status %q, Dispatch status %q at sequence %d, want verifying with %q, todo recorded at 3",
			waitRoot, issue.Phase, issue.Status, issue.DispatchStatus, issue.LastDispatchSeq, PhaseStatus(phase.Verifying))
	}
	if got := statusWrites(t, rig.pool, waitRoot); len(got) != 0 {
		t.Errorf("the status writes of %s after its resume = %+v, want none: the daemon writes no status back over the one a person gave", waitRoot, got)
	}
}
