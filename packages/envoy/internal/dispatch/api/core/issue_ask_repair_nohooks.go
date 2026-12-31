//go:build !testhooks

package core

import "context"

func (*ServerHooks) afterAskRepair(context.Context, []string) {}
