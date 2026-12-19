package workflow

import (
	"reflect"
	"slices"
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
					worker := recordtest.LineRole(at)
					entry, run := entryRow(t, pool, worker), entryRunOf(t, pool, worker)
					var reads []string
					applyRefusingNothing(t, pool, readingEngine(&reads), basePushOntoMain)
					if !reflect.DeepEqual(reads, []string{"sjawhar/legion#42"}) {
						t.Fatalf("base push queued reads for %v, want [sjawhar/legion#42]", reads)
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
					entryStands(t, pool, worker, run, "the conflict")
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
		Role: claim.RoleTester, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleTester), Summary: "tested", Verdict: "pass", Commit: conflictHead,
		HandoffRecord: "test-1", HandoffVersion: 1})
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Fatalf("phase after the tester passes = %s, want reviewing", got)
	}
	entry, run := entryRow(t, pool, claim.RoleReviewer), entryRunOf(t, pool, claim.RoleReviewer)
	applyRefusingNothing(t, pool, readsAfter(2*time.Minute), conflictingRead(&record.BaseRules{Required: []string{"ci"}}))
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Errorf("conflict read after entry into reviewing sent %+v, want no merge request or reviewer hold", got)
	}
	if got := entryRow(t, pool, claim.RoleReviewer); !reflect.DeepEqual(got, entry) {
		t.Errorf("reviewer entry changed from %+v to %+v", entry, got)
	}
	entryStands(t, pool, claim.RoleReviewer, run, "the conflict read after the entry into reviewing")
}

