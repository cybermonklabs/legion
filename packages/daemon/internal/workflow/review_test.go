package workflow

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func seedReviewOf(t *testing.T, pool *pgxpool.Pool, head, verdict string) {
	t.Helper()
	seedReviewReporting(t, pool, head, verdict, "ci")
}

func seedReviewReporting(t *testing.T, pool *pgxpool.Pool, head, verdict string, checks ...string) {
	t.Helper()
	seedAt(t, pool, reviewRoot(), phase.Reviewing)
	seedReviewHead(t, pool, head, verdict, checks...)
}

func reviewRoot() record.Issue {
	return record.Issue{Key: "LEGION-208", Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: "LEGION-208", Project: "LEGION", Title: "root",
		Phase: phase.Reviewing, Generation: 1, Status: "needs_review", Rank: "U"}
}

func seedReviewHead(t *testing.T, pool *pgxpool.Pool, head, verdict string, checks ...string) {
	t.Helper()
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: "LEGION-208", Repo: "sjawhar/legion",
		Number: 42, Branch: "legion/LEGION-208", HeadSHA: head}
	if verdict != "" {
		pr.CheckedHead = head
		for i, name := range checks {
			pr.CheckRuns = append(pr.CheckRuns, record.AttemptRun{Name: name, ID: int64(i + 1)})
		}
	}
	if verdict == "red" {
		pr.Failing = append([]string{}, checks...)
	}
	seedPR(t, pool, pr)
	seedRoundOneRows(t, pool)
}

func issuePhase(t *testing.T, pool *pgxpool.Pool) phase.Phase {
	t.Helper()
	var got string
	if err := pool.QueryRow(context.Background(), "select phase from issues where key = $1", "LEGION-208").Scan(&got); err != nil {
		t.Fatal(err)
	}
	return phase.Phase(got)
}

func TestADismissalDeliveredBeforeItsReviewStillDismissesIt(t *testing.T) {
	t.Parallel()
	apply, decision, approval := dismissalRound(t, false)
	dismissal := approval
	dismissal.State = "dismissed"
	apply(dismissal)
	apply(approval)
	if got := decision(); got != "" {
		t.Fatalf("review decision = %q after dismissal then approval; want no decision", got)
	}
}

func TestADismissalDeliveredAfterItsReviewDismissesIt(t *testing.T) {
	t.Parallel()
	apply, decision, approval := dismissalRound(t, false)
	dismissal := approval
	dismissal.State = "dismissed"
	apply(approval)
	if got := decision(); got != "approved" {
		t.Fatalf("review decision = %q before dismissal; want approved", got)
	}
	apply(dismissal)
	if got := decision(); got != "" {
		t.Fatalf("review decision = %q after approval then dismissal; want no decision", got)
	}
}

func TestAReviewerCanApproveAgainAfterADismissal(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		id    int64
		delay time.Duration
	}{
		{name: "later submission with a smaller id", id: -1, delay: time.Minute},
		{name: "same submission time with a larger id", id: 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			apply, decision, approval := dismissalRound(t, false)
			dismissal := approval
			dismissal.State = "dismissed"
			apply(approval)
			apply(dismissal)
			if got := decision(); got != "" {
				t.Fatalf("review decision before re-approval = %q; want no decision", got)
			}
			again := approval
			again.ID += tc.id
			again.SubmittedAt = again.SubmittedAt.Add(tc.delay)
			apply(again)
			apply(dismissal)
			if got := decision(); got != "approved" {
				t.Fatalf("review decision after re-approval and a redelivered dismissal = %q; want approved", got)
			}
		})
	}
}

func TestADismissalReplayCannotReassignAnOldApproval(t *testing.T) {
	t.Parallel()
	apply, decision, dismissed := dismissalRound(t, true)
	dismissed.State = "dismissed"
	if got := decision(); got != "approved" {
		t.Fatalf("seeded review decision = %q; want approved", got)
	}
	for i := 1; i <= 2; i++ {
		apply(dismissed)
		if got := decision(); got != "" {
			t.Fatalf("review decision after delivery %d of a newer review's dismissal = %q; want none", i, got)
		}
	}
}

