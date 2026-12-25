package record_test

import (
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	. "github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
)

func reviewFactPull(issue Issue, number int) PullRequest {
	return PullRequest{Issue: issue.Key, Repo: issue.GitHubRepo, Number: number,
		Branch: claim.IssueBranch(issue.Key), Base: issue.DefaultBranch, HeadSHA: "head",
		Failing: []string{}, State: PullRequestOpen}
}

func assertReviewFacts(t *testing.T, got []ReviewFact, want ...ReviewFact) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("review facts = %+v, want %+v", got, want)
	}
}

func TestReviewFactsKeepSubmissionValuesInEitherDeliveryOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	start := planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		for i, dismissalFirst := range []bool{true, false} {
			pr := reviewFactPull(issue, 40+i)
			must(t, records.PutPullRequest(ctx, tx, pr))
			submission := ReviewFact{Repo: strings.ToLower(pr.Repo), Number: pr.Number, ReviewID: 17,
				Author: "Right-Author", State: "approved", Head: "right-head", SubmittedAt: start.Add(-time.Minute),
				RecordedAt: start.Add(time.Hour)}
			dismissal := ReviewFact{Repo: strings.ToUpper(pr.Repo), Number: pr.Number, ReviewID: 17,
				Author: "Wrong-Author", Head: "wrong-head", SubmittedAt: start.Add(-time.Hour),
				Dismissed: true, CanWrite: true, RecordedAt: start}
			if !dismissalFirst {
				submission.RecordedAt, dismissal.RecordedAt = dismissal.RecordedAt, submission.RecordedAt
			}
			order := []ReviewFact{dismissal, submission}
			if !dismissalFirst {
				order[0], order[1] = order[1], order[0]
			}
			for _, fact := range order {
				changed, err := records.UpsertReviewFact(ctx, tx, fact)
				must(t, err)
				if !changed {
					t.Fatalf("dismissal first=%t: first delivery of %+v did not change the fact", dismissalFirst, fact)
				}
				fact.RecordedAt = start.Add(3 * time.Hour)
				changed, err = records.UpsertReviewFact(ctx, tx, fact)
				must(t, err)
				if changed {
					t.Fatalf("dismissal first=%t: redelivery of %+v changed the fact", dismissalFirst, fact)
				}
			}
			keys := []StepPullRequest{{Repo: pr.Repo, Number: pr.Number}, {Repo: submission.Repo, Number: pr.Number}}
			got, err := records.ReviewFacts(ctx, tx, keys)
			must(t, err)
			assertReviewFacts(t, got, ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 17,
				Author: "right-author", State: "approved", Head: "right-head", Dismissed: true,
				SubmittedAt: start.Add(-time.Minute), RecordedAt: start})
		}
	})
}

