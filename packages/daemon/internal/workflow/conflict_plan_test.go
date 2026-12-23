package workflow

import (
	"reflect"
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

func TestMainConflictsDoNotInterruptTesting(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateClean}
	pool := plannedConflictIssue(t, phase.Testing, pr, "implementer", "tester")

	push := basePushOntoMain
	for i, head := range []string{conflictHead, forwardHead} {
		elapsed := time.Duration(i) * time.Hour
		if i > 0 {
			applyRefusingNothing(t, pool, readsAfter(elapsed), intake.PullRequestSynchronized{
				Repo: push.Repo, Number: 42, Branch: "legion/LEGION-208", Base: push.Branch,
				HeadSHA: head, Before: conflictHead, Sender: "legion-tester[bot]"})
			push.After = "base-3"
		}
		applyRefusingNothing(t, pool, readsAfter(elapsed), push)
		read := conflictingRead()
		read.HeadSHA = head
		applyRefusingNothing(t, pool, readsAfter(elapsed), read)
		applyRefusingNothing(t, pool, readsAfter(elapsed+conflictConfirmWait), read)
		pr := recordedPR(t, pool, "LEGION-208")
		if pr.ConflictingHead != head {
			t.Fatalf("after main moved to %s, recorded conflict = %q, want %q", push.After, pr.ConflictingHead, head)
		}
		if got := issuePhase(t, pool); got != phase.Testing {
			t.Fatalf("after main moved to %s, phase = %s, want testing", push.After, got)
		}
	}

	applyRefusingNothing(t, pool, readsAfter(2*time.Hour), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: seededClaim(t, claim.RoleTester), Summary: "tested", Verdict: "pass", Commit: forwardHead,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Retro {
		t.Fatalf("after the tester's pass, phase = %s, want retro", got)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Hour), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: seededClaim(t, claim.RoleImplementer), Summary: "retro done", Commit: forwardHead})
	if got := issuePhase(t, pool); got != phase.Merging {
		t.Fatalf("after retro's completion, phase = %s, want merging", got)
	}
	if task := startTask(t, pool, claim.RoleMerger); !strings.Contains(task, "sjawhar/legion#42") {
		t.Fatalf("the merger's task = %q, want the conflicting pull request", task)
	}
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

func TestAHeldParentReleasedIntoItsRetroLeavesTheMergeToTheMerger(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name  string
		child bool
	}{
		{name: "held before its retro, then released into it", child: true},
		{name: "control: nothing beneath it, into its retro at once"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := plannedConflictIssue(t, phase.Implementing, settledGreen("lint"), "implementer")
			seedTreeLifecycle(t, pool, key)
			if tc.child {
				seedAt(t, pool, stepChild(t, pool, heldParentChild, phase.Implementing, nil), phase.Implementing)
			}
			confirmsConflict(t, pool)
			completesImplementingAt(t, pool)
			if tc.child {
				assertPhase(t, pool, phase.Held)
				childLeavesDone(t, pool, readsAfter(3*time.Minute))
			}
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
		})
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

func TestAPlannerIsReadForAConflictOnHeadAndBasePushes(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		steps []string
		left  bool
		want  []string
	}{
		{name: "a planner after the implementer", steps: []string{"implementer", "planner", "reviewer"}, want: []string{"sjawhar/legion#42"}},
		{name: "a planner before the implementer with an open pull request", steps: []string{"planner", "implementer", "reviewer"}, want: []string{"sjawhar/legion#42"}},
		{name: "control: an issue outside the workflow", steps: []string{"implementer", "planner", "reviewer"}, left: true, want: []string{}},
	} {
		seed := func(t *testing.T) *pgxpool.Pool {
			t.Helper()
			pool := plannedConflictIssue(t, phase.Planning, settledGreen("ci"), tc.steps...)
			if tc.left {
				left := storedIssue(t, pool, "LEGION-208")
				left.Status = "backlog"
				seedIssue(t, pool, left)
			}
			return pool
		}
		t.Run(tc.name+", a head push", func(t *testing.T) {
			pool := seed(t)
			asked := []string{}
			applyRefusingNothing(t, pool, readingEngine(&asked), intake.PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42,
				Branch: "legion/LEGION-208", Base: "main", HeadSHA: headTwo, Before: conflictHead, Sender: "legion-implementer[bot]"})
			if !reflect.DeepEqual(asked, tc.want) {
				t.Fatalf("the head push in planning under %v asked reads of %v, want %v", tc.steps, asked, tc.want)
			}
		})
		t.Run(tc.name+", a base push", func(t *testing.T) {
			pool := seed(t)
			asked := []string{}
			applyRefusingNothing(t, pool, readingEngine(&asked), basePushOntoMain)
			if !reflect.DeepEqual(asked, tc.want) {
				t.Fatalf("the base push in planning under %v asked reads of %v, want %v", tc.steps, asked, tc.want)
			}
		})
	}
}