func TestADismissedReviewAppReviewDoesNotDecideInCommentMode(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, true)
	app := approval
	app.Author, app.ID, app.State = testReviewApp, approval.ID+1, "dismissed"
	apply(app)
	app.State = "approved"
	apply(app)
	if pr := storedPullRequest(t, pool, approval.Repo, approval.Number); pr == nil || pr.ReviewSeen.ID != 0 || len(pr.DismissedReviewIDs) != 0 {
		t.Fatalf("after the App review, pull request = %+v; want no review mark or dismissal", pr)
	}
	if d := reviewerDecision(t, pool); d != nil && d.State != "" {
		t.Fatalf("the App supplied a decision in comment mode: %+v", d)
	}
	apply(approval)
	if d := reviewerDecision(t, pool); d == nil || d.ReviewID != approval.ID {
		t.Fatalf("the App fenced a writer's approval: %+v", d)
	}
}

func TestADismissalClearsTheApprovalCopiedToALinkedPullRequest(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	linked := seedDismissalLink(t, pool, approval.Repo)
	apply(approval)
	pr := storedPullRequest(t, pool, linked.Repo, linked.Number)
	if pr == nil || pr.ReviewDecision == nil || pr.ReviewDecision.ReviewID != approval.ID {
		t.Fatalf("linked pull request = %+v; want a copy of review %d", pr, approval.ID)
	}
	approval.State = "dismissed"
	apply(approval)
	if pr := storedPullRequest(t, pool, linked.Repo, linked.Number); pr == nil || pr.ReviewDecision != nil {
		t.Fatalf("linked pull request after dismissal = %+v; want no decision", pr)
	}
}

func TestAnOlderReviewCannotReplaceANewerSharedHeadDecision(t *testing.T) {
	t.Parallel()
	for _, name := range []string{"late submission", "dismissal before submission", "dismissal after submission"} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			apply, _, older, pool := dismissalFixture(t, false, false)
			linked := seedDismissalLink(t, pool, older.Repo)
			newer := older
			newer.Number, newer.ID = linked.Number, older.ID-1
			newer.SubmittedAt = newer.SubmittedAt.Add(time.Minute)
			if name == "late submission" {
				newer.ID, newer.SubmittedAt = older.ID+1, older.SubmittedAt
			}
			apply(newer)
			dismissal := older
			dismissal.State = "dismissed"
			switch name {
			case "dismissal before submission":
				apply(dismissal)
				apply(older)
			case "dismissal after submission":
				apply(older)
				apply(dismissal)
			default:
				apply(older)
			}
			pr := storedPullRequest(t, pool, linked.Repo, linked.Number)
			if pr == nil {
				t.Fatal("linked pull request not recorded")
			}
			for where, decision := range map[string]*record.ReviewDecision{
				"reviewer row": reviewerDecision(t, pool), "linked pull request": pr.ReviewDecision,
			} {
				if decision == nil || decision.State != "approved" || decision.ReviewID != newer.ID {
					t.Errorf("%s has decision %+v; want approval %d", where, decision, newer.ID)
				}
			}
		})
	}
}

