package api

import (
	"maps"
	"reflect"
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

// The test rows of the review-submission entry (contract_20261218082830_review-submission.go): the
// route it adds and the body the plugin sends it, its answer, and the issue's submitted reviews
// the state and the record carry.
func init() {
	registerEntryTestRows(entryTestRows{
		entry: reviewSubmissionContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/reviews/submit": reflect.TypeFor[ReviewSubmitRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerReviewSubmit: {roots: typesOf(ReviewSubmitResponse{}), bodies: []any{ReviewSubmitResponse{ReviewID: 4201, Head: "c0de0000000000000000000000000000000000ff"}}},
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

// The answer this entry adds, written from the body its answer row above records: review-submit.json
// is the review GitHub took, as `reviews/submit` answers it.
func TestReviewSubmitAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "review-submit.json", ReviewSubmitResponse{ReviewID: 4201, Head: "c0de0000000000000000000000000000000000ff"})
}

func TestSubmittedReviewsAreAbsentBelowTheirContract(t *testing.T) {
	t.Parallel()
	entry := entryNumber(reviewSubmissionContract)
	issue := Issue{SubmittedReviews: []SubmittedReviewView{submittedReviewContractView()}}
	for _, contract := range []int{entry - 1, entry} {
		shaped, _ := shapeAnswer(AnswerIssueRecord, issue, contract, contract)
		if got := len(shaped.(Issue).SubmittedReviews) != 0; got != (contract == entry) {
			t.Errorf("contract %d carries submitted reviews %t, want %t", contract, got, contract == entry)
		}
	}
	if len(issue.SubmittedReviews) != 1 {
		t.Fatal("serving an older caller changed the source snapshot")
	}
}
