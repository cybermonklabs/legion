package workflow

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

func TestAPullRequestFinishingOutsideMergingTellsTheArchitectOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		fact intake.Fact
		kind record.NoticeKind
		read intake.Fact
	}{
		{name: "merged early", fact: intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge"}, kind: "pr-merged"},
		{name: "closed without merging", fact: intake.PullRequestClosed{Repo: "sjawhar/legion", Number: 42}, kind: "pr-closed-unmerged",
			read: noneOpenAfter("LEGION-208", "sjawhar/legion", 42)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
			seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head",
				Failing: []string{}, CheckRuns: []record.AttemptRun{}})
			for _, id := range []string{"finished", "read", "redelivered"} {
				fact := tc.fact
				if id == "read" {
					if fact = tc.read; fact == nil {
						continue
					}
				}
				if _, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", id, fact, testEngine(config.DesignGateRootIssues, nil), admissionStub{}); err != nil {
					t.Fatalf("ApplyFact %s: %v", id, err)
				}
			}
			assertPhase(t, pool, phase.Reviewing)
			got := architectNotices(t, pool)
			if len(got) != 1 || got[0].Kind != tc.kind || got[0].Role != claim.RoleArchitect || !strings.Contains(got[0].Reason, "sjawhar/legion#42") ||
				!strings.Contains(got[0].Reason, string(phase.Reviewing)) {
				t.Fatalf("notices = %+v, want one %s to the architect naming sjawhar/legion#42 and the phase the issue was in, reviewing", got, tc.kind)
			}
			wantReads := 0
			if tc.read != nil {
				wantReads = 1
			}
			if reads := branchReadsOf(t, pool, "LEGION-208"); len(reads) != wantReads {
				t.Fatalf("the outbox holds the reads of the branch of LEGION-208 %+v, want %d: the redelivered close queues none", reads, wantReads)
			}
		})
	}
}

func TestAMergedPullRequestsApprovalAndItsRefusedMovesBackAgree(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}, phase.Reviewing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main",
		HeadSHA: headOne, MergeSHA: "merge", Failing: []string{}, Cancelled: []string{}, CheckRuns: []record.AttemptRun{},
		Mergeability: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, Claim: "review-claim"})
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: "implement-claim"})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
	engine := testEngine(config.DesignGateRootIssues, nil)
	apply := applyFacts(t, pool, engine)
	const reason = "its pull request has merged; a merged change never moves back"
	back := func(id string, requester claim.Role, from phase.Phase) {
		t.Helper()
		move := intake.BackwardMove{Issue: "LEGION-208", Requester: requester, To: phase.Implementing, Reason: "the spec changed"}
		if requester == claim.RoleArchitect {
			move = rootsMoveBack(t, pool, engine, "LEGION-208", phase.Implementing, "the spec changed")
		}
		result := apply(id, move)
		if refusalCode(result) != "BACKWARD_REFUSED" || !strings.Contains(result.Refusal.Message, reason) {
			t.Fatalf("the %s's move back = %+v; want BACKWARD_REFUSED saying %q", requester, result.Refusal, reason)
		}
		if got, pass := issuePhase(t, pool), implementerPass(t, pool); got != from || pass != 0 {
			t.Fatalf("after the %s's move back the issue is in %s with %d passes; want %s and none", requester, got, pass, from)
		}
	}

	back("reviewer-back", claim.RoleReviewer, phase.Reviewing)
	approval := intake.PullRequestReview{Repo: "sjawhar/legion", Number: 42, ID: 1, State: "approved", CommitID: headOne,
		HeadSHA: headOne, Author: testReviewApp, Body: "ship it", Submitted: reviewerSubmitted(headOne)}
	observeReviewWithoutMoving(t, pool, engine, "approval", approval)
	pull, reviewer := recordedPR(t, pool, "LEGION-208"), reviewerRow(t, pool)
	retained := record.ReviewDecision{State: approval.State, Head: headOne, Body: approval.Body, ReviewID: approval.ID}
	reviewer.Decision = &retained
	if got := engine.pullRound(phase.Reviewing, reviewer, &pull, true); got.outcome != roundApproved || pull.State != record.PullRequestMerged {
		t.Fatalf("the exact approval did not stand on the already-merged pull: review %+v, pull %+v", got, pull)
	}
	move(t, pool, engine, "LEGION-208", TriggerReviewApproved, record.TaskPlace{}, reviewer)
	if got := issuePhase(t, pool); got != phase.Accepting {
		t.Fatalf("after the approval the issue is in %s, want accepting", got)
	}
	back("architect-back", claim.RoleArchitect, phase.Accepting)
	if got := noticeKinds(t, pool, "LEGION-208"); !slices.Equal(got, []record.NoticeKind{record.OwnerStepNotice, "phase-finished"}) {
		t.Fatalf("notices %v, want the approval's owner-step and phase-finished alone", got)
	}
}

