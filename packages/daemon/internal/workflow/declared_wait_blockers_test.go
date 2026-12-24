package workflow

import (
	"context"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

const (
	firstBlocker  = "LEGION-310"
	secondBlocker = "LEGION-311"
)

func applyBlockerFact(t *testing.T, rig wakeRig, id string, fact intake.Fact) {
	t.Helper()
	if _, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "dispatch", id, fact,
		blockers.NewMirror(record.NewStore(), "LEGION"), rig.engine, admissionStub{}, WaitReconciler{Engine: rig.engine}); err != nil {
		t.Fatalf("apply %s: %v", id, err)
	}
}

func blockerMoves(t *testing.T, rig wakeRig, key, status string, seq int64) {
	t.Helper()
	kind := "issue.updated"
	if status == "done" {
		kind = "issue.closed"
	}
	applyBlockerFact(t, rig, fmt.Sprintf("%s-%s-%d", key, status, seq),
		intake.DispatchIssue{Key: key, Seq: seq, Type: kind, Status: status, Title: key, Rank: "V"})
}

func declareBlockedWait(t *testing.T, rig wakeRig, blockedBy ...string) record.Run {
	t.Helper()
	mirrorChild(t, rig.pool, "LEGION-208", "", "in_progress", 1, blockedBy...)
	for _, blocker := range blockedBy {
		mirrorChild(t, rig.pool, blocker, "", "in_progress", 1)
	}
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, wakeToken(t, claim.RoleImplementer))
	run = declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "blocked-wait", wakeAt)
	if !slices.Equal(run.Wait.Blockers, blockedBy) {
		t.Fatalf("the declaration recorded blockers %v, want %v", run.Wait.Blockers, blockedBy)
	}
	return run
}

func waitStands(t *testing.T, rig wakeRig, run record.Run) {
	t.Helper()
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none while the wait stands", starts)
	}
	if kept := runWaitOf(t, rig.pool, run.Ref); kept.Wait == nil || kept.Wait.ID != run.Wait.ID || kept.Wait.EndedAt != nil {
		t.Fatalf("the wait = %+v, want %s standing", kept.Wait, run.Wait.ID)
	}
}

func TestADeclaredWaitEndsOnceWhenTheLastOfItsBlockersStopsBlocking(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		last func(t *testing.T, rig wakeRig, run record.Run)
	}{
		{"the second blocker closes", func(t *testing.T, rig wakeRig, _ record.Run) { blockerMoves(t, rig, secondBlocker, "done", 2) }},
		{"the second blocker is iced, comes back and closes", func(t *testing.T, rig wakeRig, run record.Run) {
			blockerMoves(t, rig, secondBlocker, "icebox", 2)
			waitStands(t, rig, run)
			blockerMoves(t, rig, secondBlocker, "todo", 3)
			blockerMoves(t, rig, secondBlocker, "done", 4)
		}},
		{"the link to the second blocker is removed", func(t *testing.T, rig wakeRig, _ record.Run) {
			applyBlockerFact(t, rig, "unlinked", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.updated",
				Status: "in_progress", Title: "root", Rank: "U", Blockers: []string{firstBlocker}})
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newWakeRig(t)
			run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
			blockerMoves(t, rig, firstBlocker, "done", 2)
			waitStands(t, rig, run)

			tc.last(t, rig, run)
			start := oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleImplementer, pods.WakeWaitTime,
				firstBlocker, secondBlocker, run.Wait.ID, run.Wait.WaitingOn)
			if start.WaitID != run.Wait.ID {
				t.Fatalf("the wake's task lost its declaration fence: %+v", start)
			}
			kept := runWaitOf(t, rig.pool, run.Ref)
			if kept.Wait == nil || kept.Wait.EndedAt == nil || kept.Wait.EndCause != record.WaitBlockersFinished {
				t.Fatalf("the wait = %+v, want it ended because its blockers finished", kept.Wait)
			}

			blockerMoves(t, rig, firstBlocker, "in_progress", 3)
			blockerMoves(t, rig, firstBlocker, "done", 4)
			oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleImplementer, pods.WakeWaitTime, firstBlocker, secondBlocker)
		})
	}
}

func TestADeclaredWaitStandsWhileABlockerIsStillOpen(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
	blockerMoves(t, rig, secondBlocker, "done", 2)
	blockerMoves(t, rig, firstBlocker, "in_review", 2)
	waitStands(t, rig, run)
}

func TestADeclaredWaitWithNoUnfinishedBlockerIsLeftToItsTime(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	mirrorChild(t, rig.pool, "LEGION-208", "", "in_progress", 1, firstBlocker)
	mirrorChild(t, rig.pool, firstBlocker, "", "done", 1)
	run := claimRunOf(t, rig.pool, "LEGION-208", wakeIssueGeneration, wakeToken(t, claim.RoleImplementer))
	run = declareWaitOn(t, rig.pool, rig.engine, run, "session-implementer", "unblocked-wait", wakeAt)
	if run.Wait.Blockers != nil {
		t.Fatalf("the declaration recorded blockers %v, want none: its one blocker was done", run.Wait.Blockers)
	}
	mirrorChild(t, rig.pool, secondBlocker, "", "in_progress", 1)
	applyBlockerFact(t, rig, "linked", intake.DispatchIssue{Key: "LEGION-208", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: "root", Rank: "U", Blockers: []string{firstBlocker, secondBlocker}})
	blockerMoves(t, rig, secondBlocker, "done", 2)
	waitStands(t, rig, run)
}

func TestADeclaredWaitOfAHeldIssueWakesNothingWhenItsBlockersFinish(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		return recordtest.SeedHeldTask(t.Context(), tx, run.Ref.Task(), record.HoldEscalated)
	})
	blockerMoves(t, rig, firstBlocker, "done", 2)
	blockerMoves(t, rig, secondBlocker, "done", 2)
	if starts := wakeStarts(t, rig.pool); len(starts) != 0 {
		t.Fatalf("supervise start rows = %+v, want none for a held issue", starts)
	}
	if kept := runWaitOf(t, rig.pool, run.Ref); kept.Wait == nil || kept.Wait.EndCause == record.WaitBlockersFinished {
		t.Fatalf("the held issue's wait = %+v, want it ended by its hold, not by its blockers", kept.Wait)
	}
}

func TestAPausedProjectKeepsTheWaitUntilThePauseEnds(t *testing.T) {
	t.Parallel()
	rig := newWakeRig(t)
	run := declareBlockedWait(t, rig, firstBlocker, secondBlocker)
	pause := seedWakePause(t, rig.pool, wakeAt.Add(-time.Minute))
	blockerMoves(t, rig, firstBlocker, "done", 2)
	blockerMoves(t, rig, secondBlocker, "done", 2)
	waitStands(t, rig, run)

	if _, err := rig.pool.Exec(context.Background(), `update project_pauses set ended_at = $2, ended_by_kind = 'operator',
		ended_by_session = '' where id = $1`, pause, wakeAt.Add(time.Minute)); err != nil {
		t.Fatalf("end the pause: %v", err)
	}
	applyBlockerFact(t, rig, "resumed", intake.ProjectResumed{})
	oneWakeOf(t, rig.pool, "LEGION-208", claim.RoleImplementer, pods.WakeWaitTime, firstBlocker, secondBlocker)
}
