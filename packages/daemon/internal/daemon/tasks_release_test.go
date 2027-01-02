package daemon

import (
	"github.com/sjawhar/legion/daemon/internal/record"
)

var leftInReviewing = leftIssue{source: record.PlanSourceOwner, task: "a", steps: []string{"implementer", "reviewer"}, place: 2}