func TestReviewFactsJoinAppProvenanceAndFollowThePullRequestKey(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	pr := reviewFactPull(issue, 41)
	at := planGivenAt
	fact := ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 10, Author: "review-app[bot]",
		State: "changes_requested", Head: "from-webhook", Body: "body", BodyTruncated: true, RecordedAt: at}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr))
		input := fact
		input.AppClaim, input.AppEntry, input.AppHead = "not-authority", 2, "not-posted-head"
		_, err := records.UpsertReviewFact(ctx, tx, input)
		must(t, err)
		keys := []StepPullRequest{{Repo: pr.Repo, Number: pr.Number}}
		got, err := records.ReviewFacts(ctx, tx, keys)
		must(t, err)
		assertReviewFacts(t, got, fact)

		posted := SubmittedReview{Request: strings.Repeat("a", 64), Issue: issue.Key, Repo: strings.ToLower(pr.Repo),
			Number: pr.Number, Head: strings.Repeat("b", 40), Claim: "reviewer-claim", Entry: 3,
			Event: ReviewRequestChanges, ReviewID: fact.ReviewID, RecordedAt: at}
		must(t, records.PutSubmittedReview(ctx, tx, posted))
		pr.Repo = strings.ToUpper(pr.Repo)
		must(t, records.PutPullRequest(ctx, tx, pr))
		got, err = records.ReviewFacts(ctx, tx, keys)
		must(t, err)
		fact.Repo, fact.AppClaim, fact.AppEntry, fact.AppHead = pr.Repo, posted.Claim, posted.Entry, posted.Head
		assertReviewFacts(t, got, fact)

		for _, to := range []string{"Acme/Moved", "Acme/Renamed"} {
			if to == "Acme/Moved" {
				must(t, records.MovePullRequest(ctx, tx, pr.Repo, pr.Number, to))
			} else {
				_, err := RenameIssueRepository(ctx, tx, issue.Key, pr.Repo, to)
				must(t, err)
			}
			got, err = records.ReviewFacts(ctx, tx, []StepPullRequest{{Repo: pr.Repo, Number: pr.Number}})
			must(t, err)
			assertReviewFacts(t, got)
			pr.Repo, fact.Repo, keys[0].Repo = to, to, to
			got, err = records.ReviewFacts(ctx, tx, keys)
			must(t, err)
			assertReviewFacts(t, got, fact)
		}

		must(t, records.DeletePullRequest(ctx, tx, strings.ToLower(pr.Repo), pr.Number))
		other := issueFixture("LEGION-209")
		must(t, recordtest.WriteIssue(ctx, tx, records, other))
		pr.Issue, pr.Branch = other.Key, claim.IssueBranch(other.Key)
		must(t, records.PutPullRequest(ctx, tx, pr))
		got, err = records.ReviewFacts(ctx, tx, keys)
		must(t, err)
		assertReviewFacts(t, got)
	})
}

func TestSetLinkedReviewDecisionChangesOnlyTheDisplay(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	pr := reviewFactPull(issue, 41)
	pr.CheckedHead, pr.Failing = "head", []string{"unit"}
	decision := &ReviewDecision{State: "changes_requested", Head: "reviewed-head", ReviewID: 17, Body: "fix unit"}
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr))
		key := strings.ToLower(pr.Repo)
		writes := WithIssueWrites(ctx)
		must(t, records.SetLinkedReviewDecision(writes, tx, key, pr.Number, decision))
		if got := IssuesWritten(writes); !slices.Equal(got, []string{issue.Key}) {
			t.Fatalf("issue writes = %v, want %s", got, issue.Key)
		}
		got, err := records.PullRequestByNumber(ctx, tx, key, pr.Number)
		must(t, err)
		if got == nil || got.Repo != pr.Repo || got.HeadSHA != pr.HeadSHA || got.CheckedHead != pr.CheckedHead ||
			!slices.Equal(got.Failing, pr.Failing) || !reflect.DeepEqual(got.ReviewDecision, decision) {
			t.Fatalf("pull request with the display set = %+v; want original pull request with review %d", got, decision.ReviewID)
		}
		writes = WithIssueWrites(ctx)
		must(t, records.SetLinkedReviewDecision(writes, tx, key, pr.Number, got.ReviewDecision))
		if RecordsWritten(writes) {
			t.Fatal("recount of the same decision wrote the issue again")
		}
		must(t, records.SetLinkedReviewDecision(ctx, tx, key, pr.Number, nil))
		got, err = records.PullRequestByNumber(ctx, tx, key, pr.Number)
		must(t, err)
		if got == nil || got.ReviewDecision != nil || !slices.Equal(got.Failing, pr.Failing) {
			t.Fatalf("pull request after clearing the display = %+v; want only its display cleared", got)
		}
	})
}

