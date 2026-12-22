package workflow

import (
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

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
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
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

func TestTesterFailureAtARecordedConflictCountsAsWorkBack(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	engine := workBackEngine(Hook{Name: "work-back", On: HookEventWorkBack, Every: 1,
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
		{name: "the read failed", read: intake.PullRequestMergeStateUnread{Repo: conflictWithCI.Repo, Number: conflictWithCI.Number, HeadSHA: conflictHead}, withoutCI: true, pending: true},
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
			if !slices.Equal(reads, []PullRequestKey{{Repo: "sjawhar/legion", Number: 42}}) || noticeCount(t, pool, "review-stuck") != 0 {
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
				if got := noticeCount(t, pool, "review-stuck"); got != 0 {
					t.Errorf("review-stuck notices before a deciding read = %d, want none", got)
				}
				applyRefusingNothing(t, pool, readsAfter(4*time.Minute), conflictWithCI)
				pr := recordedPR(t, pool, key)
				if ask, owed := record.OwedMergeForward(pr, storedIssue(t, pool, key), nil, phase.Reviewing); !owed || ask.Why != record.ConflictCheckNotGreen {
					t.Errorf("merge request after the deciding read = %+v, owed = %t", ask, owed)
				}
				if got := noticeCount(t, pool, "review-stuck"); got != 0 {
					t.Errorf("review-stuck notices after the merge request = %d, want none", got)
				}
				return
			}
			if got := noticeCount(t, pool, "review-stuck"); got != 1 {
				t.Errorf("review-stuck notices after two reads = %d, want one", got)
			}
			if tc.comment {
				seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
				applyRefusingNothing(t, pool, readsAfter(4*time.Minute), intake.PullRequestReview{
					Repo: conflictWithCI.Repo, Number: conflictWithCI.Number, State: "commented",
					CommitID: conflictHead, Author: testReviewApp, Body: "I cannot approve", Submitted: reviewerSubmitted(conflictHead),
					SubmittedAt: firstConflictRead.Add(4 * time.Minute),
				})
				if got := reviewStuckNotices(t, pool); len(got) != 2 || got[1].Summary != byAnswer {
					t.Errorf("review-stuck notices after the reviewer's answer = %+v, want the read and the answer", got)
				}
			}
		})
	}
}

// A deferred technical read at the conflicting head waits through reads of GitHub's merge state
// that name `dirty` beside a `mergeable` GitHub has not computed: such a read confirms no conflict,
// so the wait stands and nobody is told, and the daemon's readers read the head again
// (classify.MergeAnswerIncomplete; CoreDeletions gap 9). The read that confirms the conflict, with
// the head's checks concluded and the base's required check green, ends the wait and tells the
// architect once (R27, "A report at a conflicting head"). The `dirty` reads carry no rollup of the
// head's checks, as the ladder's REST read of the pull request carries none.
func TestADeferredTechnicalReadWaitsThroughADirtyAnswerWithMergeableNull(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pr := settledGreen("ci")
	pr.ConflictingHead = conflictHead
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", pr)
	engine := readsAfter(time.Minute)
	engine.cfg.ReadMergeState = func(PullRequestKey) {}
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
		Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
		HandoffRecord: "review-1", HandoffVersion: 1})
	if got := reviewerDecision(t, pool); got == nil || got.DeferredStuck == nil {
		t.Fatalf("the technical handoff at the conflicting head left the decision %+v, want its read deferred", got)
	}
	confirming := conflictingRead(&record.BaseRules{Required: []string{"ci"}})
	dirtyNull := confirming
	dirtyNull.Mergeable, dirtyNull.HeadChecks = record.MergeabilityUnknown, record.HeadChecksUnread
	for _, elapsed := range []time.Duration{2 * time.Minute, 3 * time.Minute} {
		applyRefusingNothing(t, pool, readsAfter(elapsed), dirtyNull)
	}
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("review-stuck notices after two dirty reads with mergeable null = %d, want none", got)
	}
	if got := reviewerDecision(t, pool); got == nil || got.DeferredStuck == nil {
		t.Fatalf("two dirty reads with mergeable null left the decision %+v, want the read still deferred", got)
	}
	if pr := recordedPR(t, pool, key); pr.ConflictingHead != conflictHead {
		t.Fatalf("the record holds %q conflicting after the dirty reads, want the conflict of %s kept", pr.ConflictingHead, conflictHead)
	}
	applyRefusingNothing(t, pool, readsAfter(4*time.Minute), confirming)
	if got := noticeCount(t, pool, "review-stuck"); got != 1 {
		t.Fatalf("review-stuck notices after the confirming read = %d, want one", got)
	}
	if got := reviewerDecision(t, pool); got != nil && got.DeferredStuck != nil {
		t.Fatalf("the confirming read left the decision %+v, want the deferred read ended", got)
	}
	if got := issuePhase(t, pool); got != phase.Reviewing {
		t.Errorf("phase after the reads = %s, want reviewing", got)
	}
	if messages := mergeForwardMessages(t, pool); len(messages) != 0 {
		t.Errorf("merge-forward messages = %+v, want none: the base's required check is green", messages)
	}
}

