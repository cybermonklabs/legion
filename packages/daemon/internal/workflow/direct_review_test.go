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

// seedLinkedPullRequests links each of numbers to own's issue, each an open pull request at own's
// head on a branch of its own.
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

// writerReview is base as a review of pull request number at head, with id, submitted offset after
// base, by an author with write access.
func writerReview(base intake.PullRequestReview, number int, id int64, head string, offset time.Duration) intake.PullRequestReview {
	base.Number, base.ID, base.HeadSHA, base.CommitID = number, id, head, head
	base.SubmittedAt = base.SubmittedAt.Add(offset)
	base.AuthorCanWrite = true
	return base
}

// dismissalOf is GitHub's dismissal of review.
func dismissalOf(review intake.PullRequestReview) intake.PullRequestReview {
	review.State = "dismissed"
	return review
}

// storedReviewFacts reads committed review facts for one pull request, before any round selection.
func storedReviewFacts(t *testing.T, pool *pgxpool.Pool, repo string, number int) []record.ReviewFact {
	t.Helper()
	var facts []record.ReviewFact
	seedRecord(t, pool, func(tx pgx.Tx) (err error) {
		facts, err = record.NewStore().ReviewFacts(t.Context(), tx, []record.StepPullRequest{{Repo: repo, Number: number}})
		return err
	})
	return facts
}

func mustStoreReview(t *testing.T, pool *pgxpool.Pool, review intake.PullRequestReview) record.ReviewFact {
	t.Helper()
	facts := storedReviewFacts(t, pool, review.Repo, review.Number)
	for _, fact := range facts {
		if fact.ReviewID != review.ID {
			continue
		}
		if fact.Author != strings.ToLower(review.Author) || fact.State != review.State || !fact.SubmittedAt.Equal(review.SubmittedAt) {
			t.Fatalf("%s#%d review %d = %+v, want %s by %s submitted at %s",
				review.Repo, review.Number, review.ID, fact, review.State, review.Author, review.SubmittedAt)
		}
		return fact
	}
	t.Fatalf("%s#%d review %d is missing from %+v", review.Repo, review.Number, review.ID, facts)
	return record.ReviewFact{}
}

// decisionWords is d as state/review id@head, "none" for no decision.
func decisionWords(d *record.ReviewDecision) string {
	if d == nil || d.State == "" {
		return "none"
	}
	return fmt.Sprintf("%s/%d@%s", d.State, d.ReviewID, d.Head)
}

// synchronizeTo applies GitHub's synchronize of own from before to after, at when, under key.
func synchronizeTo(t *testing.T, apply func(string, intake.Fact) intake.Result, own record.PullRequest, key, before, after string, when time.Time) {
	t.Helper()
	mustTake(t, key, apply(key, intake.PullRequestSynchronized{Repo: own.Repo, Number: own.Number,
		Branch: own.Branch, Before: before, HeadSHA: after, UpdatedAt: when}))
}

// Own #42 and linked #43 and #44 stand at headOne. X approves #42 at headTwo (100); W approves #44
// at headOne (200); Y approves #43 at headOne (300), newer than both, and so decides #42 too; D and
// DX are GitHub's dismissals of Y and X; P pushes #42 to headTwo and Q back to headOne. Y, though
// dismissed, still holds back the older reviews of headOne once #42 visited headTwo, so W never
// decides #42, and the row ends with no decision.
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