func TestAReviewOfTheNewHeadDecidesWhenItsPushArrivesDuringAnOwnersStop(t *testing.T) {
	t.Parallel()
	apply, push, base, pool := dismissalFixture(t, false, false)
	seedDismissalLink(t, pool, base.Repo)
	engine := testEngine(config.DesignGateRootIssues, nil)
	raw := applyFactsRaw(t, pool, engine)
	x, y := base, base
	x.ID, x.CommitID, x.HeadSHA, x.SubmittedAt = 200, headTwo, headTwo, base.SubmittedAt.Add(time.Minute)
	y.Number, y.ID, y.SubmittedAt = 43, 300, base.SubmittedAt.Add(2*time.Minute)
	apply(y)
	apply(x)
	mustTake(t, "the owner's stop", raw("stop", ownersStop(t, issueOf(t, pool, engine, "LEGION-208"), defaultTask)))
	if issue := issueOf(t, pool, engine, "LEGION-208"); issue.Phase != phase.Held || issue.Hold == nil ||
		issue.Hold.From != phase.Reviewing || issue.Hold.Reason != record.HoldTaskStopped {
		t.Fatalf("setup: after the owner's stop the issue is in %s with hold %+v; want held from reviewing for the stopped task", issue.Phase, issue.Hold)
	}
	push(42, headTwo)
	byX := func(d *record.ReviewDecision) bool {
		return d != nil && d.State == "approved" && d.ReviewID == x.ID && d.Head == headTwo
	}
	if d := reviewerDecision(t, pool); !byX(d) {
		t.Errorf("reviewer row after the push during the stop has decision %+v; want approval %d at %s, the review of #42's head", d, x.ID, headTwo)
	}
	stopped := issueOf(t, pool, engine, "LEGION-208")
	todo := intake.DispatchIssue{Key: stopped.Key, ResolvedRepo: stopped.Repo, Seq: stopped.LastDispatchSeq + 1, Type: "issue.updated",
		Status: "todo", Title: stopped.Title, Rank: stopped.Rank}
	mustTake(t, "a person's todo on the stopped root", raw("todo", todo))
	if issue := issueOf(t, pool, engine, "LEGION-208"); issue.Phase == phase.Held {
		t.Fatalf("setup: after the person's todo the issue is still held (hold %+v); want the stop ended", issue.Hold)
	}
	if d := reviewerDecision(t, pool); !byX(d) {
		t.Errorf("reviewer row after the todo ended the stop has decision %+v; want approval %d at %s still", d, x.ID, headTwo)
	}
}

func TestAReviewWithNoIDDecidesAfterAnAppliedReview(t *testing.T) {
	t.Parallel()
	apply, _, approval, pool := dismissalFixture(t, false, false)
	apply(approval)
	untimed := approval
	untimed.ID, untimed.SubmittedAt = 0, time.Time{}
	apply(untimed)
	if d := reviewerDecision(t, pool); d == nil || d.State != "approved" || d.ReviewID != 0 {
		t.Fatalf("reviewer row has decision %+v; want the approval with no id", d)
	}
}

func seedDismissalLink(t *testing.T, pool *pgxpool.Pool, repo string) record.PullRequest {
	t.Helper()
	linked := record.PullRequest{Issue: "LEGION-208", Repo: repo, Number: 43,
		Branch: "linked", HeadSHA: headOne, State: record.PullRequestOpen, Linked: true}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, linked.Issue, []record.PullRequestLink{{Repo: linked.Repo, Number: linked.Number}})
	})
	seedPR(t, pool, linked)
	return linked
}

func dismissalRound(t *testing.T, legacyApproval bool) (func(intake.PullRequestReview), func() string, intake.PullRequestReview) {
	t.Helper()
	apply, _, approval, pool := dismissalFixture(t, legacyApproval, false)
	return apply, func() string {
		if d := reviewerDecision(t, pool); d != nil {
			return d.State
		}
		return ""
	}, approval
}