func TestReviewFinishesBeforeAConflictBlocksApproval(t *testing.T) {
	t.Parallel()
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{})
	rules := &record.BaseRules{Required: []string{"ci"}}
	confirmsConflict(t, pool, rules)
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Fatalf("active technical review got %+v, want no merge request or hold", got)
	}

	var reads []PullRequestKey
	engine := readsAfter(2 * time.Minute)
	engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: "LEGION-208",
		Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "technical review finished, required CI cannot run",
		Commit: conflictHead, HandoffRecord: "review-1", HandoffVersion: 1})
	if !reflect.DeepEqual(reads, []PullRequestKey{{Repo: "sjawhar/legion", Number: 42}}) {
		t.Errorf("recording the technical review asked for reads of %v, want one read of sjawhar/legion#42", reads)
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
	if got := capNotices(t, pool, "review-stuck"); got != 0 {
		t.Errorf("review-stuck notices beside the merge request = %d, want none", got)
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

func TestAJoinedTechnicalReviewRequestsTheConflictingHeadsMerge(t *testing.T) {
	t.Parallel()
	pool, engine, root := joinRoot(t)
	implementerPasses(t, pool, engine, root.Key, conflictHead, "implement-1")
	rules := &record.BaseRules{Required: []string{"ci"}}
	confirmsConflict(t, pool, rules)
	if got := mergeForwardMessages(t, pool); len(got) != 0 {
		t.Fatalf("the active joined review got %+v, want no merge request before the technical handoff", got)
	}
	var reads []PullRequestKey
	engine.cfg.ReadMergeState = func(key PullRequestKey) { reads = append(reads, key) }
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: root.Key,
		Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "technical review finished, required pull_request CI cannot run",
		Commit: conflictHead, HandoffRecord: "review-1", HandoffVersion: 1})
	if !slices.Equal(reads, []PullRequestKey{{Repo: root.GitHubRepo, Number: 42}}) || capNotices(t, pool, "review-stuck") != 0 {
		t.Fatalf("the joined technical handoff queued reads %v and %d stuck notices, want one read and no notice", reads, capNotices(t, pool, "review-stuck"))
	}
	applyRefusingNothing(t, pool, readsAfter(3*time.Minute), conflictingRead(rules))
	pr := recordedPR(t, pool, root.Key)
	ask := pr.MergeForward
	if ask == nil || ask.Asked() != claim.RoleImplementer || ask.Head != conflictHead ||
		ask.Phase != phase.Testing || ask.Why != record.ConflictCheckNotGreen {
		t.Fatalf("after the joined technical review, merge request = %+v, want the implementer asked at testing for the missing check", ask)
	}
	if got := issuePhase(t, pool); got != phase.Testing {
		t.Fatalf("phase after requesting the merge = %s, want testing without approval", got)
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

func TestDeferredTechnicalReviewWithNoMergeTellsTheArchitect(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	conflictWithCI := conflictingRead(&record.BaseRules{Required: []string{"ci"}})
	running := conflictWithCI
	running.HeadChecks = record.HeadChecksRunning
	unread := conflictWithCI
	unread.HeadChecks = record.HeadChecksUnread
	mergeable := conflictWithCI
	mergeable.Mergeable, mergeable.MergeState = record.MergeabilityMergeable, record.MergeStateClean
	unknown := conflictWithCI
	unknown.Mergeable, unknown.MergeState = record.MergeabilityUnknown, record.MergeStateUnknown
	for _, tc := range []struct {
		name      string
		read      intake.Fact
		withoutCI bool
		pending   bool
		comment   bool
	}{
		{name: "the required check ran", read: conflictWithCI, comment: true},
		{name: "checks still running", read: running, withoutCI: true, pending: true},
		{name: "the check rollup was unread", read: unread, withoutCI: true, pending: true},
		{name: "no required check", read: conflictingRead(&record.BaseRules{Strict: true})},
		{name: "the read cleared the conflict", read: mergeable},
		{name: "the read had no mergeability answer", read: unknown, withoutCI: true, pending: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := settledGreen("ci")
			if tc.withoutCI {
				pr = settledGreen()
			}
			pr.ConflictingHead = conflictHead
			pool := seedConflictIssue(t, phase.Reviewing, "needs_review", pr)
			engine := readsAfter(time.Minute)
			var reads []PullRequestKey
			engine.cfg.ReadMergeState = func(pr PullRequestKey) { reads = append(reads, pr) }
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
				Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
				HandoffRecord: "review-1", HandoffVersion: 1})
			if !slices.Equal(reads, []PullRequestKey{{Repo: "sjawhar/legion", Number: 42}}) || capNotices(t, pool, "review-stuck") != 0 {
				t.Fatalf("the technical handoff must ask for one read before telling the architect; reads = %v", reads)
			}
			for _, elapsed := range []time.Duration{2 * time.Minute, 3 * time.Minute} {
				applyRefusingNothing(t, pool, readsAfter(elapsed), tc.read)
			}
			if got := issuePhase(t, pool); got != phase.Reviewing {
				t.Errorf("phase after the reads = %s, want reviewing", got)
			}
			if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
				t.Errorf("merge-forward messages = %+v, want none", messages)
			}
			if tc.pending {
				if got := capNotices(t, pool, "review-stuck"); got != 0 {
					t.Errorf("review-stuck notices before a deciding read = %d, want none", got)
				}
				applyRefusingNothing(t, pool, readsAfter(4*time.Minute), conflictWithCI)
				pr := recordedPR(t, pool, key)
				if ask, owed := record.OwedMergeForward(pr, storedIssue(t, pool, key), nil, phase.Reviewing); !owed || ask.Why != record.ConflictCheckNotGreen {
					t.Errorf("merge request after the deciding read = %+v, owed = %t", ask, owed)
				}
				if got := capNotices(t, pool, "review-stuck"); got != 0 {
					t.Errorf("review-stuck notices after the merge request = %d, want none", got)
				}
				return
			}
			if got := capNotices(t, pool, "review-stuck"); got != 1 {
				t.Errorf("review-stuck notices after two reads = %d, want one", got)
			}
			if tc.comment {
				seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
				applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.PullRequestReview{
					Repo: conflictWithCI.Repo, Number: conflictWithCI.Number, State: "commented",
					CommitID: conflictHead, Author: testReviewApp, Body: reviewBody("I cannot approve", conflictHead),
					SubmittedAt: firstConflictRead.Add(4 * time.Minute),
				})
				if got := reviewStuckNotices(t, pool); len(got) != 2 || got[1].Summary != byAnswer {
					t.Errorf("review-stuck notices after the reviewer's answer = %+v, want the read and the answer", got)
				}
			}
		})
	}
}