func TestALateCloseTellsTheArchitectNothingAndARedeliveredCloseNothingMore(t *testing.T) {
	t.Parallel()
	earlier, later := lateApplied.Add(-time.Hour), lateApplied.Add(time.Minute)
	pool := appliedEvents(t, record.PullRequestOpen)
	apply := applyFacts(t, pool, testEngine(config.DesignGateRootIssues, nil))
	for _, step := range []struct {
		id      string
		fact    intake.Fact
		head    string
		state   record.PullRequestState
		notices int
	}{
		{"late-close", lateClosed("head-b", earlier), "head-c", record.PullRequestOpen, 0},
		{"close", lateClosed("head-d", later), "head-d", record.PullRequestClosed, 0},
		{"read", noneOpenAfter("LEGION-208", "sjawhar/legion", 42), "head-d", record.PullRequestClosed, 1},
		{"redelivered-close", lateClosed("head-d", later), "head-d", record.PullRequestClosed, 1},
	} {
		apply(step.id, step.fact)
		if got, notices := pullRequestAt(t, pool), architectNotices(t, pool); got.head != step.head || got.state != step.state || len(notices) != step.notices {
			t.Fatalf("after %s the pull request is %+v, with architect notices %+v; want %s, %s, and %d", step.id, got, notices, step.head, step.state, step.notices)
		}
	}
	if reads := branchReadsOf(t, pool, "LEGION-208"); len(reads) != 1 {
		t.Fatalf("the outbox holds the reads of the branch %+v, want the one the close queued: the late and the redelivered closes queue none", reads)
	}
	assertPhase(t, pool, phase.Reviewing)
}

func TestASecondCloseTellsTheArchitectOnceWhicheverOrderItsReopenArrives(t *testing.T) {
	t.Parallel()
	reopened, closed := lateApplied.Add(time.Minute), lateApplied.Add(2*time.Minute)
	read := noneOpenAfter("LEGION-208", "sjawhar/legion", 42)
	for _, tc := range []struct {
		name  string
		facts []intake.Fact
	}{
		{"the reopen delivered first", []intake.Fact{lateReopened("head-c", reopened), lateClosed("head-d", closed), read}},
		{"the close delivered first", []intake.Fact{lateClosed("head-d", closed), lateReopened("head-c", reopened), read}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := appliedEvents(t, record.PullRequestClosed, tc.facts...)
			if got, notices := pullRequestAt(t, pool), architectNotices(t, pool); got.head != "head-d" || got.state != record.PullRequestClosed || len(notices) != 1 {
				t.Fatalf("the pull request is %+v, with architect notices %+v; want head-d, closed, and one notice", got, notices)
			}
		})
	}
}

func TestAClocklessCloseOfAClosedPullRequestTellsTheArchitectNothing(t *testing.T) {
	t.Parallel()
	pool := appliedEvents(t, record.PullRequestClosed, lateClosed("head-c", time.Time{}))
	if got, notices := pullRequestAt(t, pool), architectNotices(t, pool); got.state != record.PullRequestClosed || len(notices) != 0 {
		t.Fatalf("the pull request is %+v, with architect notices %+v; want closed, and none", got, notices)
	}
}

func TestAnIssueReachingMergingWithItsPullRequestMergedWaitsInVerifying(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedAt(t, pool, record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Retro, Generation: 1, Status: "retro", Rank: "U"}, phase.Retro)
	seedGate(t, pool, record.DesignGate{Issue: "LEGION-208", ArtifactID: "artifact-208", LatestVersion: 4, ApprovedVersion: new(4)})
	implementer := wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer})
	seedPR(t, pool, record.PullRequest{State: record.PullRequestMerged, Issue: "LEGION-208", Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head",
		MergeSHA: "merge", Failing: []string{}, CheckRuns: []record.AttemptRun{}})

	engine := mergingEngine()
	result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "api", "retro", intake.HandoffComplete{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: implementer, Generation: 1, Summary: "retro done", Commit: "head"}, completion(pool, engine, "retro"), engine, admissionStub{})
	if err != nil || result.Refusal != nil {
		t.Fatalf("ApplyFact retro = %#v, %v", result, err)
	}
	assertPhase(t, pool, phase.Verifying)
	var lingering bool
	if err := pool.QueryRow(context.Background(), "select linger_until is not null from issues where key = 'LEGION-208'").Scan(&lingering); err != nil || lingering {
		t.Fatalf("the root lingers = %t, %v; want no linger while it waits", lingering, err)
	}
	assertOutboxCount(t, pool, "linger_close", 0)
	if started := superviseRequests(t, pool, "start"); len(started) != 0 {
		t.Fatalf("the move started %v, want nobody: no merger, and no role works verifying", started)
	}
	if check := productionCheck(t, pool, "LEGION-208"); check != nil {
		t.Fatalf("the production check = %+v, want none at the merge", check)
	}
	if got := messageBodies(t, pool); len(got) != 0 {
		t.Fatalf("Dispatch messages = %q, want none: the daemon posts no packet", got)
	}
}

func architectNotices(t *testing.T, pool *pgxpool.Pool) []record.Notice {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select payload->>'kind', coalesce(payload->>'role', ''), coalesce(payload->>'reason', '') from outbox where kind = 'notice' and payload->>'role' = 'architect' order by id")
	if err != nil {
		t.Fatalf("read notices: %v", err)
	}
	defer rows.Close()
	notices := []record.Notice{}
	for rows.Next() {
		var notice record.Notice
		if err := rows.Scan(&notice.Kind, &notice.Role, &notice.Reason); err != nil {
			t.Fatalf("scan notice: %v", err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate notices: %v", err)
	}
	return notices
}