func TestDeferredTechnicalReviewWaitExpiresWithoutGitHub(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{ConflictingHead: conflictHead})
	engine := readsAfter(time.Minute)
	engine.cfg.ReadMergeState = func(PullRequestKey) {}
	reviewer := wakeTokenOf(t, key, claim.RoleReviewer)
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
		Claim: reviewer, Summary: "technical review finished", Commit: conflictHead,
		HandoffRecord: "review-1", HandoffVersion: 1})
	bound := 31 * time.Minute // The handoff at minute 1 gets 30 minutes.
	if applied := heldReleaseDuePoints(t, pool, readsAfter(bound-time.Millisecond), key); len(applied) != 0 {
		t.Fatalf("points applied before the bound = %q, want none", applied)
	}
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("review-stuck notices before the bound = %d, want none", got)
	}
	if applied := heldReleaseDuePoints(t, pool, readsAfter(bound), key); len(applied) != 1 ||
		applied[0] != "technical_read LEGION-208/default/4/technical-read work" {
		t.Fatalf("points at the bound = %q, want the review's work point", applied)
	}
	if applied := heldReleaseDuePoints(t, pool, readsAfter(bound+time.Minute), key); len(applied) != 0 {
		t.Fatalf("points after the expiry = %q, want none", applied)
	}
	if got := reviewStuckNotices(t, pool); len(got) != 1 || got[0].Summary != "the wait for a merge-state answer expired" ||
		got[0].Role != claim.RoleReviewer || got[0].Phase != phase.Reviewing || got[0].Topic != "notifications.role."+string(reviewer) {
		t.Fatalf("review-stuck notices after point delivery = %+v, want one expiry notice for %s in reviewing", got, reviewer)
	}
	want := &record.ReviewDecision{Stuck: []string{"undecided@" + conflictHead}}
	if got := reviewerDecision(t, pool); !reflect.DeepEqual(got, want) {
		t.Errorf("decision after expiry = %+v, want only the deduplication mark %+v and no remaining wait", got, want.Stuck)
	}
	// A later answer removes the conflict, not the fact that the same missing verdict was told.
	after := bound + 2*time.Minute
	readAt := firstConflictRead.Add(after)
	applyRefusingNothing(t, pool, readsAfter(after), intake.PullRequestMergeability{
		Repo: "sjawhar/legion", Number: 42, Base: "main", HeadSHA: conflictHead,
		Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean, ReadAt: readAt,
	})
	if pr := recordedPR(t, pool, key); !pr.StateReadAt.Equal(readAt) || pr.ConflictingHead != "" {
		t.Fatalf("the later GitHub fact did not apply: read at %v, conflicting head %q", pr.StateReadAt, pr.ConflictingHead)
	}
	if got := reviewStuckNotices(t, pool); len(got) != 1 {
		t.Fatalf("the later GitHub fact left notices %+v, want only the one sent at expiry", got)
	}
}

