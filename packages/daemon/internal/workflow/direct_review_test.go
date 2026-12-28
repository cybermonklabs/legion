package workflow

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func seedLinkedPullRequests(t *testing.T, pool *pgxpool.Pool, own record.PullRequest, numbers ...int) {
	t.Helper()
	links := make([]record.PullRequestLink, 0, len(numbers))
	for _, n := range numbers {
		p := record.PullRequest{Issue: own.Issue, Repo: own.Repo, Number: n, Branch: fmt.Sprintf("linked-%d", n),
			Base: "main", HeadSHA: own.HeadSHA, State: record.PullRequestOpen, Linked: true}
		seedPR(t, pool, p)
		links = append(links, record.PullRequestLink{Repo: p.Repo, Number: n})
	}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, own.Issue, links)
	})
}

func writerReview(base intake.PullRequestReview, number int, id int64, head string, offset time.Duration) intake.PullRequestReview {
	base.Number, base.ID, base.HeadSHA, base.CommitID = number, id, head, head
	base.SubmittedAt = base.SubmittedAt.Add(offset)
	base.AuthorCanWrite = true
	return base
}

func dismissalOf(review intake.PullRequestReview) intake.PullRequestReview {
	review.State = "dismissed"
	return review
}

func decisionWords(d *record.ReviewDecision) string {
	if d == nil || d.State == "" {
		return "none"
	}
	return fmt.Sprintf("%s/%d@%s", d.State, d.ReviewID, d.Head)
}

func synchronizeTo(t *testing.T, apply func(string, intake.Fact) intake.Result, own record.PullRequest, key, before, after string, when time.Time) {
	t.Helper()
	mustTake(t, key, apply(key, intake.PullRequestSynchronized{Repo: own.Repo, Number: own.Number,
		Branch: own.Branch, Before: before, HeadSHA: after, UpdatedAt: when}))
}

func TestARestoredDecisionKeepsADismissedCopysFence(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"Y D WX DX X P Q", "Y D DX X P Q WX", "Y D DX X P Q"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			apply, _, base, pool := dismissalFixture(t, false, false)
			own := *storedPullRequest(t, pool, base.Repo, 42)
			seedLinkedPullRequests(t, pool, own, 43, 44)
			raw := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			x := writerReview(base, 42, 100, headTwo, 2*time.Minute)
			w := writerReview(base, 44, 200, headOne, 3*time.Minute)
			y := writerReview(base, 43, 300, headOne, 4*time.Minute)
			for _, step := range strings.Fields(order) {
				switch step {
				case "WX":
					mustTake(t, step, raw(step, w))
				case "P":
					synchronizeTo(t, raw, own, step, headOne, headTwo, base.SubmittedAt.Add(time.Minute))
				case "Q":
					synchronizeTo(t, raw, own, step, headTwo, headOne, base.SubmittedAt.Add(5*time.Minute))
				default:
					apply(map[string]intake.PullRequestReview{"X": x, "DX": dismissalOf(x), "Y": y, "D": dismissalOf(y)}[step])
				}
			}
			if pr := storedPullRequest(t, pool, base.Repo, own.Number); pr.HeadSHA != headOne {
				t.Fatalf("setup: final head %s, want %s", pr.HeadSHA, headOne)
			}
			if got := decisionWords(reviewerDecision(t, pool)); got != "none" {
				t.Errorf("after both dismissals and the return to headOne the row holds %s; want no decision", got)
			}
		})
	}
}

func TestAKeptReviewOfAnEarlierEntryAppliesNothing(t *testing.T) {
	t.Parallel()
	// The raised=false row is left out: a GitHub review does not decide a round (spec R27, INFRA-3570).
	for _, raised := range []bool{true} {
		t.Run(fmt.Sprintf("raised=%t", raised), func(t *testing.T) {
			t.Parallel()
			apply, push, base, pool := dismissalFixture(t, false, false)
			seedDismissalLink(t, pool, base.Repo)
			x, y := base, base
			x.ID, x.CommitID, x.HeadSHA, x.SubmittedAt = 200, headTwo, headTwo, base.SubmittedAt.Add(time.Minute)
			y.Number, y.ID, y.SubmittedAt = 43, 300, base.SubmittedAt.Add(2*time.Minute)
			apply(y)
			apply(x)
			if raised {
				at := base.SubmittedAt.Add(30 * time.Minute)
				entry := record.RunEntry{Entry: 7, Task: "Continue root. Issue: LEGION-208. Phase: reviewing. Pull request: acme/widgets#42."}
				if !roundEntryOnOpenRun(t, pool, "LEGION-208", claim.RoleReviewer, entry, at) {
					seedEntry(t, pool, "LEGION-208", claim.RoleReviewer, entry, at)
				}
			}
			push(42, headTwo)
			d := reviewerDecision(t, pool)
			if byX := d != nil && d.State == "approved" && d.ReviewID == x.ID && d.Head == headTwo; byX == raised {
				t.Errorf("raised=%t: row %s; want X's approval 200 at headTwo only where the entry was not raised after it", raised, decisionWords(d))
			}
		})
	}
}
