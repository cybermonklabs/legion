package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// A round waits only on the pull requests that merge in it, while an open draft still holds the
// close. The cases catch judging drafts in the round, dropping their close hold, dropping ready
// links without an approval, losing draft in a link read, and ignoring GitHub's draft events.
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
	accepted := func(t *testing.T, pool *pgxpool.Pool, after string) {
		t.Helper()
		stillOpen(t, pool, "LEGION-208", phase.Accepting, after+": the round must be approved")
		if decision := reviewerRow(t, pool).Decision; decision == nil || decision.State != "approved" || decision.Head != headOne {
			t.Fatalf("after %s P's decision is %+v, want approved at %s", after, decision, headOne)
		}
	}
	draftOf := func(t *testing.T, pool *pgxpool.Pool, number int, want bool) {
		t.Helper()
		pr := storedPullRequest(t, pool, deployLink.Repo, number)
		if pr == nil || pr.Draft != want {
			t.Fatalf("stored %s#%d = %+v, want draft %t", deployLink.Repo, number, pr, want)
		}
	}
	finish := func(t *testing.T, pool *pgxpool.Pool, apply func(string, intake.Fact) intake.Result, root record.Issue) {
		t.Helper()
		finished := noticesOf(t, pool, root.Key, "phase-finished")
		if len(finished) == 0 {
			t.Fatal("the approved round sent no acceptance notice")
		}
		for _, name := range []string{linkedPR, "acme/deploy#7001"} {
			if clause := clauseAfter(finished[len(finished)-1].Reason, name); !strings.Contains(clause, "draft") {
				t.Fatalf("the acceptance notice classes %s as %q, want a draft: %q", name, clause, finished[len(finished)-1].Reason)
			}
		}
		mustSpend(t, "sign-off", apply("sign-off", intake.SignOff{Issue: root.Key, Generation: 1,
			By: claim.Token(treeRoleToken(t, root.Key, claim.RoleArchitect)), Entry: record.StepEntry{Place: placeOf("step", 5), Starts: 1}}))
		mustSpend(t, "retro completes", apply("retro-done", intake.HandoffComplete{Issue: root.Key, Generation: 1,
			Role: claim.RoleImplementer, Claim: claim.Token(treeRoleToken(t, root.Key, claim.RoleImplementer)), Summary: "retro done", Commit: headOne}))
		merger := lastStart(t, pool, root.Key, claim.RoleMerger)
		if !strings.Contains(merger, "Pull request: "+ownPR) {
			t.Fatalf("the merger's task = %q, want P as its own pull request", merger)
		}
		for _, name := range []string{linkedPR, "acme/deploy#7001"} {
			if clause := clauseAfter(merger, name); !strings.Contains(clause, "draft") || !strings.Contains(clause, "not merge") {
				t.Fatalf("the merger's task classes %s as %q, want a draft it does not merge: %q", name, clause, merger)
			}
		}
		mustSpend(t, "P merges", apply("merged-own", intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 42, HeadSHA: headOne, MergeSHA: "merge-42"}))
		stillOpen(t, pool, root.Key, phase.Merging, "P merged while L1 and L2 are open drafts")
		holds := noticesOf(t, pool, root.Key, "pr-holds-close")
		if len(holds) == 0 || !strings.Contains(holds[len(holds)-1].Reason, linkedPR) || !strings.Contains(holds[len(holds)-1].Reason, "acme/deploy#7001") {
			t.Fatalf("pr-holds-close = %+v, want both open drafts named", holds)
		}
		mustSpend(t, "L1 closes", apply("closed-linked", intake.PullRequestClosed{Repo: deployLink.Repo, Number: deployLink.Number,
			HeadSHA: reviewLinkedHead, UpdatedAt: linkedAt.Add(time.Hour)}))
		stillOpen(t, pool, root.Key, phase.Merging, "L1 closed while L2 is still open")
		mustSpend(t, "L2 closes", apply("closed-second", intake.PullRequestClosed{Repo: second.Repo, Number: second.Number,
			HeadSHA: secondHead, UpdatedAt: linkedAt.Add(time.Hour)}))
		readBranches(t, pool, apply, root.Key)
		closedAtRead(t, pool, apply, root.Key, "both drafts closed after P merged")
	}

	t.Run("case 1: draft events approve the waiting round but keep the close held", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, false)
		draftOf(t, pool, deployLink.Number, false)
		draftOf(t, pool, second.Number, false)
		approveLinked(t, apply)
		approveOwn(t, apply)
		complete(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "both linked pull requests are ready")
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(second.Number, secondHead, "fix/later", "converted_to_draft", true)
		accepted(t, pool, "both converted_to_draft events")
		draftOf(t, pool, deployLink.Number, true)
		draftOf(t, pool, second.Number, true)
		decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "both draft events")
		finish(t, pool, apply, root)
	})

	t.Run("case 2: a ready link without approval still holds the round", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, false)
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(second.Number, secondHead, "fix/later", "converted_to_draft", true)
		draftOf(t, pool, deployLink.Number, false)
		draftOf(t, pool, second.Number, true)
		approveOwn(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "P approved but ready L1 has no approval while L2 is a draft")
		complete(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "ready L1 has no approval while L2 is a draft")
	})

	t.Run("case 3: ready_for_review brings L1 back into the round", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, false)
		approveLinked(t, apply)
		reads := make(chan PullRequestKey, 8)
		engine.cfg.ReadMergeState = func(read PullRequestKey) { reads <- read }
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(second.Number, secondHead, "fix/later", "converted_to_draft", true)
		draftOf(t, pool, deployLink.Number, true)
		draftOf(t, pool, second.Number, true)
		if len(reads) != 0 {
			t.Fatalf("the draft events queued %d merge-state reads, want none", len(reads))
		}
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		draftOf(t, pool, deployLink.Number, false)
		if read := testwait.Receive(t, "ready L1 to request its merge state", reads); read.Repo != deployLink.Repo || read.Number != deployLink.Number {
			t.Fatalf("ready_for_review asked for %+v, want L1's merge state", read)
		}
		approveOwn(t, apply)
		complete(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "L1 is ready again with its required review request open")
		linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		draft := storedPullRequest(t, pool, second.Repo, second.Number)
		decisionOf(t, pool, deployLink.Repo, deployLink.Number, "approved", reviewLinkedHead, "ready_for_review")
		decisionOf(t, pool, second.Repo, second.Number, "", "", "ready_for_review")
		if linked == nil || draft == nil || linked.Draft || !draft.Draft || linked.HeadSHA != reviewLinkedHead ||
			linked.Mergeability != record.MergeabilityMergeable ||
			linked.MergeState != record.MergeStateBlocked || linked.ReviewsRequested == nil ||
			*linked.ReviewsRequested != 1 || linked.HeadChecks != record.HeadChecksConcluded {
			t.Fatalf("after ready_for_review: ready linked %+v, draft %+v; want only L1's required-review gate holding at %s", linked, draft, reviewLinkedHead)
		}
		if d := linked.ReviewDecision; d == nil || d.ToldStuckHead != reviewLinkedHead || d.ToldStuckState != record.MergeStateBlocked ||
			len(d.ToldStuck) != 1 || d.ToldStuck[0] != (record.StuckTold{Hold: record.StuckHoldReviewRequested}) {
			t.Fatalf("after ready_for_review L1's stored decision = %+v, want it marked stuck at %s on its open review request", d, reviewLinkedHead)
		}
		if d := draft.ReviewDecision; d != nil && (d.ToldStuckHead != "" || d.ToldStuckState != "" || len(d.ToldStuck) != 0) {
			t.Fatalf("after ready_for_review L2's stored decision = %+v, want no stuck mark on the excluded draft", d)
		}
		mustSpend(t, "only L1's required review request is cleared", apply("clear-linked-gate", intake.PullRequestMergeability{
			Repo: deployLink.Repo, Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main",
			Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateClean,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded, ReadAt: linkedAt.Add(5 * time.Minute)}))
		accepted(t, pool, "only L1's required review request is cleared")
	})

	t.Run("case 4: changes requested on a draft stay stored without rejecting the round", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, false)
		approveLinked(t, apply)
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(second.Number, secondHead, "fix/later", "converted_to_draft", true)
		mustSpend(t, "changes requested on draft L2", apply("changes-second", reviewerReview(second.Repo, second.Number, secondHead, "changes_requested", 5)))
		stillOpen(t, pool, root.Key, phase.Reviewing, "changes requested on draft L2 must not reject the round")
		approveOwn(t, apply)
		accepted(t, pool, "changes requested on draft L2")
		decisionOf(t, pool, second.Repo, second.Number, "changes_requested", secondHead, "the round ends")
	})

	t.Run("case 5: the link read alone records an existing draft", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, true)
		approveLinked(t, apply)
		approveOwn(t, apply)
		complete(t, apply)
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		accepted(t, pool, "L1's event and L2's draft link read with no L2 event")
		draftOf(t, pool, second.Number, true)
		finish(t, pool, apply, root)
	})

	t.Run("case 6: the boot settles one complete linked snapshot and a later ready_for_review leaves the approved round closed", func(t *testing.T) {
		t.Parallel()
		for _, first := range []string{"L1", "L2"} {
			t.Run(first+" first", func(t *testing.T) {
				t.Parallel()
				pool, engine, apply, root := setup(t, false)
				publish := roundScopePublisher(t, pool, engine, root.Key)
				publish(second.Number, secondHead, "fix/later", "converted_to_draft", true)
				approveLinked(t, apply)
				approveOwn(t, apply)
				complete(t, apply)
				draftOf(t, pool, deployLink.Number, false)
				draftOf(t, pool, second.Number, true)
				stillOpen(t, pool, root.Key, phase.Reviewing, "ready L1 has one required review request open")

				a := linkRead(root.Key, deployLink.Repo, deployLink.Number, record.PullRequestOpen, "fix/deploy")
				a.HeadSHA, a.Draft, a.UpdatedAt = reviewLinkedHead, true, linkedAt.Add(2*time.Minute)
				b := linkRead(root.Key, second.Repo, second.Number, record.PullRequestOpen, "fix/later")
				b.HeadSHA, b.UpdatedAt = secondHead, a.UpdatedAt
				reads := []intake.PullRequestLinkReadDone{a, b}
				if first == "L2" {
					reads[0], reads[1] = reads[1], reads[0]
				}
				boot := intake.DaemonBooted{Boot: 1, Links: &intake.BootLinks{
					Issues: map[string]intake.IssueLinks{root.Key: {Seq: issueRecord(t, pool, root.Key).LastDispatchSeq,
						Links: []intake.PullRequestLink{deployLink, second}}},
					Reads: reads}}
				engine.AwaitBoot("api", "boot-swapped-drafts")
				rebooted(t, pool)
				mustSpend(t, "the boot's swapped draft flags", apply("boot-swapped-drafts", boot))
				draftOf(t, pool, deployLink.Number, true)
				draftOf(t, pool, second.Number, false)
				decisionOf(t, pool, second.Repo, second.Number, "", "", "the complete boot snapshot")
				stillOpen(t, pool, root.Key, phase.Reviewing, "the complete boot snapshot has ready L2 without approval")

				for at := range boot.Links.Reads {
					boot.Links.Reads[at].Draft = true
					boot.Links.Reads[at].UpdatedAt = linkedAt.Add(3 * time.Minute)
				}
				boot.Boot++
				rebooted(t, pool)
				mustSpend(t, "a later complete all-draft snapshot", apply("boot-all-drafts", boot))
				draftOf(t, pool, deployLink.Number, true)
				draftOf(t, pool, second.Number, true)
				accepted(t, pool, "the complete all-draft boot snapshot")

				mustSpend(t, "a genuinely later ready_for_review", apply("ready-after-boot", intake.PullRequestDraft{
					Repo: second.Repo, Number: second.Number, HeadSHA: secondHead, Draft: false, UpdatedAt: linkedAt.Add(4 * time.Minute)}))
				draftOf(t, pool, second.Number, false)
				accepted(t, pool, "ready_for_review after the round was approved")
			})
		}
	})

	t.Run("case 7: a synchronize that moves a draft's head and marks it ready tells the changed round once", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, false)
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		approveOwn(t, apply)
		complete(t, apply)
		stillOpen(t, pool, root.Key, phase.Reviewing, "ready L2 has only a COMMENT")
		told := len(noticesOf(t, pool, root.Key, "review-stuck"))
		const movedHead = "6991699169916991699169916991699169916991"
		publish(deployLink.Number, movedHead, "fix/deploy", "synchronize", false)
		draftOf(t, pool, deployLink.Number, false)
		if got := len(noticesOf(t, pool, root.Key, "review-stuck")) - told; got != 1 {
			t.Fatalf("the synchronize that moved L1's head and marked it ready sent %d review-stuck notices, want one", got)
		}
	})

	t.Run("case 8: a merge state GitHub reported while L1 was a draft tells nothing once L1 is ready", func(t *testing.T) {
		t.Parallel()
		pool, engine, apply, root := setup(t, false)
		approveLinked(t, apply)
		publish := roundScopePublisher(t, pool, engine, root.Key)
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
		// The daemon's clock times its reads and the flag's recorded change alike, so it stands after
		// the reads the setup recorded. It is set before the consumer's goroutine starts.
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		approveLinked(t, apply)
		publish := roundScopePublisher(t, pool, engine, root.Key)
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
		// The daemon started this read before it recorded L1 ready, and the answer arrives after.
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
		// A read of the ready pull request is recorded, and its round moves on it.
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
		pool, engine, apply, root := setup(t, false)
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		ready := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if ready == nil || ready.Draft || ready.DraftAt.IsZero() {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the clock of that observation", ready)
		}
		readAt := ready.DraftAt.Add(30 * time.Second)
		// GitHub's activity on L1 after the read, at the same head and still ready: its updated_at
		// moves past the read, and the draft flag does not change.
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
		pool, engine, apply, root := setup(t, false)
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		ready := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if ready == nil || ready.Draft || ready.DraftChangedAt.IsZero() {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the daemon's clock of that change", ready)
		}
		// GitHub then converts L1 to a draft, and that event never reaches the daemon. Its next read
		// of the merge state starts after it recorded L1 ready, and GitHub answers draft.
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
		pool, engine, apply, root := setup(t, false)
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		draft := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if draft == nil || !draft.Draft || draft.DraftChangedAt.IsZero() {
			t.Fatalf("after converted_to_draft L1 = %+v, want it a draft with the daemon's clock of that change", draft)
		}
		// The answer arrived before the record's stamp, and it agrees with the record: L1 is a draft.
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
		pool, engine, apply, root := setup(t, false)
		engine.cfg.Clock = func() time.Time { return linkedAt.Add(time.Hour) }
		publish := roundScopePublisher(t, pool, engine, root.Key)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "converted_to_draft", true)
		publish(deployLink.Number, reviewLinkedHead, "fix/deploy", "ready_for_review", false)
		ready := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number)
		if ready == nil || ready.Draft || ready.DraftChangedAt.IsZero() {
			t.Fatalf("after ready_for_review L1 = %+v, want it ready with the daemon's clock of that change", ready)
		}
		// A fact minted by something that did not read GitHub carries no read time, and a fact with
		// none is never dropped for its time (mergeability).
		mustSpend(t, "the draft answer with no read time", apply("draft-answer-unclocked", intake.PullRequestMergeability{Repo: deployLink.Repo,
			Number: deployLink.Number, HeadSHA: reviewLinkedHead, Base: "main", Mergeable: record.MergeabilityMergeable, MergeState: record.MergeStateDraft,
			ReviewsRequested: new(0), HeadChecks: record.HeadChecksConcluded}))
		if linked := storedPullRequest(t, pool, deployLink.Repo, deployLink.Number); linked == nil || linked.MergeState != record.MergeStateDraft {
			t.Fatalf("after the read L1 = %+v, want its merge state draft: a fact with no read time is not ordered against the ready record", linked)
		}
	})
}