// A merge forward owed for the head a deferred technical review waits on takes the place of the
// review-stuck notice the wait's expiry would tell: the expiry ends the wait and tells nobody. The
// review's work point hands the core the wait and its pull request as the record holds them, and
// the core decides both.
func TestAnOwedMergeForwardTakesThePlaceOfAnExpiredTechnicalReviewsNotice(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{ConflictingHead: conflictHead})
	engine := readsAfter(time.Minute)
	engine.cfg.ReadMergeState = func(PullRequestKey) {}
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
		Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
		HandoffRecord: "review-1", HandoffVersion: 1})
	if got := reviewerDecision(t, pool); got == nil || got.DeferredStuck == nil {
		t.Fatalf("UNKNOWN: the technical review's completion left the decision %+v, want its wait: the case's premise", got)
	}
	pr := recordedPR(t, pool, key)
	pr.MergeForward = &record.MergeForward{Head: conflictHead, Base: "main", Role: claim.RoleImplementer, Phase: phase.Reviewing,
		Why: record.ConflictMergeNext, AskedAt: firstConflictRead}
	seedRecord(t, pool, func(tx pgx.Tx) error { return record.NewStore().PutPullRequest(t.Context(), tx, pr) })
	bound := 31 * time.Minute // The handoff at minute 1 gets 30 minutes.
	if applied := heldReleaseDuePoints(t, pool, readsAfter(bound), key); len(applied) != 1 ||
		applied[0] != "technical_read LEGION-208/default/4/technical-read work" {
		t.Fatalf("points at the bound = %q, want the review's work point", applied)
	}
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("review-stuck notices after the expiry = %d, want none: the owed merge forward takes the notice's place", got)
	}
	if got := reviewerDecision(t, pool); got != nil && got.DeferredStuck != nil {
		t.Fatalf("the expiry left the decision %+v, want its wait ended", got)
	}
}

// A deferred technical review's wait on a pull request of the repository the issue left, after a
// correction moved the issue (record.LeftBehind), names no pull request of the issue's: its work
// point ends the wait and tells nobody (workflowcore's technicalReadSubject loads no awaited pull
// request). The control is the same wait with the issue still on the pull request's repository,
// whose point tells the owner the round is stuck.
func TestATechnicalReadOnAPullRequestTheIssueLeftEndsWithoutANotice(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	for _, tc := range []struct {
		name      string
		corrected bool
		notices   int
	}{
		{"the issue still on the pull request's repository", false, 1},
		{"the issue corrected to another repository", true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{ConflictingHead: conflictHead})
			engine := readsAfter(time.Minute)
			engine.cfg.ReadMergeState = func(PullRequestKey) {}
			applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
				Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
				HandoffRecord: "review-1", HandoffVersion: 1})
			if got := reviewerDecision(t, pool); got == nil || got.DeferredStuck == nil {
				t.Fatalf("UNKNOWN: the technical review's completion left the decision %+v, want its wait: the case's premise", got)
			}
			if tc.corrected {
				var corrected bool
				seedRecord(t, pool, func(tx pgx.Tx) error {
					var err error
					corrected, err = record.NewStore().CorrectIssueRepository(t.Context(), tx, key, "acme/elsewhere", "main",
						"acme/elsewhere", firstConflictRead.Add(2*time.Minute))
					return err
				})
				if !corrected {
					t.Fatalf("UNKNOWN: the correction left %s on sjawhar/legion: the case's premise", key)
				}
				if pr := storedPullRequest(t, pool, "sjawhar/legion", 42); pr == nil || pr.State != record.PullRequestOpen ||
					pr.Issue != key || pr.Linked || pr.HeadSHA != conflictHead {
					t.Fatalf("UNKNOWN: sjawhar/legion#42 is %+v, want it open, %s's, not linked, at %s: the case's premise", pr, key, conflictHead)
				}
			}
			bound := 31 * time.Minute // The handoff at minute 1 gets 30 minutes.
			if applied := heldReleaseDuePoints(t, pool, readsAfter(bound), key); len(applied) != 1 ||
				applied[0] != "technical_read LEGION-208/default/4/technical-read work" {
				t.Fatalf("points at the bound = %q, want the review's work point", applied)
			}
			if got := noticeCount(t, pool, "review-stuck"); got != tc.notices {
				t.Fatalf("review-stuck notices after the expiry = %d, want %d", got, tc.notices)
			}
			if got := reviewerDecision(t, pool); got != nil && got.DeferredStuck != nil {
				t.Fatalf("the expiry left the decision %+v, want its wait ended", got)
			}
		})
	}
}

