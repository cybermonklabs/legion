package workflow

import (
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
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

func TestADismissalBeforeTheGatesReadDecidesInItsSubmissionsPlace(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"DGA", "DAG", "ADG", "G"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			f, apply, pr, approval := gateWait(t)
			reportAtTheGate(t, f, apply, pr)
			key := f.issue.Key
			if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.StepWait != record.StepWaitAttestation || m.Place != stepPlace(2) {
				t.Fatalf("setup: M is not at its merge's gate: %+v", m)
			}
			if _, queued := f.queuedRead("m"); !queued {
				t.Fatal("setup: no read is owed at M's gate")
			}
			newer := writerReview(approval, pr.Number, 5, pr.HeadSHA, 2*time.Minute)
			for _, step := range order {
				switch step {
				case 'D':
					mustTake(t, "dismissal 5", apply("D", dismissalOf(newer)))
				case 'A':
					mustTake(t, "submission 5", apply("A", newer))
				case 'G':
					answerTheGate(t, f, pr)
					want := stepPlace(2)
					if order == "G" {
						want = record.TaskPlace{Kind: record.PlaceMerge}
					}
					if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.Place != want {
						t.Errorf("the gate after %s moved M to %+v; want %+v", order, m.Place, want)
					}
				}
			}
		})
	}
}

func TestANewerReviewTheRecordSawSupersedesAKeptApproval(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"plain", "newer-during-verifying", "newer-after-push"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			f, apply, own, base := gateWait(t)
			key := f.issue.Key
			seedLinkedPullRequests(t, f.pool, own, 90)
			x := writerReview(base, own.Number, 10, "head-m-next", 2*time.Minute)
			v := writerReview(base, own.Number, 30, x.HeadSHA, 4*time.Minute)
			y := writerReview(base, 90, 20, own.HeadSHA, 3*time.Minute)
			mustTake(t, "copied Y", apply("Y", y))
			mustTake(t, "kept X", apply("X", x))
			if d := reviewerRowOf(t, f.pool, key, "m").Decision; d == nil || d.ReviewID != y.ID {
				t.Fatalf("setup: X was not held back; row %s", decisionWords(d))
			}
			setWait := func(wait record.StepWait) {
				t.Helper()
				seedRecord(t, f.pool, func(tx pgx.Tx) error {
					if wait == record.StepWaitNone {
						return f.engine.store.SetStepWait(t.Context(), tx, key, f.issue.Generation, "m", wait, nil)
					}
					since := stepClock.Add(6 * time.Minute)
					return f.engine.store.SetStepWait(t.Context(), tx, key, f.issue.Generation, "m", wait, &since)
				})
				if m := tasksOf(t, f.pool, f.engine, key)["m"]; m.StepWait != wait {
					t.Fatalf("setup: M waits %q; want %q", m.StepWait, wait)
				}
			}
			reviewNewest := func() {
				mustTake(t, "newest submission", apply("V", v))
				mustTake(t, "newest dismissal", apply("DV", dismissalOf(v)))
				if p := storedPullRequest(t, f.pool, own.Repo, own.Number); p.ReviewSeen.ID != v.ID {
					t.Fatalf("setup: the record did not take V: seen %d, want %d", p.ReviewSeen.ID, v.ID)
				}
			}
			if order == "newer-during-verifying" {
				setWait(record.StepWaitVerifying)
				reviewNewest()
				if d := reviewerRowOf(t, f.pool, key, "m").Decision; d == nil || d.ReviewID != y.ID {
					t.Fatalf("setup: V decided the row during the verifying wait: %s", decisionWords(d))
				}
				setWait(record.StepWaitNone)
			}
			synchronizeTo(t, apply, own, "P", own.HeadSHA, x.HeadSHA, stepClock.Add(4*time.Minute))
			if order == "newer-after-push" {
				reviewNewest()
			}
			p := storedPullRequest(t, f.pool, own.Repo, own.Number)
			if p.HeadSHA != x.HeadSHA {
				t.Fatalf("setup: the push was not taken: head %s", p.HeadSHA)
			}
			d := reviewerRowOf(t, f.pool, key, "m").Decision
			switch order {
			case "plain":
				if got := decisionWords(d); got != "approved/10@head-m-next" {
					t.Errorf("control: row %s; want X's approval 10 at head-m-next", got)
				}
			case "newer-during-verifying":
				if d != nil && d.Head == p.HeadSHA && d.State != "" {
					t.Errorf("the push applied X although the record took V, newer and dismissed: row %s", decisionWords(d))
				}
			case "newer-after-push":
				if got := decisionWords(d); got != "none" {
					t.Errorf("row %s after V's dismissal; want no decision", got)
				}
			}
		})
	}
}

func TestAKeptReviewOfAnEarlierEntryAppliesNothing(t *testing.T) {
	t.Parallel()
	for _, raised := range []bool{false, true} {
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