func TestAdoptLegacyReviewFactsImportsTheDisplayAndDismissalsOnce(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	pr := reviewFactPull(issue, 43)
	key := StepPullRequest{Repo: strings.ToLower(pr.Repo), Number: pr.Number}
	start := planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		must(t, records.PutPullRequest(ctx, tx, pr))
		old := &ReviewDecision{State: "changes_requested", ReviewID: 11, Author: "Old-Author", Head: "old-head", Body: "old body"}
		_, err := tx.Exec(ctx, `update pull_requests set review_applied = 11, review_applied_at = $2,
			dismissed_review_ids = array[12, 11, 12]::bigint[] where issue = $1`, issue.Key, start.Add(-time.Minute))
		must(t, err)
		must(t, records.AdoptLegacyReviewFacts(ctx, tx, key, old, start))
		got, err := records.ReviewFacts(ctx, tx, []StepPullRequest{key})
		must(t, err)
		assertReviewFacts(t, got,
			ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 11, Author: "old-author", State: "changes_requested",
				Head: "old-head", Body: "old body", CanWrite: true, Dismissed: true, SubmittedAt: start.Add(-time.Minute), RecordedAt: start},
			ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 12, Dismissed: true, RecordedAt: start})

		wrong := &ReviewDecision{State: "approved", ReviewID: 13, Author: "never-a-fact"}
		must(t, records.AdoptLegacyReviewFacts(ctx, tx, key, wrong, start.Add(time.Hour)))
		for _, id := range []int64{11, 12} {
			changed, err := records.UpsertReviewFact(ctx, tx, ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: id,
				Author: "Author", State: "approved", Head: "posted-head", RecordedAt: start.Add(time.Hour)})
			must(t, err)
			if !changed {
				t.Fatalf("submission %d did not fill the adopted legacy row", id)
			}
		}
		got, err = records.ReviewFacts(ctx, tx, []StepPullRequest{key})
		must(t, err)
		assertReviewFacts(t, got,
			ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 11, Author: "author", State: "approved",
				Head: "posted-head", Dismissed: true, RecordedAt: start},
			ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 12, Author: "author", State: "approved",
				Head: "posted-head", Dismissed: true, RecordedAt: start})

		pr.Number++
		key.Number = pr.Number
		must(t, records.PutPullRequest(ctx, tx, pr))
		must(t, records.AdoptLegacyReviewFacts(ctx, tx, key, nil, start))
		must(t, records.AdoptLegacyReviewFacts(ctx, tx, key, wrong, start.Add(time.Hour)))
		got, err = records.ReviewFacts(ctx, tx, []StepPullRequest{key})
		must(t, err)
		assertReviewFacts(t, got)
	})
}

func TestReviewRoundClockUsesAgentOrJoinWaitsButNotAttestationWaits(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	issue := issueFixture("LEGION-208")
	at := planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 2, planOwner, at)
		tasks[0].State, tasks[0].Place = TaskRunning, TaskPlace{Kind: PlaceStep, Position: 2}
		putPlan(t, tx, v, tasks, steps)
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitAttestation, &at))
		task := taskOf(t, tx, issue.Key, issue.Generation, "a")
		if task.ReviewRoundStartedAt != nil {
			t.Fatalf("attestation wait set round start %v; want none", task.ReviewRoundStartedAt)
		}
		join := at.Add(time.Hour)
		_, err := recordtest.SeedLegacyJoinWait(ctx, tx, issue.Key, issue.Generation, "a", join)
		must(t, err)
		agent := join.Add(time.Minute)
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitAgent, &agent))
		must(t, records.SetStepWait(ctx, tx, issue.Key, issue.Generation, "a", StepWaitNone, nil))
		task = taskOf(t, tx, issue.Key, issue.Generation, "a")
		if task.ReviewRoundStartedAt == nil || !task.ReviewRoundStartedAt.Equal(join) {
			t.Fatalf("round start after join and agent waits = %v; want join start %v", task.ReviewRoundStartedAt, join)
		}
	})
}

