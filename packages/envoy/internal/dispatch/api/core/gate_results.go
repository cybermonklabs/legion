package core

import (
	"fmt"

	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type GateUnread struct {
	Check string                  `json:"-" dispatch:"private"`
	Block displaymodel.CheckBlock `json:"-" dispatch:"private"`
}

func (u GateUnread) Cause() string {
	var causes []string
	subjects := u.Block.PassStands.Subjects
	for _, subject := range subjects {
		if subject.Reason != model.PassSubjectReasonReadFailed {
			continue
		}
		pull := "no pull request"
		if subject.Basis.PullRequest != nil {
			pull = fmt.Sprintf("#%d", *subject.Basis.PullRequest)
		}
		cause := fmt.Sprintf("subject %s %s at %s", subject.Basis.Kind, pull, subject.Basis.Commit)
		if subject.CI != nil {
			cause += fmt.Sprintf(": ci %s %s", subject.CI.Case, subject.CI.Detail)
		}
		causes = append(causes, cause)
	}
	if ci := u.Block.CI; ci != nil && ci.Case == string(CiCaseReadFailed) {
		causes = append(causes, fmt.Sprintf("ci %s at %s: %s", ci.Case, ci.Commit, ci.Detail))
	}
	for _, result := range u.Block.Results {
		if stands := result.CommitStands; stands != nil && (stands.Reason == model.ReasonReadFailed ||
			stands.Reason == model.ReasonNotRecorded || stands.Reason == model.ReasonComparisonBudgetSpent) {
			causes = append(causes, fmt.Sprintf("result %s: its commit's place %s", result.ID, stands.Reason))
		}
	}
	if len(causes) == 0 {
		return "no failed read named"
	}
	return strings.Join(causes, "; ")
}
