package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
)

func TestConflictDoesNotInterruptActiveRound(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Testing, phase.Reviewing} {
		t.Run(string(at), func(t *testing.T) {
			pool := seedConflictIssue(t, at, PhaseStatus(at), record.PullRequest{})
			worker := recordtest.LineRole(at)
			entry, run := entryRow(t, pool, worker), entryRunOf(t, pool, worker)
			var reads []string
			applyRefusingNothing(t, pool, readingEngine(&reads), basePushOntoMain)
			if !reflect.DeepEqual(reads, []string{"sjawhar/legion#42"}) {
				t.Fatalf("base push queued reads for %v, want [sjawhar/legion#42]", reads)
			}
			confirmsConflict(t, pool)
			if pr := recordedPR(t, pool, "LEGION-208"); pr.ConflictingHead != conflictHead {
				t.Errorf("recorded conflict = %q, want %s", pr.ConflictingHead, conflictHead)
			}
			assertNothingActed(t, pool, at)
			if got := entryRow(t, pool, worker); !reflect.DeepEqual(got, entry) {
				t.Errorf("worker entry changed from %+v to %+v", entry, got)
			}
			entryStands(t, pool, worker, run, "the conflict")
		})
	}
}

func TestReviewStartsWithARecordedConflict(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{ConflictingHead: conflictHead, Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty}
	pool := plannedConflictIssue(t, phase.Testing, pr, "implementer", "tester", "reviewer")
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Summary: "tested", Verdict: "pass", Commit: conflictHead,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("phase after the tester passes = %s, want reviewing", got)
	}
	entry, run := entryRow(t, pool, claim.RoleReviewer), entryRunOf(t, pool, claim.RoleReviewer)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), conflictingRead())
	if got := entryRow(t, pool, claim.RoleReviewer); !reflect.DeepEqual(got, entry) {
		t.Errorf("reviewer entry changed from %+v to %+v", entry, got)
	}
	entryStands(t, pool, claim.RoleReviewer, run, "the conflict read after the entry into reviewing")
}

func TestTesterFailureAtARecordedConflictCountsAsWorkBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Read the testing result."})
	seedWorkBackIssue(t, pool, headOne)
	marksConflicting(t, pool, engine, headOne)
	pr := recordedPR(t, pool, "LEGION-208")
	if pr.ConflictingHead != headOne {
		t.Fatalf("fixture must hold a confirmed conflict: %+v", pr)
	}
	testerFails(t, pool, engine, "conflicting-head")
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Errorf("phase after the tester fails = %s, want implementing", got)
	}
	if got := backwardMoves(t, pool)["testing-implementing"]; got != 1 {
		t.Errorf("testing-implementing moves = %d, want 1", got)
	}
	if got := hookPrompts(t, pool); len(got) != 1 || got[0].Hook != "work-back" || got[0].Count != 1 {
		t.Errorf("hook prompts = %+v, want one work-back prompt at count 1", got)
	}
}
