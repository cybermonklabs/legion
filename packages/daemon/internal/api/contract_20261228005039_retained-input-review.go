package api

import (
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// 20261228005039 retained-input-review lets the saved reviewer report the tree comparison
// it made before branch preparation. POST /legion/v1/reviews/retained-input binds the result
// to the current saved run, input and base. An unreadable base leaves a retryable task wait.
const retainedInputReviewContract = 20261228005039

func init() {
	registerEntry(contractEntry{
		id: retainedInputReviewContract, slug: "retained-input-review",
		answers:         []Answer{{ID: AnswerRetainedReview, Routes: []string{"POST /legion/v1/reviews/retained-input"}, Since: retainedInputReviewContract}},
		identityAnswers: []AnswerID{AnswerRetainedReview},
		bands: []stateNarrowing{{contract: retainedInputReviewContract, issue: withoutRetainedInputBaseWait,
			dropped: "the retained-input-base task wait"}},
	})
}

func withoutRetainedInputBaseWait(issue Issue) (Issue, bool) {
	if !slices.ContainsFunc(issue.Tasks, func(task TaskView) bool { return task.Wait == record.RetainedInputBaseWait }) {
		return issue, false
	}
	issue.Tasks = slices.Clone(issue.Tasks)
	for i := range issue.Tasks {
		if issue.Tasks[i].Wait == record.RetainedInputBaseWait {
			issue.Tasks[i].Wait = ""
		}
	}
	return issue, true
}
