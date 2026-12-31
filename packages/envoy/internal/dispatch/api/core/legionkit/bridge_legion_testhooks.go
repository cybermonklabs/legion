//go:build testhooks

package legionkit

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var TaskDependencyContextForTest = TaskDependencyContext

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func TaskNoticeMessageBodyForTest(v *TaskNoticeMessage) string { return v.Body }

func TaskNoticeMessageSessionForTest(v *TaskNoticeMessage) string { return v.Session }

var TaskReportDecisionForTest = TaskReportDecision