func dismissalFixture(t *testing.T, legacyApproval, commentMode bool) (func(intake.PullRequestReview), func(int, string), intake.PullRequestReview, *pgxpool.Pool) {
	t.Helper()
	pool := migratedPool(t)
	issue := reviewRoot()
	issue.Repo, issue.GitHubRepo = "acme/widgets", "acme/widgets"
	seedAt(t, pool, issue, phase.Reviewing)
	pr := record.PullRequest{State: record.PullRequestOpen, Issue: issue.Key, Repo: issue.Repo,
		Number: 42, Branch: claim.IssueBranch(issue.Key), HeadSHA: headOne}
	if legacyApproval {
		pr.ReviewSeen.ID = 10
		seedPhase(t, pool, record.PhaseRow{Issue: issue.Key, Role: claim.RoleReviewer,
			Decision: &record.ReviewDecision{State: "approved", Head: headOne, Person: true}})
	}
	seedPR(t, pool, pr)
	engine := testEngine(config.DesignGateRootIssues, nil)
	engine.cfg.CommentReviews = commentMode
	publish := streamPublisherWith(t, pool, engine, []intake.LinkedPullRequest{{Issue: issue.Key, Repo: issue.Repo, Number: 43, Branch: "linked"}}, intake.ConsumerSpec{
		Project: issue.Project,
	})
	approval := intake.PullRequestReview{Repo: issue.Repo, Number: 42, ID: 6214393395, State: "approved",
		CommitID: headOne, HeadSHA: headOne, Author: "maintainer",
		SubmittedAt: time.Date(2026, 12, 7, 1, 6, 17, 0, time.UTC)}
	apply := func(review intake.PullRequestReview) {
		t.Helper()
		action := "submitted"
		if review.State == "dismissed" {
			action = "dismissed"
		}
		payload := map[string]any{
			"kind": "review", "action": action, "repo": review.Repo, "number": strconv.Itoa(review.Number),
			"parent_kind": "pr", "state": review.State, "commit_id": review.CommitID,
			"head_sha": review.HeadSHA, "author": review.Author,
		}
		if review.ID != 0 {
			payload["review_id"] = strconv.FormatInt(review.ID, 10)
		}
		if !review.SubmittedAt.IsZero() {
			payload["submitted_at"] = review.SubmittedAt.Format(time.RFC3339)
		}
		publish(fmt.Sprintf("notifications.github.acme.widgets.pr.%d.review", review.Number), "github", payload)
	}
	pushedAt := approval.SubmittedAt.Add(-30 * time.Second)
	push := func(number int, head string) {
		t.Helper()
		before := storedPullRequest(t, pool, issue.Repo, number)
		if before == nil {
			t.Fatalf("push of #%d: no pull request recorded", number)
		}
		pushedAt = pushedAt.Add(time.Minute)
		publish(fmt.Sprintf("notifications.github.acme.widgets.pr.%d", number), "github", map[string]any{
			"kind": "pr", "action": "synchronize", "repo": issue.Repo, "number": strconv.Itoa(number),
			"head_repo": issue.Repo, "head_ref": before.Branch, "head_sha": head, "before": before.HeadSHA,
			"base_ref": "main", "updated_at": pushedAt.Format(time.RFC3339), "merged": "false",
		})
		if after := storedPullRequest(t, pool, issue.Repo, number); after == nil || after.HeadSHA != head {
			t.Fatalf("the push of #%d to %s was not taken: %+v", number, head, after)
		}
	}
	return apply, push, approval, pool
}

// If this test fails because it is brittle, delete it.
func TestARoundStuckOnOtherCodeNamesWhatEndsIt(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		decision record.ReviewDecision
	}{
		{name: "the reviewer's approval of an earlier head", decision: record.ReviewDecision{State: "approved", Head: headOne}},
		{name: "a person's approval of the head the reviewer did not complete at", decision: record.ReviewDecision{State: "approved", Head: headTwo, Person: true}},
	} {
		for _, comment := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, comment reviews %t", tc.name, comment), func(t *testing.T) {
				t.Parallel()
				engine := testEngine(config.DesignGateRootIssues, nil)
				engine.cfg.CommentReviews = comment
				decision := tc.decision
				row := record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer, HandoffCommit: headOne, Decision: &decision}
				pr := record.PullRequest{State: record.PullRequestOpen, Repo: "sjawhar/legion", Number: 42, HeadSHA: headTwo}
				r := engine.pullRound(phase.Reviewing, row, &pr, true)
				if r.outcome != roundStuck || r.cause != stuckApprovedOtherCode {
					t.Fatalf("the round is %+v, want it stuck on an approval of other code", r)
				}
				if !strings.Contains(r.reason, headOne) || !strings.Contains(r.reason, headTwo) {
					t.Errorf("the stuck notice does not name both the earlier head and the current head: %q", r.reason)
				}
				want := comment && tc.decision.Person
				if named := strings.HasSuffix(r.reason, "only a REQUEST_CHANGES from an account with write access to the repository ends the round"); named != want {
					t.Errorf("the stuck notice says only a request for changes by an account with write access ends the round: %t, want %t: %q", named, want, r.reason)
				}
				if strings.Contains(r.reason, "reviewer's verdict") {
					t.Errorf("the stuck notice offers a handoff verdict: %q", r.reason)
				}
			})
		}
	}
}