// Own #42 and linked #43 stand at headOne. Y approves #43 at headOne (300) and decides #42 too; X
// approves #42 at headTwo (200) and is held back; #42 is pushed to headTwo (P), closed (C) and
// reopened at headTwo (R). Where the reopen is the first the record hears of headTwo, it applies X
// as the push would, so every order ends with X's approval.
func TestAReopenAtTheKeptReviewsHeadAppliesIt(t *testing.T) {
	t.Parallel()
	for _, order := range []string{"Y X P C R", "Y X C R P", "Y P C R X"} {
		t.Run(order, func(t *testing.T) {
			t.Parallel()
			apply, _, base, pool := dismissalFixture(t, false, false)
			own := *storedPullRequest(t, pool, base.Repo, 42)
			seedLinkedPullRequests(t, pool, own, 43)
			raw := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			x := writerReview(base, 42, 200, headTwo, 2*time.Minute)
			y := writerReview(base, 43, 300, headOne, 3*time.Minute)
			for _, step := range strings.Fields(order) {
				switch step {
				case "P":
					synchronizeTo(t, raw, own, step, headOne, headTwo, base.SubmittedAt.Add(time.Minute))
				case "C":
					at := base.SubmittedAt.Add(4 * time.Minute)
					mustTake(t, step, raw(step, intake.PullRequestClosed{Repo: own.Repo, Number: own.Number,
						HeadSHA: headTwo, UpdatedAt: at, ClosedAt: at}))
				case "R":
					mustTake(t, step, raw(step, intake.PullRequestOpened{Repo: own.Repo, Number: own.Number,
						Branch: own.Branch, Base: "main", HeadSHA: headTwo, UpdatedAt: base.SubmittedAt.Add(5 * time.Minute), Reopened: true}))
				default:
					apply(map[string]intake.PullRequestReview{"X": x, "Y": y}[step])
				}
			}
			if pr := storedPullRequest(t, pool, base.Repo, own.Number); pr.State != record.PullRequestOpen || pr.HeadSHA != headTwo {
				t.Fatalf("setup: final state %s head %s, want open at headTwo", pr.State, pr.HeadSHA)
			}
			if got, want := decisionWords(reviewerDecision(t, pool)), "approved/200@"+headTwo; got != want {
				t.Errorf("the reopened pull request's own approval is missing: row %s, want %s", got, want)
			}
		})
	}
}