func TestRollbackRetiresReviewFactsAndRollForwardAdoptsTheOldDaemonsDecision(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	ours, other := issueFixture("LEGION-208"), issueFixture("OTHER-208")
	other.Project = "OTHER"
	pulls := []PullRequest{reviewFactPull(ours, 41), reviewFactPull(other, 42)}
	keys := []StepPullRequest{{Repo: pulls[0].Repo, Number: 41}, {Repo: pulls[1].Repo, Number: 42}}
	start := planGivenAt
	held := HeldReviewApproval{Author: "maintainer", Head: "head"}
	oldDisplay := &ReviewDecision{State: "approved", Head: "head", Author: "maintainer", ReviewID: 12}
	newDisplay := &ReviewDecision{State: "changes_requested", Head: "head", Body: "old daemon's decision"}
	wayBack, err := migrations.WayBack(migrations.PullRequestReviews)
	must(t, err)
	inTx(t, st, func(tx pgx.Tx) {
		for i, issue := range []Issue{ours, other} {
			must(t, recordtest.WriteIssue(ctx, tx, records, issue))
			v, tasks, steps := ownersPlan(issue.Key, issue.Generation, 2, planOwner, start)
			putPlan(t, tx, v, tasks, steps)
			must(t, records.SetReviewRoundStart(ctx, tx, issue.Key, issue.Generation, "a", start, held))
			pr := pulls[i]
			pr.ReviewDecision = oldDisplay
			must(t, records.PutPullRequest(ctx, tx, pr))
			_, err := tx.Exec(ctx, `update pull_requests set review_seen = 30, review_seen_at = $2,
				dismissed_review_ids = array[21]::bigint[], direct_review = '{"head":"stale"}' where issue = $1`, issue.Key, start.Add(-time.Hour))
			must(t, err)
			// A whole-row write must leave the older release's fences in place.
			must(t, records.PutPullRequest(ctx, tx, pr))
			must(t, records.AdoptLegacyReviewFacts(ctx, tx, keys[i], nil, start))
			for _, fact := range []ReviewFact{
				{Repo: pr.Repo, Number: pr.Number, ReviewID: 11, Dismissed: true, SubmittedAt: start.Add(-time.Minute), RecordedAt: start},
				{Repo: pr.Repo, Number: pr.Number, ReviewID: 12, Author: "maintainer", State: "approved", Head: "head",
					CanWrite: true, SubmittedAt: start, RecordedAt: start},
			} {
				_, err := records.UpsertReviewFact(ctx, tx, fact)
				must(t, err)
			}
		}
		for range 2 {
			_, err := tx.Exec(ctx, strings.ReplaceAll(wayBack, "<PROJECT>", ours.Project))
			must(t, err)
		}
		for i, issue := range []Issue{ours, other} {
			pr := pulls[i]
			got, err := records.PullRequestByNumber(ctx, tx, pr.Repo, pr.Number)
			must(t, err)
			if got == nil || !reflect.DeepEqual(got.ReviewDecision, oldDisplay) {
				t.Fatalf("way back changed the display of #%d: %+v", pr.Number, got)
			}
			var seen int64
			var seenAt time.Time
			var dismissed []int64
			var noDirect bool
			must(t, tx.QueryRow(ctx, `select review_seen, review_seen_at, dismissed_review_ids, direct_review is null
				from pull_requests where issue = $1`, issue.Key).Scan(&seen, &seenAt, &dismissed, &noDirect))
			task := taskOf(t, tx, issue.Key, issue.Generation, "a")
			facts, err := records.ReviewFacts(ctx, tx, keys[i:i+1])
			must(t, err)
			if i == 0 {
				if seen != 12 || !seenAt.Equal(start) || !slices.Equal(dismissed, []int64{11, 21}) || !noDirect ||
					task.ReviewRoundStartedAt != nil || task.ReviewRoundHeld != (HeldReviewApproval{}) || len(facts) != 0 {
					t.Fatalf("rolled-back store: review %d at %s, dismissals %v, direct absent %t, task %+v, facts %+v",
						seen, seenAt, dismissed, noDirect, task, facts)
				}
			} else if seen != 30 || !seenAt.Equal(start.Add(-time.Hour)) || !slices.Equal(dismissed, []int64{21}) || noDirect ||
				task.ReviewRoundStartedAt == nil || !task.ReviewRoundStartedAt.Equal(start) || task.ReviewRoundHeld != held || len(facts) != 3 {
				t.Fatalf("other project changed: review %d at %s, dismissals %v, direct absent %t, task %+v, facts %+v",
					seen, seenAt, dismissed, noDirect, task, facts)
			}
		}

		// Simulate the previous release writing a decision without a review ID or login.
		_, err := tx.Exec(ctx, `update pull_requests set review_decision = $2 where issue = $1`, ours.Key, newDisplay)
		must(t, err)
		oldDaemon, err := records.PullRequestByNumber(ctx, tx, pulls[0].Repo, pulls[0].Number)
		must(t, err)
		next := start.Add(time.Hour)
		must(t, records.AdoptLegacyReviewFacts(ctx, tx, keys[0], oldDaemon.ReviewDecision, next))
		facts, err := records.ReviewFacts(ctx, tx, keys[:1])
		must(t, err)
		if len(facts) == 0 || facts[0].Author != LegacyAppReviewAuthor {
			t.Fatalf("the authorless legacy App decision has no App provenance: %+v", facts)
		}
		// Check the remaining adopted fields against the old decision, which had no login.
		facts[0].Author = ""
		assertReviewFacts(t, facts,
			ReviewFact{Repo: pulls[0].Repo, Number: 41, State: "changes_requested", Head: "head", Body: "old daemon's decision", CanWrite: true, RecordedAt: next},
			ReviewFact{Repo: pulls[0].Repo, Number: 41, ReviewID: 11, Dismissed: true, RecordedAt: next},
			ReviewFact{Repo: pulls[0].Repo, Number: 41, ReviewID: 21, Dismissed: true, RecordedAt: next})
	})
}

