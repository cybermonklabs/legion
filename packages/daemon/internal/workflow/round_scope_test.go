package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestARoundWaitsOnlyOnThePullRequestsThatMergeInIt(t *testing.T) {
	t.Parallel()
	const secondHead = "7001700170017001700170017001700170017001"
	second := intake.PullRequestLink{Repo: deployLink.Repo, Number: 7001}
	setup := func(t *testing.T, draftRead bool) (*pgxpool.Pool, *Engine, func(string, intake.Fact) intake.Result, record.Issue) {
		t.Helper()
		pool, engine, apply, root := reviewingWithLink(t)
		mustSpend(t, "both links", apply("both-links", linkEvent(t, pool, root.Key, "", 3, deployLink, second)))
		pull := githubrest.PullRequest{Number: second.Number, State: "open", Draft: draftRead, UpdatedAt: linkedAt}
		pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = "fix/later", secondHead, &githubrest.Repo{FullName: second.Repo}
		pull.Base.Ref, pull.Base.Repo = "main", &githubrest.Repo{FullName: second.Repo}
		read, id := intake.LinkRead("LEGION", root.Key, second.Repo, pull)
		mustSpend(t, "the read of the second link", apply(id, read))
		mustSpend(t, "L1's concluded checks", apply("checks-linked", intake.PullRequestChecks{Repo: deployLink.Repo, Number: deployLink.Number,
			HeadSHA: reviewLinkedHead, Generation: 1, Snapshot: "linked-checks", CheckRuns: []record.AttemptRun{{Name: "tests", ID: 1, Head: reviewLinkedHead}},
			Failing: []string{}, Cancelled: []string{}}))
		mustSpend(t, "L1's blocked merge state", apply("blocked-linked", intake.PullRequestMergeability{Repo: deployLink.Repo, Number: deployLink.Number,
			HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateBlocked,
			ReviewsRequested: new(1), HeadChecks: record.HeadChecksConcluded, ReadAt: linkedAt.Add(time.Minute)}))
		mustSpend(t, "P's clean merge state", apply("clean-own", intake.PullRequestMergeability{Repo: "sjawhar/legion", Number: 42,
			HeadSHA: headOne, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: linkedAt.Add(time.Minute)}))
		mustSpend(t, "L2's COMMENT", apply("comment-linked", reviewerReview(second.Repo, second.Number, secondHead, "commented", 2)))
		return pool, engine, apply, root
	}
	approveLinked := func(t *testing.T, apply func(string, intake.Fact) intake.Result) {
		t.Helper()
		mustSpend(t, "L1's approval", apply("approve-linked", reviewerReview(deployLink.Repo, deployLink.Number, reviewLinkedHead, "approved", 3)))
	}
	approveOwn := func(t *testing.T, apply func(string, intake.Fact) intake.Result) {
		t.Helper()
		mustSpend(t, "P's approval", apply("approve-own", reviewerReview("sjawhar/legion", 42, headOne, "approved", 4)))
	}
	complete := func(t *testing.T, apply func(string, intake.Fact) intake.Result) {
		t.Helper()
		mustSpend(t, "the reviewer's completion", apply("review-complete", intake.HandoffComplete{Issue: "LEGION-208", Generation: 1,
			Role: claim.RoleReviewer, Claim: reviewClaim, Summary: "reviewed", Commit: headOne, HandoffRecord: "review-1", HandoffVersion: 1}))
	}
	draftOf := func(t *testing.T, pool *pgxpool.Pool, number int, want bool) {
		t.Helper()
		pr := storedPullRequest(t, pool, deployLink.Repo, number)
		if pr == nil || pr.Draft != want {
			t.Fatalf("stored %s#%d = %+v, want draft %t", deployLink.Repo, number, pr, want)
		}
	}

	// Cases 1 and 3 to 7 are left out: a GitHub review does not decide a round (spec R27, INFRA-3570).
	t.Run("case 2: a ready link without approval still holds the round", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := setup(t, false)
		publish := roundScopeEvents(t, apply)
		publish(second.Number, secondHead, "fix/later", "converted_to_draft", true)
		draftOf(t, pool, deployLink.Number, false)
		draftOf(t, pool, second.Number, true)
		approveOwn(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "P approved but ready L1 has no approval while L2 is a draft")
		complete(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "ready L1 has no approval while L2 is a draft")
	})

	t.Run("case 8: a merge state GitHub reported while L1 was a draft tells nothing once L1 is ready", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, root := setup(t, false)
		approveLinked(t, apply)
		publish := roundScopeEvents(t, apply)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		mustSpend(t, "L1's merge state read while it is a draft", apply("draft-state-linked", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: linkedAt.Add(3 * time.Minute)}))
		approveOwn(t, apply)
		complete(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "ready L2 has only a COMMENT")
		told := len(noticesOf(t, pool, root.Key, "review-stuck"))
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil || linked.Draft || linked.MergeState != record.MergeStateUnread {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the merge state read while it was a draft unread", linked)
		}
		if got := len(noticesOf(t, pool, root.Key, "review-stuck")) - told; got != 0 {
			t.Fatalf("ready_for_review sent %d review-stuck notices on the merge state GitHub reported while L1 was a draft, want none", got)
		}
		stillOpen(t, pool, root.Key, phase.Reviewing, "L1 waits for a read of its merge state as a ready pull request")
	})

	t.Run("case 9: a merge state read while L1 was a draft and applied after it is ready tells nothing", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, false)
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		approveLinked(t, apply)
		publish := roundScopeEvents(t, apply)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		approveOwn(t, apply)
		complete(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "ready L2 has only a COMMENT")
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		ready := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if ready == nil || ready.Draft || ready.DraftChangedAt.IsZero() {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the daemon's clock of that change", ready)
		}
		told := len(noticesOf(t, pool, root.Key, "review-stuck"))
		inFlight := ready.DraftChangedAt.Add(-30 * time.Second)
		if inFlight.Before(ready.StateReadAt) {
			t.Fatalf("the in-flight read at %s is before the read the record holds at %s, which drops it for another reason", inFlight, ready.StateReadAt)
		}
		mustSpend(t, "the read taken while L1 was a draft", apply("in-flight-state", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: inFlight}))
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil || linked.Draft ||
			linked.MergeState != ready.MergeState || !linked.StateReadAt.Equal(ready.StateReadAt) {
			t.Fatalf("after the in-flight read L1 = %+v, want its merge state %s read at %s, as the ready L1 held them: the read was taken before GitHub marked it ready",
				linked, ready.MergeState, ready.StateReadAt)
		}
		if got := len(noticesOf(t, pool, root.Key, "review-stuck")) - told; got != 0 {
			t.Fatalf("the read taken while L1 was a draft sent %d review-stuck notices, want none", got)
		}
		mustSpend(t, "the read of the ready L1", apply("ready-state", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: ready.DraftChangedAt.Add(time.Minute)}))
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil ||
			linked.MergeState != record.MergeStateClean {
			t.Fatalf("after the read of the ready L1 = %+v, want its merge state clean", linked)
		}
	})

	t.Run("case 10: a merge state read before an event that leaves the draft flag as it is keeps the read", func(t *testing.T) {
		t.Parallel()
		pool, _, apply, _ := setup(t, false)
		publish := roundScopeEvents(t, apply)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		ready := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if ready == nil || ready.Draft || ready.DraftAt.IsZero() {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the clock of that observation", ready)
		}
		readAt := ready.DraftAt.Add(30 * time.Second)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "synchronize", false)
		if moved := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); moved == nil || moved.Draft ||
			!moved.DraftAt.After(readAt) || moved.HeadSHA != reviewLinkedHead {
			t.Fatalf("after the activity L1 = %+v, want it ready at %s with its draft observation after the read at %s", moved, reviewLinkedHead, readAt)
		}
		mustSpend(t, "the read taken before the activity", apply("read-before-activity", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: readAt}))
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil ||
			linked.MergeState != record.MergeStateClean || !linked.StateReadAt.Equal(readAt) {
			t.Fatalf("after the read L1 = %+v, want its merge state clean read at %s: the activity left the draft flag as it was", linked, readAt)
		}
	})

	t.Run("case 11: a draft answer read after the daemon recorded L1 ready is kept when the converted_to_draft event is lost", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, _ := setup(t, false)
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		publish := roundScopeEvents(t, apply)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		ready := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if ready == nil || ready.Draft || ready.DraftChangedAt.IsZero() {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the daemon's clock of that change", ready)
		}
		readAt := ready.DraftChangedAt.Add(time.Minute)
		if readAt.Before(ready.StateReadAt) {
			t.Fatalf("the read at %s is before the read the record holds at %s, which drops it for another reason", readAt, ready.StateReadAt)
		}
		mustSpend(t, "the read after the lost conversion", apply("read-after-lost-draft", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: readAt}))
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil ||
			linked.MergeState != record.MergeStateDraft || !linked.StateReadAt.Equal(readAt) {
			t.Fatalf("after the read L1 = %+v, want its merge state draft read at %s: GitHub's answer is the only sign of the lost conversion", linked, readAt)
		}
	})

	t.Run("case 12: a draft answer that arrived before the daemon recorded L1 a draft is kept while L1 is a draft", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, _ := setup(t, false)
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		publish := roundScopeEvents(t, apply)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		draft := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if draft == nil || !draft.Draft || draft.DraftChangedAt.IsZero() {
			t.Fatalf("after converted_to_draft L1 = %+v, want it a draft with the daemon's clock of that change", draft)
		}
		readAt := draft.DraftChangedAt.Add(-30 * time.Second)
		if readAt.Before(draft.StateReadAt) {
			t.Fatalf("the read at %s is before the read the record holds at %s, which drops it for another reason", readAt, draft.StateReadAt)
		}
		mustSpend(t, "the draft answer for the draft L1", apply("draft-answer-for-draft", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: readAt}))
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil ||
			linked.MergeState != record.MergeStateDraft || !linked.StateReadAt.Equal(readAt) {
			t.Fatalf("after the read L1 = %+v, want its merge state draft read at %s: the record holds L1 a draft, as the answer says", linked, readAt)
		}
	})

	t.Run("case 13: a draft answer with no read time is not dropped by the draft fence", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, _ := setup(t, false)
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		publish := roundScopeEvents(t, apply)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		ready := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if ready == nil || ready.Draft || ready.DraftChangedAt.IsZero() {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the daemon's clock of that change", ready)
		}
		mustSpend(t, "the draft answer with no read time", apply("draft-answer-unclocked", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded}))
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil || linked.MergeState != record.MergeStateDraft {
			t.Fatalf("after the read L1 = %+v, want its merge state draft: a fact with no read time is not ordered against the ready record", linked)
		}
	})
}

func roundScopeEvents(t *testing.T, apply func(string, intake.Fact) intake.Result) func(int, string, string, string, bool) {
	t.Helper()
	sequence := 0
	return func(number int, head, branch, action string, draft bool) {
		t.Helper()
		sequence++
		updatedAt := linkedAt.Add(time.Duration(sequence) * time.Minute)
		var fact intake.Fact
		switch action {
		case "converted_to_draft", "ready_for_review":
			fact = intake.PullRequestDraft{Repo: deployLink.Repo, Number: number, HeadSHA: head, Draft: action == "converted_to_draft", UpdatedAt: updatedAt}
		case "synchronize":
			fact = intake.PullRequestSynchronized{Repo: deployLink.Repo, Number: number, Branch: branch, HeadSHA: head, Base: "main",
				UpdatedAt: updatedAt, Draft: new(draft)}
		default:
			t.Fatalf("no fact is GitHub's pull_request action %q", action)
		}
		apply(fmt.Sprintf("round-scope-%d-%s-%d", number, action, sequence), fact)
	}
}
