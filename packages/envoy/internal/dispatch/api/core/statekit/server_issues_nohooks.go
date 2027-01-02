//go:build !testhooks

package statekit

import (
	"context"
	"time"
)

type IssuesTestHooks struct{}

func (*IssuesTestHooks) AfterIssueLoadForAPI(context.Context, string) {}

func (*IssuesTestHooks) AfterCloseSettlementForAPI(context.Context, string) {}

func (*IssuesTestHooks) RunAfterStatusChangeStep(context.Context, int) {}

func (*IssuesTestHooks) AfterAskRepair(context.Context, []string) {}

// TimelineOptionalBudgetOf answers budget: only a test sets another.
func (*IssuesTestHooks) TimelineOptionalBudgetOf(budget time.Duration) time.Duration { return budget }
