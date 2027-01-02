package delivery

import (
	"context"

	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/doctext"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) ReadIssueWorkflow(ctx context.Context, key string) (answer legionkit.IssueWorkflowSnapshot, err error) {
	return legionkit.Of(s.Server).ReadIssueWorkflowFor(ctx, key, nil)
}

// noticeClosedTests tells the architect that Dispatch ended each tester's waiting report whose pull
// requests closed without a merge. Settlement ends a report once, so it tells the architect once.
func noticeClosedTests(ctx context.Context, tx pgx.Tx, broker *events.Broker, texts *doctext.Texts, issue string, tests []workflowstore.ClosedTest) ([]model.Event, error) {
	if len(tests) == 0 {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	notices := make([]legionkit.TaskNoticeMessage, 0, len(tests))
	for _, test := range tests {
		notices = append(notices, legionkit.TaskNoticeMessage{Session: architect, Body: fmt.Sprintf(
			"Tester report `%s` for task `%s` waited on checks of a pull request that closed without a merge, so those checks will not come and Dispatch ended the report. "+
				"If the pull request reopens, its checks decide the report again. Otherwise give the test new inputs; on the same inputs it does not run again.",
			test.Receipt, test.Task)})
	}
	return legionkit.AppendTaskNotices(ctx, tx, broker, texts, issue, legionkit.TaskWorkflowActor, notices)
}