func reviewStuckNotices(t *testing.T, pool *pgxpool.Pool) []record.Notice {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select coalesce(payload->>'role', ''), coalesce(payload->>'phase', ''), coalesce(payload->>'summary', ''),
		coalesce(payload->>'reason', ''), coalesce(payload->>'topic', '')
		from outbox where kind = 'notice' and payload->>'kind' = 'review-stuck' order by id`)
	if err != nil {
		t.Fatalf("read review-stuck notices: %v", err)
	}
	defer rows.Close()
	notices := []record.Notice{}
	for rows.Next() {
		notice := record.Notice{Kind: "review-stuck"}
		if err := rows.Scan(&notice.Role, &notice.Phase, &notice.Summary, &notice.Reason, &notice.Topic); err != nil {
			t.Fatalf("scan review-stuck notice: %v", err)
		}
		notices = append(notices, notice)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate review-stuck notices: %v", err)
	}
	return notices
}

const reviewClaim claim.Token = "legion-legion-legion-208-reviewer"

func seedRoundOneRows(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleReviewer})
	roundOne := record.RunEntry{Entry: 1, Task: "Continue root. Issue: LEGION-208. Phase: reviewing. Pull request: sjawhar/legion#42."}
	if !roundEntryOnOpenRun(t, pool, "LEGION-208", claim.RoleReviewer, roundOne, seededRaisedAt) {
		seedEntry(t, pool, "LEGION-208", claim.RoleReviewer, roundOne, seededRaisedAt)
	}
	seedPhase(t, pool, record.PhaseRow{Issue: "LEGION-208", Role: claim.RoleImplementer, Claim: wakeTokenOf(t, "LEGION-208", claim.RoleImplementer)})
	seedClaimSession(t, pool, reviewClaim, "ses-reviewer")
}

func roundEntryOnOpenRun(t *testing.T, pool *pgxpool.Pool, key string, role claim.Role, entry record.RunEntry, raised time.Time) bool {
	t.Helper()
	tag, err := pool.Exec(t.Context(), `update step_starts set entry = $3, entry_task = $4, given_task = $5, started_at = $6,
			record = jsonb_set(record, '{started_at}', to_jsonb($6::timestamptz))
		where issue = $1 and role = $2 and run = 'open' and generation = (select generation from issues where key = $1)`,
		key, string(role), entry.Entry, entry.Task, entry.Given, raised)
	if err != nil || tag.RowsAffected() > 1 {
		t.Fatalf("write entry %d on the %s's open run of %s: %d rows, %v", entry.Entry, role, key, tag.RowsAffected(), err)
	}
	return tag.RowsAffected() == 1
}

func seedClaimSession(t *testing.T, pool *pgxpool.Pool, token claim.Token, session string) {
	t.Helper()
	seedClaimSessionAs(t, pool, token, claim.RoleReviewer, session)
}

func seedClaimSessionAs(t *testing.T, pool *pgxpool.Pool, token claim.Token, role claim.Role, session string) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		values ($1, 'LEGION', 'LEGION-208', 'LEGION-208', $3, 1, $2, '', 'working', 0, 0, 0, 0)
		on conflict (token) do update set session = excluded.session`,
		string(token), session, string(role)); err != nil {
		t.Fatalf("seed the claim's session: %v", err)
	}
}

func reviewerDecision(t *testing.T, pool *pgxpool.Pool) *record.ReviewDecision {
	t.Helper()
	return phaseRowOf(t, pool, claim.RoleReviewer).Decision
}
