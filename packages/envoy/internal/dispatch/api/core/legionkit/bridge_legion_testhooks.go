//go:build testhooks

package legionkit

import (
	"context"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func TaskDependencyContextForTest(ctx context.Context, callerProject string) context.Context {
	return TaskDependencyContext(ctx, core.TiedTo(callerProject))
}

// What the tests of legion alone borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

func TaskNoticeMessageBodyForTest(v *TaskNoticeMessage) string { return v.Body }

func TaskNoticeMessageSessionForTest(v *TaskNoticeMessage) string { return v.Session }

var TaskReportDecisionForTest = TaskReportDecision
