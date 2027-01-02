//go:build testhooks

package access

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const AsOfCallerRowForTest = AsOfCallerRow

var ErrCheckPastBoundForTest = ErrCheckPastBound

var EventLogRecordVisibilityForTest = eventLogRecordVisibility

var MarkPathIDHiddenForTest = markPathIDHidden

var MeOfForTest = MeOf

var WhoIsForTest = (*Server).whoIs

const WorkflowRecordTypesSQLForTest = workflowRecordTypesSQL

var WorkflowRecordVisibleSQLForTest = workflowRecordVisibleSQL

var StepWriterVisibleSQLForTest = stepWriterVisibleSQL

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

const ProjectRepositoriesPatternForTest = "/access/projects/{key}/repositories"

// What the tests of routes alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.