func clauseAfter(text, name string) string {
	_, rest, ok := strings.Cut(text, name)
	if !ok {
		return ""
	}
	before, clause, ok := strings.Cut(rest, "(")
	if !ok || strings.Contains(before, "#") {
		return ""
	}
	clause, _, _ = strings.Cut(clause, ")")
	return clause
}

func roundScopePublisher(t *testing.T, pool *pgxpool.Pool, engine *Engine, issue string) func(int, string, string, string, bool) {
	t.Helper()
	js := testJetStream(t)
	consumers, err := intake.OpenConsumers(t.Context(), js, testpg.ForProject(pool), intake.ConsumerSpec{Project: "LEGION",
		Repositories: []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse(deployLink.Repo)},
		AckWait:      testwait.Remaining(t), Logger: slog.Default(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "roundScopePublisher"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "roundScopePublisher"),
		ReadDispatchLog:          dispatchtest.NoStoredEventLogReader(t, "roundScopePublisher"),
		RepairGitHub:             githubtest.NoCoverageRepair(t, "roundScopePublisher")})
	if err != nil {
		t.Fatal(err)
	}
	consumers.ReplaceLinks(issue, []intake.PullRequestLink{deployLink, {Repo: deployLink.Repo, Number: 7001}})
	consumers.SetLinkHead(deployLink.Repo, deployLink.Number, "fix/deploy")
	consumers.SetLinkHead(deployLink.Repo, 7001, "fix/later")
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, engine, admissionStub{}) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the round scope consumer to stop", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	consumer, err := js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-LEGION-github")
	if err != nil {
		t.Fatal(err)
	}
	sequence := 0
	return func(number int, head, branch, action string, draft bool) {
		t.Helper()
		sequence++
		payload, err := json.Marshal(map[string]string{"kind": "pr", "action": action, "repo": deployLink.Repo,
			"number": strconv.Itoa(number), "head_sha": head, "head_ref": branch, "head_repo": deployLink.Repo,
			"base_ref": "main", "draft": strconv.FormatBool(draft), "updated_at": linkedAt.Add(time.Duration(sequence) * time.Minute).Format(time.RFC3339)})
		if err != nil {
			t.Fatal(err)
		}
		id := fmt.Sprintf("round-scope-%d-%s-%d", number, action, sequence)
		subject := "notifications.github.acme.deploy.pr." + strconv.Itoa(number)
		envelope, err := json.Marshal(map[string]any{"event_id": id, "source": "github", "source_event_id": id,
			"topic": subject, "dedupe_key": id, "issued_at": 1, "payload_summary": action, "payload": string(payload), "trace_id": id})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(t.Context(), subject, envelope)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, action+" to commit and be acknowledged", func() bool {
			info, err := consumer.Info(t.Context())
			return err == nil && info.AckFloor.Stream >= ack.Sequence && info.NumAckPending == 0
		})
		factLeft(t, pool)
	}
}
