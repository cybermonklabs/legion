//go:build !testhooks

package statekit

import (
	"context"
)

type IssuesTestHooks struct{}

func (*IssuesTestHooks) AfterIssueLoadForAPI(context.Context, string) {}

func (*IssuesTestHooks) AfterCloseSettlementForAPI(context.Context, string) {}

func (*IssuesTestHooks) RunAfterStatusChangeStep(context.Context, int) {}

func (*IssuesTestHooks) AfterAskRepair(context.Context, []string) {}
