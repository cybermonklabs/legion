//go:build !testhooks

package core

import "context"

type issuesTestHooks struct{}

func (*issuesTestHooks) AfterIssueLoadForAPI(context.Context, string) {}

func (*issuesTestHooks) AfterCloseWorkflowReadForAPI(context.Context, string) {}

func (*issuesTestHooks) AfterCloseSettlementForAPI(context.Context, string) {}

func (*issuesTestHooks) RunAfterStatusChangeStep(context.Context, int) {}

func (*issuesTestHooks) AfterAskRepair(context.Context, []string) {}