// standSerialReviewFixture moves the task, not the issue's derived phase copy, while preserving
// the reviewer's deferred decision and its run.
func standSerialReviewFixture(t *testing.T, pool *pgxpool.Pool, issue record.Issue, at phase.Phase) {
	t.Helper()
	place, ok := record.PlaceOn(phase.Order, at)
	if !ok {
		t.Fatalf("default plan has no %s step", at)
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		records := record.NewStore()
		return records.MoveTask(t.Context(), tx, storedTaskID(t, tx, records, issue.Key, issue.Generation, "default"), place, record.TaskRunning)
	})
	standAsRows(t, pool, issue.Key)
}

// A point in serial testing must leave the wait attached to the review it is for.
func TestADeferredTechnicalReviewDoesNotExpireInUnrelatedTesting(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{ConflictingHead: conflictHead})
	engine := readsAfter(time.Minute)
	engine.cfg.ReadMergeState = func(PullRequestKey) {}
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
		Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
		HandoffRecord: "review-1", HandoffVersion: 1})
	before := reviewerDecision(t, pool)
	issue := issueOf(t, pool, engine, key)
	standSerialReviewFixture(t, pool, issue, phase.Testing)
	bound := 31 * time.Minute
	if applied := heldReleaseDuePoints(t, pool, readsAfter(bound), key); len(applied) != 1 {
		t.Fatalf("points during unrelated testing = %q, want delivery of the review's work point", applied)
	}
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("an unrelated testing phase got %d review-stuck notices, want none", got)
	}
	if got := reviewerDecision(t, pool); before == nil || before.DeferredStuck == nil || !reflect.DeepEqual(got, before) {
		t.Fatalf("unrelated testing changed the review's wait from %+v to %+v", before, got)
	}
	standSerialReviewFixture(t, pool, issue, phase.Reviewing)
	heldReleaseDuePoints(t, pool, readsAfter(bound+time.Minute), key)
	if got := noticeCount(t, pool, "review-stuck"); got != 1 {
		t.Fatalf("the resumed serial review got %d deadline notices, want one", got)
	}
}

// A wait for a head the pull request has left is dead even while serial testing holds a
// live wait. Its point must clear the wait without telling the architect.
func TestADeferredTechnicalReviewPointClearsADeadWaitInSerialTesting(t *testing.T) {
	t.Parallel()
	const key = "LEGION-208"
	pool := seedConflictIssue(t, phase.Reviewing, "needs_review", record.PullRequest{ConflictingHead: conflictHead})
	engine := readsAfter(time.Minute)
	engine.cfg.ReadMergeState = func(PullRequestKey) {}
	applyRefusingNothing(t, pool, engine, intake.HandoffComplete{Generation: 1, Issue: key, Role: claim.RoleReviewer,
		Claim: wakeTokenOf(t, key, claim.RoleReviewer), Summary: "technical review finished", Commit: conflictHead,
		HandoffRecord: "review-1", HandoffVersion: 1})
	issue := issueOf(t, pool, engine, key)
	at := readsAfter(31 * time.Minute)
	standSerialReviewFixture(t, pool, issue, phase.Testing)
	moved := recordedPR(t, pool, key)
	moved.HeadSHA = forwardHead
	seedPR(t, pool, moved)
	if applied := heldReleaseDuePoints(t, pool, at, key); len(applied) != 1 {
		t.Fatalf("points for the dead wait = %q, want delivery of the review's work point", applied)
	}
	if got := reviewerDecision(t, pool); got != nil && got.DeferredStuck != nil {
		t.Fatalf("the point left the dead wait in serial testing: %+v", got)
	}
	if got := noticeCount(t, pool, "review-stuck"); got != 0 {
		t.Fatalf("the point of a dead wait sent %d review-stuck notices, want none", got)
	}
	if applied := heldReleaseDuePoints(t, pool, readsAfter(32*time.Minute), key); len(applied) != 0 {
		t.Fatalf("points after clearing the dead wait = %q, want none", applied)
	}
}
