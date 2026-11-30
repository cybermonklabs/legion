package verdict

import (
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// The heads of these cases: H the head decided, H0 any other commit.
const (
	h  = "H"
	h0 = "H0"
)

// ciReviewer is the bot login a verdict repository's entry names as its ci_reviewer.
const ciReviewer = "example-ci-review[bot]"

func approvedBy(author string, person bool, at string) Review {
	return Review{Head: at, Author: author, Person: person, State: StateApproved}
}

func refusedBy(author string, person bool, at string) Review {
	return Review{Head: at, Author: author, Person: person, State: StateChangesRequested}
}

func commentedBy(author string, person bool, at string) Review {
	return Review{Head: at, Author: author, Person: person, State: "commented"}
}

// submitted is review as GitHub numbered it and submitted it, minute minutes past ten: what orders
// each author's reviews (record.ReviewOrder), whatever order the daemon recorded them in.
func submitted(review Review, id int64, minute int) Review {
	review.GitHubID, review.SubmittedAt = id, time.Date(2026, 11, 20, 10, minute, 0, 0, time.UTC)
	return review
}

// dismissal is GitHub's dismissal of review, recorded as a row of its own: the review's id and the
// head it read, in the state dismissed.
func dismissal(review Review) Review {
	return Review{Head: review.Head, Author: review.Author, Person: review.Person, State: StateDismissed, GitHubID: review.GitHubID}
}

// legionHead is a head H a Legion issue owns, with reviews delivered by webhook, on a repository
// whose entry names its ci_reviewer.
func legionHead(reviews ...Review) Inputs {
	return Inputs{Head: h, Legion: true, CIReviewer: ciReviewer, Reviews: reviews}
}

// Decide is R4's table and refusals as this release reads them. On a head no Legion issue owns, the
// ci_reviewer's last review, the side reviewer's verdict where the entry takes side reviews, or a
// person's approval is the verdict; and on every head a refusal - the CI reviewer's request for
// changes, the side reviewer's changes, or a person's last review at the head asking for changes -
// beats every approval. On a head a Legion issue owns, no approval of anyone's is a verdict: only
// its checks and the steps of its task's plan can pass it (TestALegionHeadFollowsItsChecksAndItsReviewSteps),
// and these cases name neither, so such a head concludes failure where a refusal stands and nothing
// otherwise. A head that holds no verdict
// and no refusal gets no conclusion, so nothing is written on it. On a Legion head the daemon reads
// an author's write access for a request for changes alone (intake's resolveReviewPermission), so
// an approval there is given here as it arrives: with Person false.
func TestDecideIsR4sTable(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   Inputs
		want Conclusion
	}{
		// A head a Legion issue owns.
		{"a Legion head: nothing recorded", legionHead(), None},
		{"a Legion head: a person's approval is no verdict", legionHead(approvedBy("a-writer", true, h)), None},
		{"a Legion head: the CI reviewer's approval is no verdict", legionHead(approvedBy(ciReviewer, false, h)), None},
		{"a Legion head: a person's request for changes refuses it", legionHead(refusedBy("a-writer", true, h)), Failure},
		{"a Legion head: the same person's later approval lifts the refusal, and decides nothing",
			legionHead(refusedBy("a-writer", true, h), approvedBy("a-writer", true, h)), None},
		{"a Legion head: another person's approval lifts no refusal",
			legionHead(refusedBy("a-writer", true, h), approvedBy("another-writer", true, h)), Failure},
		{"a Legion head: a comment after a request for changes lifts nothing",
			legionHead(refusedBy("a-writer", true, h), commentedBy("a-writer", true, h)), Failure},
		{"a Legion head: an approval recorded after the same person's later refusal lifts nothing",
			legionHead(submitted(refusedBy("a-writer", true, h), 12, 5), submitted(approvedBy("a-writer", true, h), 11, 1)), Failure},
		{"a Legion head: a request for changes at another head refuses nothing here", legionHead(refusedBy("a-writer", true, h0)), None},
		{"a Legion head: an account with no write access refuses nothing", legionHead(refusedBy("a-reader", false, h)), None},
		{"a Legion head: the CI reviewer's request for changes refuses it", legionHead(refusedBy(ciReviewer, false, h)), Failure},
		{"a Legion head: the CI reviewer's later approval lifts its own request for changes, and decides nothing",
			legionHead(submitted(refusedBy(ciReviewer, false, h), 41, 1), submitted(approvedBy(ciReviewer, false, h), 42, 5)), None},
		{"a Legion head: the side reviewer's approve is no verdict", Inputs{Head: h, Legion: true, SideReviews: true, Side: ReviewerApprove}, None},

		// A head no Legion issue owns, on a repository whose entry names a ci_reviewer.
		{"an outside head: the CI reviewer named in another case than GitHub spells it", Inputs{Head: h, CIReviewer: "Example-CI-Review[bot]",
			Reviews: []Review{approvedBy(ciReviewer, false, h)}}, Success},
		{"an outside head: the CI reviewer approves", Inputs{Head: h, CIReviewer: ciReviewer, Reviews: []Review{approvedBy(ciReviewer, false, h)}}, Success},
		{"an outside head: the CI reviewer asks for changes", Inputs{Head: h, CIReviewer: ciReviewer, Reviews: []Review{refusedBy(ciReviewer, false, h)}}, Failure},
		{"an outside head: the CI reviewer's last review stands", Inputs{Head: h, CIReviewer: ciReviewer,
			Reviews: []Review{refusedBy(ciReviewer, false, h), approvedBy(ciReviewer, false, h)}}, Success},
		{"an outside head: a person's request for changes after the CI reviewer's approval", Inputs{Head: h, CIReviewer: ciReviewer,
			Reviews: []Review{approvedBy(ciReviewer, false, h), refusedBy("a-writer", true, h)}}, Failure},
		{"an outside head: the CI reviewer's approval recorded after its later request for changes", Inputs{Head: h, CIReviewer: ciReviewer,
			Reviews: []Review{submitted(refusedBy(ciReviewer, false, h), 22, 5), submitted(approvedBy(ciReviewer, false, h), 21, 1)}}, Failure},
		{"an outside head: a person's approval recorded after their later request for changes", Inputs{Head: h,
			Reviews: []Review{submitted(refusedBy("a-writer", true, h), 32, 5), submitted(approvedBy("a-writer", true, h), 31, 1)}}, Failure},
		{"an outside head: the CI reviewer's approval of another head", Inputs{Head: h, CIReviewer: ciReviewer, Reviews: []Review{approvedBy(ciReviewer, false, h0)}}, None},
		{"an outside head: a bot that is not the CI reviewer", Inputs{Head: h, CIReviewer: ciReviewer,
			Reviews: []Review{approvedBy("another-bot[bot]", false, h), refusedBy("another-bot[bot]", false, h)}}, None},
		{"an outside head: a person's approval", Inputs{Head: h, CIReviewer: ciReviewer, Reviews: []Review{approvedBy("a-writer", true, h)}}, Success},
		{"an outside head: an approval by an account with no write access", Inputs{Head: h, CIReviewer: ciReviewer, Reviews: []Review{approvedBy("a-reader", false, h)}}, None},
		{"an outside head: a person's approval GitHub dismissed decides nothing", Inputs{Head: h,
			Reviews: []Review{submitted(approvedBy("a-writer", true, h), 51, 1), dismissal(submitted(approvedBy("a-writer", true, h), 51, 1))}}, None},
		{"an outside head: the CI reviewer's approval GitHub dismissed decides nothing", Inputs{Head: h, CIReviewer: ciReviewer,
			Reviews: []Review{submitted(approvedBy(ciReviewer, false, h), 52, 1), dismissal(submitted(approvedBy(ciReviewer, false, h), 52, 1))}}, None},
		{"an outside head: a dismissed approval leaves the same person's earlier request for changes standing", Inputs{Head: h,
			Reviews: []Review{submitted(refusedBy("a-writer", true, h), 53, 1), submitted(approvedBy("a-writer", true, h), 54, 5),
				dismissal(submitted(approvedBy("a-writer", true, h), 54, 5))}}, Failure},
		{"an outside head: a dismissed request for changes still refuses", Inputs{Head: h,
			Reviews: []Review{submitted(refusedBy("a-writer", true, h), 55, 1), dismissal(submitted(refusedBy("a-writer", true, h), 55, 1))}}, Failure},
		{"an outside head: another person's approval stands beside a dismissed one", Inputs{Head: h,
			Reviews: []Review{submitted(approvedBy("a-writer", true, h), 56, 1), dismissal(submitted(approvedBy("a-writer", true, h), 56, 1)),
				submitted(approvedBy("another-writer", true, h), 57, 2)}}, Success},

		// A head no Legion issue owns, on a repository whose entry takes side reviews.
		{"an outside head: the side reviewer approves", Inputs{Head: h, SideReviews: true, Side: ReviewerApprove}, Success},
		{"an outside head: the side reviewer asks for changes", Inputs{Head: h, SideReviews: true, Side: ReviewerChanges}, Failure},
		{"an outside head: a person's refusal beats the side reviewer's approve", Inputs{Head: h, SideReviews: true, Side: ReviewerApprove,
			Reviews: []Review{refusedBy("a-writer", true, h)}}, Failure},
		{"an outside head: a side verdict where the entry takes none", Inputs{Head: h, Side: ReviewerApprove}, None},

		// A head no Legion issue owns, on a repository whose entry names neither.
		{"an outside head with neither: a person's approval", Inputs{Head: h, Reviews: []Review{approvedBy("a-writer", true, h)}}, Success},
		{"an outside head with neither: nothing recorded", Inputs{Head: h}, None},
		{"an outside head with neither: a bot's approval", Inputs{Head: h, Reviews: []Review{approvedBy(ciReviewer, false, h)}}, None},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide(tc.in); got != tc.want {
				t.Errorf("Decide(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// The steps of the project's default steps, `planner implementer tester reviewer acceptance:owner`,
// as the writer reads them at a head (the daemon's legionInputs), each review step with its agent's
// verdict there: the reviewer's and the owner's acceptance's.
func defaultSteps(reviewer, owner Word) []Step {
	return []Step{{Type: plan.TypePlanning}, {Type: plan.TypeImplementation}, {Type: plan.TypeTesting},
		{Type: plan.TypeReview, Verdict: reviewer}, {Type: plan.TypeReview, Verdict: owner}}
}

// checksReading is the head's set of checks, one for each state given, in that order.
func checksReading(states ...string) []Check {
	checks := make([]Check, 0, len(states))
	for i, state := range states {
		checks = append(checks, Check{Name: string(rune('a' + i)), State: state})
	}
	return checks
}

// On a head a Legion issue owns, legion-verdict follows the checks of the task and the steps of its
// plan (spec R4): success only where each check reads yes at the head, whatever steps the plan
// names, and every review step's agent approved that head; failure where a check reads no there or
// a review step's agent asked for changes there; and nothing otherwise, a head with no set of
// checks held among them. No approval of anyone's passes such a head, and a person's request for
// changes still refuses it. The check reads no maker of a commit.
func TestALegionHeadFollowsItsChecksAndItsReviewSteps(t *testing.T) {
	legion := func(steps []Step, checks []Check, reviews ...Review) Inputs {
		in := legionHead(reviews...)
		in.Steps, in.Checks = steps, checks
		return in
	}
	approve, changes := ReviewerApprove, ReviewerChanges
	for _, tc := range []struct {
		name string
		in   Inputs
		want Conclusion
	}{
		{"each check yes, the reviewer and the owner approve", legion(defaultSteps(approve, approve), checksReading(StateYes, StateYes)), Success},
		{"each check yes, the owner has not decided", legion(defaultSteps(approve, ""), checksReading(StateYes)), None},
		{"each check yes, the reviewer has not decided", legion(defaultSteps("", approve), checksReading(StateYes)), None},
		{"no set of checks held at the head", legion(defaultSteps(approve, approve), nil), None},
		{"a check reads unknown", legion(defaultSteps(approve, approve), checksReading(StateYes, StateUnknown)), None},
		{"a check with no state held", legion(defaultSteps(approve, approve), checksReading(StateYes, "")), None},
		{"an empty set of checks", legion(defaultSteps(approve, approve), []Check{}), Success},
		{"a check reads no, whatever the steps say", legion(defaultSteps(approve, approve), checksReading(StateYes, StateNo)), Failure},
		{"a check reads no before any review step decided", legion(defaultSteps("", ""), checksReading(StateNo)), Failure},
		{"the reviewer asks for changes", legion(defaultSteps(changes, ""), checksReading(StateYes)), Failure},
		{"the owner asks for changes", legion(defaultSteps(approve, changes), checksReading(StateYes)), Failure},
		{"the reviewer asks for changes before any state is held", legion(defaultSteps(changes, ""), nil), Failure},
		{"a plan with no testing step: each check yes and the reviewer approves",
			legion([]Step{{Type: plan.TypeImplementation}, {Type: plan.TypeReview, Verdict: approve}}, checksReading(StateYes)), Success},
		{"a plan with no testing step: no set of checks held",
			legion([]Step{{Type: plan.TypeImplementation}, {Type: plan.TypeReview, Verdict: approve}}, nil), None},
		{"a plan with no testing step: a check reads no",
			legion([]Step{{Type: plan.TypeImplementation}, {Type: plan.TypeReview, Verdict: approve}}, checksReading(StateNo)), Failure},
		{"a plan with no review step: each check yes",
			legion([]Step{{Type: plan.TypeImplementation}, {Type: plan.TypeTesting}}, checksReading(StateYes)), Success},
		{"every step passed, and a person asked for changes there",
			legion(defaultSteps(approve, approve), checksReading(StateYes), refusedBy("a-writer", true, h)), Failure},
		{"every step passed, and the CI reviewer asked for changes there",
			legion(defaultSteps(approve, approve), checksReading(StateYes), refusedBy(ciReviewer, false, h)), Failure},
		{"each check yes and a person approves, with no review step's verdict",
			legion(defaultSteps("", ""), checksReading(StateYes), approvedBy("a-writer", true, h)), None},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := Decide(tc.in); got != tc.want {
				t.Errorf("Decide(%+v) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

// Decide takes each author's last review by the order the record orders reviews by
// (record.ReviewOrder.After): this package writes that rule out, since it imports no record, and
// each pair here, in both directions, is ordered by the two alike. The pairs are record's own:
// a draft submitted late, two reviews of one moment, a review with no time, and one review.
func TestReviewsAreOrderedAsTheRecordOrdersThem(t *testing.T) {
	early := time.Date(2026, 11, 20, 10, 0, 0, 0, time.UTC)
	late := early.Add(time.Minute)
	for _, pair := range [][2]Review{
		{{SubmittedAt: late, GitHubID: 1}, {SubmittedAt: early, GitHubID: 2}},
		{{SubmittedAt: early, GitHubID: 2}, {SubmittedAt: early, GitHubID: 1}},
		{{GitHubID: 2}, {SubmittedAt: late, GitHubID: 1}},
		{{SubmittedAt: early, GitHubID: 1}, {SubmittedAt: early, GitHubID: 1}},
	} {
		for _, ab := range [][2]Review{pair, {pair[1], pair[0]}} {
			a, b := ab[0], ab[1]
			want := record.ReviewOrder{SubmittedAt: a.SubmittedAt, ID: a.GitHubID}.After(record.ReviewOrder{SubmittedAt: b.SubmittedAt, ID: b.GitHubID})
			if got := after(a, b); got != want {
				t.Errorf("after(%+v, %+v) = %v, want %v as record.ReviewOrder.After answers", a, b, got, want)
			}
		}
	}
}
