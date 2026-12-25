package api

import (
	"maps"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

func submittedReviewContractView() SubmittedReviewView {
	return SubmittedReviewView{Repo: "acme/widgets", Number: 42, ReviewID: 4201, Event: "approve", Head: "c0de0000000000000000000000000000000000ff",
		Claim: "legion-legion-legion-208-reviewer", Session: "ses_reviewer_LEGION-208", Entry: 3, SubmittedAt: time.Date(2026, 12, 14, 7, 49, 27, 0, time.UTC)}
}

type reviewSubmitAnswer struct {
	ReviewID int64  `json:"reviewId"`
	Head     string `json:"head"`
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: reviewSubmissionContract,
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerReviewSubmit: {roots: typesOf(reviewSubmitAnswer{}), bodies: []any{reviewSubmitAnswer{ReviewID: 4201, Head: "c0de0000000000000000000000000000000000ff"}}},
			}
		},
		states: func(*testing.T) []State {
			return []State{{Issues: map[string]Issue{"LEGION-208": {Key: "LEGION-208", Generation: 1,
				Phase: phase.Reviewing, Status: "needs_review", Tree: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main",
				Workers: map[claim.Role]PhaseView{}, SubmittedReviews: []SubmittedReviewView{submittedReviewContractView()}}}}}
		},
		carry: func(state State) State {
			issues := maps.Clone(state.Issues)
			keys := slices.Sorted(maps.Keys(issues))
			if len(keys) != 0 {
				issue := issues[keys[0]]
				issue.SubmittedReviews = []SubmittedReviewView{submittedReviewContractView()}
				issues[keys[0]] = issue
			}
			state.Issues = issues
			return state
		},
	})
}

func TestReviewSubmitAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "review-submit.json", reviewSubmitAnswer{ReviewID: 4201, Head: "c0de0000000000000000000000000000000000ff"})
}