func TestRT6SubmissionDeliveriesConvergeInEitherOrder(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	issue, at := issueFixture("LEGION-208"), planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		for i, sameTime := range []bool{false, true} {
			for j, newerFirst := range []bool{false, true} {
				pr := reviewFactPull(issue, 60+i*2+j)
				must(t, records.PutPullRequest(ctx, tx, pr))
				want := ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 17,
					Author: "maintainer", State: "changes_requested", Head: "head", Body: "the full request",
					SubmittedAt: at, RecordedAt: at.Add(time.Minute)}
				other := want
				other.Body, other.BodyTruncated, other.CanWrite = "the full", true, true
				other.RecordedAt = at.Add(2 * time.Minute)
				if !sameTime {
					// The newer GitHub submission wins even if it has the less complete body.
					want.SubmittedAt = at.Add(-time.Second)
				}
				left, right := want, other
				if newerFirst {
					left, right = right, left
				}
				for _, f := range []ReviewFact{left, right} {
					_, err := records.UpsertReviewFact(ctx, tx, f)
					must(t, err)
				}
				if !sameTime {
					other.RecordedAt = want.RecordedAt
					want = other
				}
				got, err := records.ReviewFacts(ctx, tx, []StepPullRequest{{Repo: pr.Repo, Number: pr.Number}})
				must(t, err)
				if len(got) != 1 || got[0] != want {
					t.Errorf("same GitHub time=%t, reverse delivery=%t: facts = %+v, want %+v", sameTime, newerFirst, got, want)
				}
			}
		}
	})
}

func TestRT6ReviewReceiptCorrectionIsNotANewFact(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	issue, at := issueFixture("LEGION-208"), planGivenAt
	inTx(t, st, func(tx pgx.Tx) {
		must(t, recordtest.WriteIssue(ctx, tx, records, issue))
		pr := reviewFactPull(issue, 68)
		must(t, records.PutPullRequest(ctx, tx, pr))
		f := ReviewFact{Repo: pr.Repo, Number: pr.Number, ReviewID: 17, Author: "maintainer",
			State: "approved", Head: "head", CanWrite: true, SubmittedAt: at, RecordedAt: at.Add(time.Minute)}
		changed, err := records.UpsertReviewFact(ctx, tx, f)
		must(t, err)
		if !changed {
			t.Fatal("first submission did not count as new")
		}
		f.RecordedAt = at
		changed, err = records.UpsertReviewFact(ctx, tx, f)
		must(t, err)
		if changed {
			t.Error("correcting the receipt time alone counted as a new review")
		}
		got, err := records.ReviewFacts(ctx, tx, []StepPullRequest{{Repo: pr.Repo, Number: pr.Number}})
		must(t, err)
		assertReviewFacts(t, got, f)
	})
}
