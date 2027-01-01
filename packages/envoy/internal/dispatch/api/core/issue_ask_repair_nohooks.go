//go:build !testhooks

package core

import (
	"context"
)

func (*ServerHooks) AfterAskRepair(context.Context, []string) {}
