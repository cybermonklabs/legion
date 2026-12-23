package workflow

import (
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

// Each phase ends with the handoff record internal/phase names for it, written by the role it names,
// and a phase with no handoff with none.
func TestEachPhaseEndsWithTheDaemonsHandoff(t *testing.T) {
	t.Parallel()
	for _, p := range phase.All {
		word, writer, _ := phase.Handoff(p)
		gotWord, gotWriter := handoffOf(Phase(p))
		if gotWord != word || gotWriter != string(writer) {
			t.Errorf("phase %s ends with the record %q by %q here, and %q by %q in internal/phase", p, gotWord, gotWriter, word, writer)
		}
	}
}

// Under `review_on_github: comment` (PullRequest.CommentReviews) no review of the review App decides
// a round, so each round a completion finds stuck names the reviewer's verdict at its completion as
// what ends it: no decision, the reviewer's approval of an earlier head, and a person's approval of
// the head the reviewer did not complete at. Control: at approve, none names the verdict.
func TestARoundStuckUnderCommentReviewsNamesTheVerdict(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name  string
		d     ReviewDecision
		cause stuckCause
		names string
	}{
		{"no decision", ReviewDecision{}, stuckUndecided, commentReviewsDecideNothing},
		{"the reviewer's approval of an earlier head", ReviewDecision{State: DecisionApproved, Head: "h1"}, stuckApprovedOtherCode, verdictEnds("h2")},
		{"a person's approval of the head the reviewer did not complete at", ReviewDecision{State: DecisionApproved, Head: "h2", Person: true},
			stuckApprovedOtherCode, verdictEnds("h2")},
	} {
		for _, comment := range []bool{true, false} {
			pr := PullRequest{State: PullRequestOpen, Repo: "o/r", Number: 9, Head: "h2", CommentReviews: comment}
			r := pullRound(100, Row{Commit: "h1"}, tc.d, &pr, true)
			if r.outcome != roundStuck || r.cause != tc.cause {
				t.Fatalf("%s, comment reviews %t: the round is %+v, want it stuck with cause %d", tc.name, comment, r, tc.cause)
			}
			if named := strings.Contains(r.reason, tc.names); named != comment {
				t.Errorf("%s, comment reviews %t: the words name %q: %t, want %t: %q", tc.name, comment, tc.names, named, comment, r.reason)
			}
		}
	}
}
