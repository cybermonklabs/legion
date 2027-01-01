//go:build testhooks

package access

import (
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
)

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AsOfCallerRowForTest = AsOfCallerRow

var ErrCheckPastBoundForTest = ErrCheckPastBound

var EventLogRecordVisibilityForTest = eventLogRecordVisibility

var MarkPathIDHiddenForTest = markPathIDHidden

var MeOfForTest = MeOf

func RunningSubscriptionAgentExitForTest(v *RunningSubscription) **core.NatsExitWait {
	return &v.agentExit
}

const WorkflowRecordTypesSQLForTest = workflowRecordTypesSQL

var WorkflowRecordVisibleSQLForTest = workflowRecordVisibleSQL

var StepWriterVisibleSQLForTest = stepWriterVisibleSQL

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ProjectRepositoriesPatternForTest = "/access/projects/{key}/repositories"

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
