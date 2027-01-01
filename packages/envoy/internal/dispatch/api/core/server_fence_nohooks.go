//go:build !testhooks

package core

import (
	"context"
)

type fenceTestHooks struct{}

func (*fenceTestHooks) RunBeforeFenceMount(string) {}

func (*fenceTestHooks) RunAfterFenceCheck() {}

func (*fenceTestHooks) AfterCloseSettlementForAPI(context.Context, string) {}