// Linked #43 and #44 share one branch at headOne, beside own #42. Y approves #42 at headOne (300)
// and decides both; X approves #43 at headTwo (100) and Z #44 at headTwo (200), each held back; GitHub
// dismisses Z. The branch is pushed to headTwo, and each of #43 and #44 is closed and reopened at
// headTwo, the push before or after those. Each keeps its own fact. A ready #44's dismissal
// prevents the same author's earlier review from counting on #43; a draft #44 supplies no copy.
func TestKeptReviewsApplyToEachReopenedPullRequestOfAPushedBranch(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		pushFirst bool
		draft     bool
	}{
		{"push-before-lifecycle", true, false}, {"push-after-lifecycle", false, false},
		{"draft-push-before-lifecycle", true, true}, {"draft-push-after-lifecycle", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			apply, _, base, pool := dismissalFixture(t, false, false)
			own := *storedPullRequest(t, pool, base.Repo, 42)
			seedLinkedPullRequests(t, pool, own, 43, 44)
			first := *storedPullRequest(t, pool, base.Repo, 43)
			second := *storedPullRequest(t, pool, base.Repo, 44)
			second.Branch, second.Base = first.Branch, "release"
			seedPR(t, pool, second)
			if tc.draft {
				seedRecord(t, pool, func(tx pgx.Tx) error {
					at := base.SubmittedAt.Add(-time.Minute)
					_, err := record.NewStore().SetPullRequestDraft(t.Context(), tx, second.Repo, second.Number, true, at, at)
					return err
				})
			}
			raw := applyFactsRaw(t, pool, testEngine(config.DesignGateRootIssues, nil))
			x := writerReview(base, 43, 100, headTwo, 2*time.Minute)
			z := writerReview(base, 44, 200, headTwo, 3*time.Minute)
			y := writerReview(base, 42, 300, headOne, 4*time.Minute)
			apply(y)
			apply(x)
			mustTake(t, "held-back Z", raw("Z", z))
			mustTake(t, "Z dismissed", raw("DZ", dismissalOf(z)))
			for _, n := range []int{43, 44} {
				if d := storedPullRequest(t, pool, base.Repo, n).ReviewDecision; d == nil || d.ReviewID != y.ID {
					t.Fatalf("setup: #%d holds %s, want the copy of %d", n, decisionWords(d), y.ID)
				}
			}
			push := func() {
				mustTake(t, "branch push", raw("branch-push", intake.Push{Repo: own.Repo, Branch: first.Branch,
					Before: headOne, After: headTwo, Pusher: "maintainer", Sender: "maintainer"}))
			}
			if tc.pushFirst {
				push()
			}
			for _, p := range []record.PullRequest{first, second} {
				at := base.SubmittedAt.Add(5 * time.Minute)
				mustTake(t, "close", raw(fmt.Sprintf("close-%d", p.Number), intake.PullRequestClosed{
					Repo: p.Repo, Number: p.Number, HeadSHA: headTwo, UpdatedAt: at, ClosedAt: at}))
				mustTake(t, "reopen", raw(fmt.Sprintf("reopen-%d", p.Number), intake.PullRequestOpened{
					Repo: p.Repo, Number: p.Number, Branch: p.Branch, Base: p.Base, HeadSHA: headTwo,
					Draft: new(tc.draft && p.Number == second.Number), UpdatedAt: at.Add(time.Minute), Reopened: true}))
			}
			if !tc.pushFirst {
				push()
			}
			a := storedPullRequest(t, pool, first.Repo, first.Number)
			b := storedPullRequest(t, pool, second.Repo, second.Number)
			if a.State != record.PullRequestOpen || b.State != record.PullRequestOpen || a.HeadSHA != headTwo || b.HeadSHA != headTwo {
				t.Fatalf("setup: final #43 %s at %s, #44 %s at %s; want both open at headTwo", a.State, a.HeadSHA, b.State, b.HeadSHA)
			}
			want := "none"
			if tc.draft {
				want = "approved/100@" + headTwo
			}
			if got, other := decisionWords(a.ReviewDecision), decisionWords(b.ReviewDecision); got != want || other != "none" {
				t.Errorf("#43 holds %s and #44 %s; want %s and no decision respectively", got, other, want)
			}
			if facts := storedReviewFacts(t, pool, first.Repo, first.Number); len(facts) != 1 || facts[0].ReviewID != x.ID || facts[0].Head != headTwo || facts[0].Dismissed {
				t.Errorf("#43 stored %+v, want only its own undismissed approval %d at headTwo", facts, x.ID)
			}
			if facts := storedReviewFacts(t, pool, second.Repo, second.Number); len(facts) != 1 || facts[0].ReviewID != z.ID || facts[0].Head != headTwo || !facts[0].Dismissed {
				t.Errorf("#44 stored %+v, want only its own dismissed approval %d at headTwo", facts, z.ID)
			}
		})
	}
}

// M waits at its merge's gate on the maintainer's approval 3. The maintainer's newer review 5 is
// dismissed (D), its submission delivered (A), and the gate's read answered (G), in each order. A
// dismissal that reaches the record before its submission already stands for it, so in every order
// with review 5 M stays at its reviewer's step; with none (G) it goes on to its merge.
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

// M's own pull request stands at head-m beside linked #90. Y approves #90 at head-m (20) and decides
// M's too; X approves M's at head-m-next (10) and is held back; V (30), M's newest review, is
// submitted and dismissed. P pushes M's pull request to head-m-next. With no V, the push applies X.
// Where the record heard of V while M's step waited for a verifying, so no round took it, or after
// the push, X does not stand: V is GitHub's newest review of the pull request.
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
				if fact := mustStoreReview(t, f.pool, v); !fact.Dismissed {
					t.Fatalf("setup: V was not recorded as dismissed: %+v", fact)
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

// Own #42 and linked #43 stand at headOne. Y approves #43 at headOne (300) and decides #42 too; X
// approves #42 at headTwo (200) and is held back. The reviewer's entry is then raised again, after
// both reviews, and #42 is pushed to headTwo. X is of the earlier entry and decides nothing in the
// later one; with the entry not raised again, X decides #42 on the push.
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
