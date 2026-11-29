package workflow

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestConflictDoesNotInterruptActiveRound(t *testing.T) {
	t.Parallel()
	for _, at := range []phase.Phase{phase.Testing, phase.Reviewing} {
		t.Run(string(at), func(t *testing.T) {
			for _, tc := range []struct {
				name  string
				rules *record.BaseRules
			}{
				{"required_check_missing", &record.BaseRules{Required: []string{"ci"}}},
				{"strict_base", &record.BaseRules{Required: []string{"ci"}, Strict: true}},
				{"unread_rules", &record.BaseRules{Unread: "HTTP 502"}},
			} {
				t.Run(tc.name, func(t *testing.T) {
					pool := seedConflictIssue(t, at, PhaseStatus(at), record.PullRequest{})
					worker := RoleFor(at)
					entry := entryRow(t, pool, worker)
					var reads []string
					applyRefusingNothing(t, pool, readingEngine(&reads), basePushOntoMain)
					if !reflect.DeepEqual(reads, []string{"LEGION-208"}) {
						t.Fatalf("base push queued reads for %v, want [LEGION-208]", reads)
					}
					confirmsConflict(t, pool, tc.rules)
					pr := recordedPR(t, pool, "LEGION-208")
					if pr.ConflictingHead != conflictHead || pr.MergeForward != nil {
						t.Errorf("recorded conflict = %q, merge request = %+v; want %q and no request", pr.ConflictingHead, pr.MergeForward, conflictHead)
					}
					assertNothingActed(t, pool, at)
					if got := entryRow(t, pool, worker); !reflect.DeepEqual(got, entry) {
						t.Errorf("worker entry changed from %+v to %+v", entry, got)
					}
				})
			}
		})
	}
}

func TestReviewStartsWithARecordedConflict(t *testing.T) {
	t.Parallel()
	pr := record.PullRequest{ConflictingHead: conflictHead, Mergeability: record.MergeabilityConflicting, MergeState: record.MergeStateDirty}
	pool := plannedConflictIssue(t, phase.Testing, pr, "implementer", "tester", "reviewer")
	applyRefusingNothing(t, pool, readsAfter(time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleTester, Claim: "tester-claim", Summary: "tested", Verdict: "pass", Commit: conflictHead,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("phase after the tester passes = %s, want reviewing", got)
	}
	entry := entryRow(t, pool, claim.RoleReviewer)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), conflictingRead(&record.BaseRules{Required: []string{"ci"}}))
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Errorf("conflict read after entry into reviewing sent %+v, want no merge request or reviewer hold", got)
	}
	if got := entryRow(t, pool, claim.RoleReviewer); !reflect.DeepEqual(got, entry) {
		t.Errorf("reviewer entry changed from %+v to %+v", entry, got)
	}
}

func TestReviewFinishesBeforeAConflictBlocksApproval(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{})
	rules := &record.BaseRules{Required: []string{"ci"}}
	confirmsConflict(t, pool, rules)
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Fatalf("active technical review got %+v, want no merge request or hold", got)
	}

	var reads []string
	engine := readsAfter(2 * time.Minute)
	engine.cfg.ReadMergeState = func(key string) { reads = append(reads, key) }
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleReviewer, Claim: "reviewer-claim", Summary: "technical review finished, required CI cannot run",
		Commit: conflictHead, HandoffRecord: "review-1", HandoffVersion: 1})
	if !reflect.DeepEqual(reads, []string{"LEGION-208"}) {
		t.Errorf("recording the technical review asked for reads of %v, want one read of LEGION-208", reads)
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead(rules))
	pr := recordedPR(t, pool, "LEGION-208")
	ask := pr.MergeForward
	if ask == nil || ask.Asked() != claim.RoleImplementer || ask.Head != conflictHead || ask.Phase != phase.Reviewing ||
		ask.Why != record.ConflictCheckNotGreen {
		t.Fatalf("after the technical review, merge request = %+v, want request for the blocked review head", ask)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("phase after requesting the merge = %s, want reviewing without an approval", got)
	}
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.PullRequestSynchronized{
		Repo: pr.Repo, Number: pr.Number, Branch: pr.Branch, Base: pr.Base, HeadSHA: forwardHead, Before: conflictHead})
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), intake.PullRequestMergeability{
		Repo: pr.Repo, Number: pr.Number, Base: pr.Base, HeadSHA: forwardHead,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean})
	applyRefusingNothing(t, pool, readsAfter(5*time.Minute), settledRunsAt(forwardHead, 1,
		[]record.AttemptRun{{Name: "ci", ID: 2, Conclusion: record.RunSucceeded}}))
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("phase after the merge forward lands = %s, want reviewing until the new head is approved", got)
	}
	approvesAsTheReviewer(t, pool, readsAfter(6*time.Minute), 1, forwardHead, firstConflictRead.Add(6*time.Minute))
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("phase after approval of the new head = %s, want accepting", got)
	}
}

func TestTestingWithdrawsTheImplementersMergeRequest(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Implementing, "in_progress", record.PullRequest{})
	confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
	askedOnce(t, pool, phase.Implementing, "in_progress", record.ConflictCheckNotGreen, "")
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleImplementer, Claim: "implement-claim", Summary: "implemented", Commit: conflictHead,
		HandoffRecord: "implement-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("phase after implementation = %s, want testing", got)
	}
	forward := recordedPR(t, pool, "LEGION-208").MergeForward
	if forward == nil || !forward.Withdrawn {
		t.Errorf("merge request = %+v, want the original request marked withdrawn", forward)
	}
	messages := mergeForwardMessages(t, pool)
	if len(messages) != 2 || messages[1].Role != claim.RoleImplementer || messages[1].Step != record.MergeForwardWithdrawn {
		t.Errorf("merge-forward messages = %+v, want only the implementer's ask and its withdrawal", messages)
	}
}

func TestTesterFailureAtARecordedConflictCountsAsWorkBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(50, Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
		Roles: []claim.Role{claim.RoleImplementer}, Prompt: "Read the testing result."})
	seedWorkBackIssue(t, pool, headOne)
	marksConflicting(t, pool, engine, headOne)
	pr := recordedPR(t, pool, "LEGION-208")
	if pr.ConflictingHead != headOne || pr.MergeForward != nil {
		t.Fatalf("fixture must hold a confirmed conflict without a merge request: %+v", pr)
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
