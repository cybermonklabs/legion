//go:build !testhooks

package core

import (
	"context"
	"time"
)

type issuesTestHooks struct{}

func (*issuesTestHooks) AfterIssueLoadForAPI(context.Context, string) {}

func (*issuesTestHooks) AfterCloseWorkflowReadForAPI(context.Context, string) {}

func (*issuesTestHooks) AfterCloseSettlementForAPI(context.Context, string) {}

func (*issuesTestHooks) RunAfterStatusChangeStep(context.Context, int) {}

func (*issuesTestHooks) AfterAskRepair(context.Context, []string) {}

// TimelineOptionalBudgetOf answers budget: only a test sets another.
func (*issuesTestHooks) TimelineOptionalBudgetOf(budget time.Duration) time.Duration { return budget }
