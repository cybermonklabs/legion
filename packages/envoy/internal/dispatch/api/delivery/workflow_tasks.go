package delivery

import (
	"context"
	"fmt"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func (s *Server) ReadIssueWorkflow(ctx context.Context, key string) (answer legionkit.IssueWorkflowSnapshot, err error) {
	return legionkit.Of(s.Server).ReadIssueWorkflowFor(ctx, key, nil)
}

func settleLegacyTesterHeads(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, workflow *workflowstore.TaskWorkflow) ([]workflowstore.LegacyTesterHead, []model.Event, error) {
	waits, err := workflow.LegacyTesterHeads(ctx, tx)
	if err != nil || len(waits) == 0 {
		return nil, nil, err
	}
	keys := make([]string, 0, len(waits))
	for _, wait := range waits {
		if wait.NeedsNotice {
			keys = append(keys, legionkit.LegacyTesterHeadNoticeKey(wait))
		}
	}
	if len(keys) == 0 {
		return waits, nil, nil
	}
	var sent []string
	if err := tx.QueryRow(ctx, `select coalesce(array_agg(distinct dedupe_id), '{}') from delivery_intents where dedupe_id = any($1)`, keys).Scan(&sent); err != nil {
		return nil, nil, err
	}
	if len(sent) == len(keys) {
		return waits, nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return waits, nil, err
	}
	var notices []legionkit.TaskNoticeMessage
	for _, wait := range waits {
		key := legionkit.LegacyTesterHeadNoticeKey(wait)
		if wait.NeedsNotice && !slices.Contains(sent, key) {
			notices = append(notices, legionkit.TaskNoticeMessage{Session: architect, DedupeID: key, Body: legionkit.LegacyTesterHeadNoticeBody(wait)})
		}
	}
	notified, err := legionkit.AppendTaskNotices(ctx, tx, broker, issue, legionkit.TaskWorkflowActor, notices)
	return waits, notified, err
}

// noticeClosedTests tells the architect that Dispatch ended each tester's waiting report whose pull
// requests closed without a merge. Settlement ends a report once, so it tells the architect once.
func noticeClosedTests(ctx context.Context, tx pgx.Tx, broker *events.Broker, issue string, tests []workflowstore.ClosedTest) ([]model.Event, error) {
	if len(tests) == 0 {
		return nil, nil
	}
	architect, err := core.CurrentTaskArchitect(ctx, tx, issue)
	if err != nil || architect == "" {
		return nil, err
	}
	notices := make([]legionkit.TaskNoticeMessage, 0, len(tests))
	for _, test := range tests {
		next := "If the pull request reopens, its checks decide the report again. Otherwise give the test new inputs; on the same inputs it does not run again."
		if test.UnprovedHead {
			next = "The report stays stale if the pull request reopens. Run the test again on a confirmed head."
		}
		notices = append(notices, legionkit.TaskNoticeMessage{Session: architect, Body: fmt.Sprintf(
			"Tester report `%s` for task `%s` waited on checks of a pull request that closed without a merge, so those checks will not come and Dispatch ended the report. %s",
			test.Receipt, test.Task, next)})
	}
	return legionkit.AppendTaskNotices(ctx, tx, broker, issue, legionkit.TaskWorkflowActor, notices)
}
