package workflow

import (
	"context"
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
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