// Stored review joins defer the technical review's notice to GitHub's answer, in either order, and
// no time passing sends it: the entry sweep a day on leaves the wait as it was, and GitHub's answer
// for the head sends the notice. The tester's report must never carry the reviewer's deferred
// decision, even at the same conflicting head.
func TestAStoredJoinedTechnicalReviewWaitsForGitHubsAnswer(t *testing.T) {
	t.Parallel()
	const day = 24 * time.Hour
	for _, reviewerFirst := range []bool{false, true} {
		name, at := "tester+reviewer", phase.Testing
		if reviewerFirst {
			name, at = "reviewer+tester", phase.Reviewing
		}
		t.Run(name, func(t *testing.T) {
			pool, engine, root := joinRootInOrder(t, reviewerFirst)
			implementerPasses(t, pool, engine, root.Key, conflictHead, "implement-1")
			confirmsConflict(t, pool, &record.BaseRules{Required: []string{"ci"}})
			engine = readsAfter(2 * time.Minute)
			engine.cfg.ReadMergeState = func(PullRequestKey) {}
			testerReports(t, pool, engine, root.Key, "pass", conflictHead, "test-1", 0)
			if row := phaseRowOf(t, pool, claim.RoleTester); row.Decision != nil && row.Decision.DeferredStuck != nil {
				t.Fatalf("the tester's report stored a reviewer-only deferred decision: %+v", row.Decision)
			}
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: root.Key,
				Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "technical review finished", Commit: conflictHead,
				HandoffRecord: "review-1", HandoffVersion: 1})
			deferred := reviewerDecision(t, pool)
			if deferred == nil || deferred.DeferredStuck == nil {
				t.Fatalf("the joined technical review stored no deferred wait: %+v", deferred)
			}
			before := taskOf(t, pool, engine, root.Key)
			applyRefusingNothing(t, pool, readsAfter(day), intake.EntrySweep{})
			if got := capNotices(t, pool, "review-stuck"); got != 0 {
				t.Fatalf("joined review-stuck notices after a sweep a day on = %d, want none", got)
			}
			if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, deferred) {
				t.Fatalf("the sweep a day on changed the joined review's wait from %+v to %+v", deferred, got)
			}
			cleared := conflictingRead(nil)
			cleared.Mergeable, cleared.MergeState = record.MergeabilityMergeable, record.MergeStateClean
			applyRefusingNothing(t, pool, readsAfter(day+time.Minute), cleared)
			if got := reviewStuckNotices(t, pool); len(got) != 1 || got[0].Summary != byMergeState {
				t.Fatalf("joined review-stuck notices after GitHub's answer = %+v, want one by %q", got, byMergeState)
			}
			if got := reviewerDecision(t, pool); got != nil && got.DeferredStuck != nil {
				t.Errorf("GitHub's answer left the joined review's wait %+v", got.DeferredStuck)
			}
			if got := issuePhase(t, pool); got != at {
				t.Errorf("GitHub's answer moved the issue to %s, want %s", got, at)
			}
			if got := taskOf(t, pool, engine, root.Key); !reflect.DeepEqual(got, before) {
				t.Errorf("GitHub's answer changed the joined task from %+v to %+v", before, got)
			}
		})
	}
}

func TestRequestChangesAtARecordedConflictCountsAgainstTheCap(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(1)
	seedWorkBackIssue(t, pool, headOne)
	marksConflicting(t, pool, engine, headOne)
	pr := recordedPR(t, pool, "LEGION-208")
	if pr.ConflictingHead != headOne || pr.MergeForward != nil {
		t.Fatalf("fixture must hold a conflict without a merge request: %+v", pr)
	}
	reviewerRequestsChanges(t, pool, engine, "conflicting-head", headOne)
	if got := issuePhase(t, pool); got != phase.Implementing {
		t.Fatalf("phase after the request for changes = %s, want implementing", got)
	}
	if got := implementerConflictRounds(t, pool); got != 0 {
		t.Errorf("excused review rounds = %d, want none", got)
	}
	if got := capNotices(t, pool, "pr-blocked"); got != 1 {
		t.Errorf("pr-blocked notices = %d, want one at the cap of one", got)
	}
}
