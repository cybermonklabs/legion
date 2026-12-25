package workflow

import (
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func plannedConflictIssue(t *testing.T, at phase.Phase, pr record.PullRequest, steps ...string) *pgxpool.Pool {
	t.Helper()
	place := record.TaskPlace{Kind: record.PlaceRetro}
	switch at {
	case phase.Merging:
		place = record.TaskPlace{Kind: record.PlaceMerge}
	case phase.Retro:
	default:
		for i, word := range steps {
			if role, _, _ := strings.Cut(word, ":"); plan.RunsAs(role) == at {
				place = record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}
			}
		}
		if place.Kind != record.PlaceStep {
			t.Fatalf("the steps %v hold no step that runs as %s", steps, at)
		}
	}
	return seedConflictIssueOn(t, at, PhaseStatus(at), pr, func(pool *pgxpool.Pool) {
		seedStepsPlan(t, pool, "LEGION-208", 1, steps...)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			records := record.NewStore()
			return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, "LEGION-208", 1, "a"), place, record.TaskRunning)
		})
	})
}

func TestAnApprovalOfAConflictingHeadLeavesTheMergeToTheMerger(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		next  phase.Phase
	}{
		{name: "into accepting before a tester step", steps: []string{"implementer", "reviewer", "acceptance:owner", "tester"}, next: phase.Accepting},
		{name: "into the retro, then merging", steps: []string{"implementer", "reviewer"}, next: phase.Retro},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := plannedConflictIssue(t, phase.Reviewing, settledGreen("lint"), tc.steps...)
			confirmsConflict(t, pool)
			assertNothingActed(t, pool, phase.Reviewing)
			approvesAsTheReviewer(t, pool, readsAfter(2*time.Minute), 1, conflictHead, firstConflictRead.Add(2*time.Minute))
			if got := issuePhase(t, pool); got != tc.next {
				t.Fatalf("after the approval the issue is in %s, want %s: an approval of a conflicting head ends its round", got, tc.next)
			}
			if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead {
				t.Fatalf("after the approval the conflict is %q, want %s", pr.ConflictingHead, conflictHead)
			}
			if tc.next != phase.Retro {
				return
			}
			applyRefusingNothing(t, pool, readsAfter(3*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
				Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro done", Commit: conflictHead})
			if got := issuePhase(t, pool); got != phase.Merging {
				t.Fatalf("after retro's completion the issue is in %s, want merging", got)
			}
			if task := startTask(t, pool, claim.RoleMerger); !strings.Contains(task, "sjawhar/legion#42") {
				t.Fatalf("the merger's task = %q, want the conflicting pull request", task)
			}
		})
	}
}

func completesImplementingAt(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "implemented", Commit: conflictHead, HandoffRecord: "implement-1", HandoffVersion: 1})
}

func TestAParentMovedIntoItsRetroLeavesTheMergeToTheMerger(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer")
	seedTreeLifecycle(t, pool, key)
	confirmsConflict(t, pool)
	completesImplementingAt(t, pool)
	assertPhase(t, pool, phase.Retro)

	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.HandoffComplete{Generation: 1, Issue: key,
		Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro done", Commit: conflictHead})
	assertPhase(t, pool, phase.Merging)
	if pr := recordedPR(t, pool, key); pr.ConflictingHead != conflictHead {
		t.Fatalf("after the retro, conflict = %q, want %s", pr.ConflictingHead, conflictHead)
	}
	if task := startTask(t, pool, claim.RoleMerger); !strings.Contains(task, "sjawhar/legion#42") {
		t.Fatalf("the merger's task = %q, want the conflicting pull request", task)
	}
}

func TestAHeadUpdateDoesNotStartAnotherReviewOnAStoredPlan(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name  string
		at    phase.Phase
		steps []string
	}{
		{"accepting before review", phase.Accepting, []string{"implementer", "acceptance:owner", "reviewer"}},
		{"accepting after review", phase.Accepting, []string{"implementer", "reviewer", "acceptance:owner"}},
		{"testing before review", phase.Testing, []string{"implementer", "tester", "reviewer"}},
		{"testing after review", phase.Testing, []string{"implementer", "reviewer", "tester"}},
		{"retro after review", phase.Retro, []string{"implementer", "acceptance:owner", "reviewer"}},
		{"merging with a reviewer", phase.Merging, []string{"implementer", "reviewer"}},
		{"merging without a reviewer", phase.Merging, []string{"implementer", "tester"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := plannedConflictIssue(t, tc.at, settledGreen("lint"), tc.steps...)
			confirmsConflict(t, pool)
			mark := lastOutboxID(t, pool)
			syncConflictHead(t, pool)
			assertPhase(t, pool, tc.at)
			if pr := recordedPR(t, pool, key); pr.HeadSHA != forwardHead {
				t.Fatalf("the recorded head = %s, want %s", pr.HeadSHA, forwardHead)
			}
			for _, start := range startsSince(t, pool, key, mark) {
				if start.Role == claim.RoleReviewer {
					t.Fatalf("updating the head started a review: %+v", start)
				}
			}
		})
	}
}

func TestImplementationReportAtAConflictingHeadAdvancesThePlan(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name       string
		next       phase.Phase
		afterOwner phase.Phase
		steps      []string
	}{
		{"planning", phase.Planning, "", []string{"implementer", "planner", "tester"}},
		{"acceptance then retro", phase.Accepting, phase.Retro, []string{"implementer", "acceptance:owner"}},
		{"acceptance then testing", phase.Accepting, phase.Testing, []string{"implementer", "acceptance:owner", "tester"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), tc.steps...)
			confirmsConflict(t, pool)
			completesImplementingAt(t, pool)
			assertPhase(t, pool, tc.next)
			if tc.next == phase.Planning {
				syncConflictHead(t, pool)
				applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.HandoffComplete{Generation: 1, Issue: key,
					Role: claim.RolePlanner, Claim: seededClaim(t, claim.RolePlanner), Summary: "planned", Commit: forwardHead,
					HandoffRecord: "plan-1", HandoffVersion: 1})
				assertPhase(t, pool, phase.Testing)
				return
			}
			engine := readsAfter(3 * time.Minute)
			applyRefusingNothing(t, pool, engine, rootsSignOff(t, pool, engine, key))
			assertPhase(t, pool, tc.afterOwner)
			if tc.afterOwner != phase.Retro {
				return
			}
			applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.HandoffComplete{Generation: 1, Issue: key,
				Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro done", Commit: conflictHead})
			assertPhase(t, pool, phase.Merging)
			if task := startTask(t, pool, claim.RoleMerger); !strings.Contains(task, "sjawhar/legion#42") {
				t.Fatalf("the merger's task = %q, want the conflicting pull request", task)
			}
		})
	}
}
